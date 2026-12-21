package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// addRestoreDoc writes the human-readable restore contract first, so even a
// partially inspected archive explains what it contains.
func (a *backupArchive) addRestoreDoc(paths BackupPaths) error {
	return a.addBytes(BackupRestoreDocName, BackupModePublic, []byte(renderRestoreDoc(paths)))
}

func renderRestoreDoc(paths BackupPaths) string {
	engine := backupEngineName(paths.DatabaseEngine)
	var b strings.Builder
	b.WriteString(`# DeskForge restore

This archive is a complete DeskForge server backup and contains secrets: the
process environment, the server key pair and the databases. Treat every copy as
confidential.

## Contents

| Entry | Meaning |
| --- | --- |
| RESTORE.md | This file |
| config/env.snapshot, config/env.json | Process environment at export time (dotenv and lossless JSON) |
| config/config.yaml | API configuration file, when it existed |
| database/api.sqlite3 | Consistent snapshot of the API database (SQLite deployments) |
| database/api.mysql.sql, database/api.postgresql.dump | Logical dump of the API database (MySQL/PostgreSQL deployments) |
| database/native.sqlite3 | Consistent snapshot of the hbbs/hbbr database |
| keys/id_ed25519, keys/id_ed25519.pub | Server key pair; restore both unchanged |
| files/data/... | Native server data directory |
| files/app-data/... | API data directory |
| files/uploads/... | Admin uploads |
| files/rdgen-data/... | Custom client build output |
| deployment/... | .env and Compose files from /deployment, when mounted |
| manifest.json | Entry names, sizes, SHA-256 digests and exclusions |

Live databases, their -wal/-shm files, logs, symlinks, sockets and devices are
not archived as ordinary files; the manifest lists them as exclusions. The
databases above are consistent snapshots taken during the export.

`)
	fmt.Fprintf(&b, "The API database engine at export time was %s.\n\n", engine)
	if paths.APIDBPath == "" {
		b.WriteString("Because the engine is not SQLite, the API database is a logical dump: restore it with the engine's own client (`mysql` or `pg_restore`) into an existing database.\n\n")
	}
	b.WriteString(`## Restore outline

1. Stop the DeskForge services (for example ` + "`docker compose down`" + ` in the deployment directory).
2. Restore deployment/.env and the Compose files, or config/env.snapshot when the
   original .env is lost. Keep the original JWT and encryption keys.
3. Restore keys/id_ed25519 (0600) and keys/id_ed25519.pub (0644), replacing the
   pair together. Never mix one half with another installation's key.
4. Restore database/api.sqlite3 to the API data directory and
   database/native.sqlite3 to the native data directory (or the DB_URL target).
5. Restore files/data, files/app-data, files/uploads and files/rdgen-data to
   their volumes.
6. Start the services and verify admin access, client connectivity and logs.

Check schema compatibility before starting an older image against restored
data. Logs and runtime caches are intentionally not part of this archive.
`)
	return b.String()
}

// addConfigFile archives the configured API YAML when it exists. It may hold
// database credentials, so the archived mode is private regardless of source.
func (a *backupArchive) addConfigFile(configFile string) error {
	if configFile == "" {
		return nil
	}
	info, err := os.Lstat(configFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: inspect configuration file %q: %w", configFile, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		a.exclude(BackupConfigName, BackupExclusionSymlink)
		return nil
	}
	if !info.Mode().IsRegular() {
		a.exclude(BackupConfigName, BackupExclusionSpecialFile)
		return nil
	}
	file, err := os.Open(configFile)
	if err != nil {
		return fmt.Errorf("backup: read configuration file %q: %w", configFile, err)
	}
	defer func() { _ = file.Close() }()
	return a.addEntry(BackupConfigName, BackupModePrivate, info.ModTime(), file)
}

// addDatabases writes consistent SQLite snapshots through the existing
// snapshot code, or streams a logical dump for an external engine. A dump
// failure aborts the export: a silently incomplete archive is worse than none.
func (a *backupArchive) addDatabases(req BackupRequest, tempDir string) error {
	if req.Paths.APIDBPath == "" {
		if err := a.addExternalDatabase(req); err != nil {
			return err
		}
	} else {
		destination := filepath.Join(tempDir, "api.sqlite3")
		if err := snapshotAPIDatabase(req.DB, destination); err != nil {
			return err
		}
		if err := a.addFile(BackupAPIDatabaseName, destination, BackupModePrivate); err != nil {
			return err
		}
	}
	destination := filepath.Join(tempDir, "native.sqlite3")
	if err := snapshotNativeDatabase(req.Paths.NativeDBPath, destination); err != nil {
		return err
	}
	return a.addFile(BackupNativeDatabaseName, destination, BackupModePrivate)
}

// addExternalDatabase streams the engine's dump straight into its archive
// entry, so no whole-dump temporary file exists.
func (a *backupArchive) addExternalDatabase(req BackupRequest) error {
	engine := backupEngineName(req.Paths.DatabaseEngine)
	name, err := BackupExternalDatabaseEntryName(engine)
	if err != nil {
		return err
	}
	if req.Config == nil {
		return errors.New("backup: configuration is required for an external database")
	}
	return a.addStream(name, BackupModePrivate, a.created, func(w io.Writer) error {
		return backupExternalDump(engine, req.Config, w)
	})
}

// addKeyPair archives both halves under their fixed names and modes. The
// keypair was validated before any entry was written.
func (a *backupArchive) addKeyPair(paths BackupPaths) error {
	for _, key := range []struct {
		name   string
		source string
		mode   fs.FileMode
	}{
		{BackupPrivateKeyName, paths.PrivateKeyFile, BackupModePrivate},
		{BackupPublicKeyName, paths.PublicKeyFile, BackupModePublic},
	} {
		file, err := os.Open(key.source)
		if err != nil {
			return fmt.Errorf("backup: read server key %q: %w", key.source, err)
		}
		info, err := file.Stat()
		if err != nil {
			_ = file.Close()
			return fmt.Errorf("backup: stat server key %q: %w", key.source, err)
		}
		if !info.Mode().IsRegular() {
			_ = file.Close()
			return fmt.Errorf("backup: server key %q is not a regular file", key.source)
		}
		entryErr := a.addEntry(key.name, key.mode, info.ModTime(), file)
		closeErr := file.Close()
		if entryErr != nil {
			return entryErr
		}
		if closeErr != nil {
			return fmt.Errorf("backup: close server key %q: %w", key.source, closeErr)
		}
	}
	return nil
}
