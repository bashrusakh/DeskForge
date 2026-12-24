package service

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"rustdesk-server/api/config"
)

// backupExcludedDir is one excluded directory subtree.
type backupExcludedDir struct {
	path   string
	reason string
}

// backupExcludedPrefix excludes files in one directory whose name starts with
// base (rotated logs), without excluding the directory itself.
type backupExcludedPrefix struct {
	dir    string
	base   string
	reason string
}

// backupWalkExclusions classifies paths a file-tree walk must skip. Live
// databases, their journals, logs and staging directories are never archived
// as ordinary files: the databases are captured as consistent snapshots and
// the rest is runtime state.
type backupWalkExclusions struct {
	exact     map[string]string
	databases []string
	prefixes  []backupExcludedPrefix
	dirs      []backupExcludedDir
}

func newBackupWalkExclusions(paths BackupPaths, tempDir string) *backupWalkExclusions {
	exclusions := &backupWalkExclusions{exact: make(map[string]string)}
	addDatabase := func(databasePath string) {
		if databasePath == "" {
			return
		}
		abs := absoluteClean(databasePath)
		exclusions.exact[abs] = BackupExclusionLiveDatabase
		exclusions.databases = append(exclusions.databases, abs)
	}
	addDatabase(paths.APIDBPath)
	addDatabase(paths.NativeDBPath)
	// The key pair is archived once under keys/; its copies in the native data
	// directory are canonical elsewhere and must not be duplicated.
	for _, keyPath := range []string{paths.PrivateKeyFile, paths.PublicKeyFile} {
		if keyPath == "" {
			continue
		}
		exclusions.exact[absoluteClean(keyPath)] = BackupExclusionKeyMaterial
	}

	addDir := func(dir, reason string) {
		if dir == "" {
			return
		}
		exclusions.dirs = append(exclusions.dirs, backupExcludedDir{path: absoluteClean(dir), reason: reason})
	}
	dataRoots := make([]string, 0, 4)
	for _, root := range []string{paths.NativeDataDir, paths.APIDataDir, paths.UploadsDir, paths.ArtifactsDir} {
		if root != "" {
			dataRoots = append(dataRoots, absoluteClean(root))
		}
	}
	if paths.LoggerPath != "" {
		abs := absoluteClean(paths.LoggerPath)
		exclusions.exact[abs] = BackupExclusionLogger
		loggerDir := filepath.Dir(abs)
		// Excluding the logger's directory would silently drop a whole data
		// tree when the log sits at (or above) a data root. Then only the log
		// files themselves, including rotations, are excluded by name.
		if pathIsAncestorOfAny(loggerDir, dataRoots) {
			exclusions.prefixes = append(exclusions.prefixes, backupExcludedPrefix{
				dir: loggerDir, base: filepath.Base(abs), reason: BackupExclusionLogger,
			})
		} else {
			addDir(loggerDir, BackupExclusionLogger)
		}
	}
	addDir(tempDir, BackupExclusionBackupTemp)
	for _, root := range []string{paths.APIDataDir, paths.NativeDataDir} {
		if root == "" {
			continue
		}
		addDir(filepath.Join(root, BackupStagingDirName), BackupExclusionBackupTemp)
		addDir(filepath.Join(root, BackupRestoreDirName), BackupExclusionRestoreDir)
	}
	// Most specific first keeps overlapping exclusions deterministic.
	sortDirsByLength(exclusions.dirs)
	return exclusions
}

// pathIsAncestorOfAny reports whether parent equals or contains one of paths.
func pathIsAncestorOfAny(parent string, paths []string) bool {
	for _, candidate := range paths {
		if parent == candidate || strings.HasPrefix(candidate, parent+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func sortDirsByLength(dirs []backupExcludedDir) {
	for i := 1; i < len(dirs); i++ {
		for j := i; j > 0 && len(dirs[j].path) > len(dirs[j-1].path); j-- {
			dirs[j], dirs[j-1] = dirs[j-1], dirs[j]
		}
	}
}

func absoluteClean(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return abs
}

// reason reports the exclusion class for an absolute path.
func (e *backupWalkExclusions) reason(abs string, isDir bool) (string, bool) {
	if reason, ok := e.exact[abs]; ok {
		return reason, true
	}
	for _, database := range e.databases {
		if isSQLiteSidecar(database, abs) {
			return BackupExclusionDatabaseJournal, true
		}
	}
	if !isDir {
		for _, prefix := range e.prefixes {
			if filepath.Dir(abs) == prefix.dir && strings.HasPrefix(filepath.Base(abs), prefix.base) {
				return prefix.reason, true
			}
		}
	}
	for _, dir := range e.dirs {
		if abs == dir.path || strings.HasPrefix(abs, dir.path+string(filepath.Separator)) {
			return dir.reason, true
		}
	}
	return "", false
}

// addDataTrees archives the data trees under their fixed component prefixes.
// With S3 artifact storage the canonical artifacts live in the bucket: the
// local artifact root is scratch only, so the artifact tree is excluded and
// recorded explicitly instead of archived. A missing root is an empty
// component, not an error: a deployment may not use every volume.
func (a *backupArchive) addDataTrees(paths BackupPaths, tempDir string) error {
	exclusions := newBackupWalkExclusions(paths, tempDir)
	trees := []struct {
		root   string
		prefix string
	}{
		{paths.NativeDataDir, BackupFilesNativePrefix},
		{paths.APIDataDir, BackupFilesAPIPrefix},
		{paths.UploadsDir, BackupFilesUploadsPrefix},
	}
	if paths.artifactStorage() == config.StorageTypeS3 {
		a.exclude(BackupFilesArtifactsPrefix, BackupExclusionExternalStorage)
	} else {
		trees = append(trees, struct {
			root   string
			prefix string
		}{paths.ArtifactsDir, BackupFilesArtifactsPrefix})
	}
	for _, tree := range trees {
		if err := a.addTree(tree.root, tree.prefix, exclusions); err != nil {
			return err
		}
	}
	return nil
}

// backupWalkDir is the directory walk seam: tests replace one callback to
// simulate an entry that vanishes between the walk and the open.
var backupWalkDir = filepath.WalkDir

// addTree walks one root without following symlinks. Regular files are
// archived with their own mode; symlinks, sockets and devices are recorded and
// skipped; an unreadable entry aborts the export.
func (a *backupArchive) addTree(root, prefix string, exclusions *backupWalkExclusions) error {
	if root == "" {
		return nil
	}
	absRoot := absoluteClean(root)
	info, err := os.Lstat(absRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: inspect %q: %w", absRoot, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		a.exclude(prefix, BackupExclusionSymlink)
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("backup: data root %q is not a directory", absRoot)
	}
	return backupWalkDir(absRoot, func(current string, entry fs.DirEntry, walkErr error) error {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return fmt.Errorf("backup: walk %q: %w", current, walkErr)
		}
		if current == absRoot {
			return nil
		}
		rel, err := filepath.Rel(absRoot, current)
		if err != nil {
			return fmt.Errorf("backup: locate %q: %w", current, err)
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("backup: path %q leaves its root", current)
		}
		name := path.Join(prefix, filepath.ToSlash(rel))
		if reason, excluded := exclusions.reason(current, entry.IsDir()); excluded {
			a.exclude(name, reason)
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			// An unsafe directory name would make every child unsafe too:
			// one bounded exclusion skips the subtree.
			if a.excludeUnsafeName(name) {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			a.exclude(name, BackupExclusionSymlink)
			return nil
		}
		if !entry.Type().IsRegular() {
			a.exclude(name, BackupExclusionSpecialFile)
			return nil
		}
		return a.addTreeFile(name, current, entry)
	})
}

// excludeUnsafeName records one bounded exclusion when the archive format
// cannot carry name safely, and reports whether the caller must skip it.
func (a *backupArchive) excludeUnsafeName(name string) bool {
	if _, err := safeArchiveName(name); err != nil {
		a.exclude(name, BackupExclusionUnsafeName)
		return true
	}
	return false
}

// addTreeFile archives one regular tree file. A filesystem name the archive
// format cannot carry safely is one bounded exclusion in the manifest: the
// uploads tree keeps client basenames, which on Linux may contain a backslash,
// and one such file must not fail the whole deployment backup.
func (a *backupArchive) addTreeFile(name, current string, entry fs.DirEntry) error {
	if a.excludeUnsafeName(name) {
		return nil
	}
	file, err := os.Open(current)
	if errors.Is(err, os.ErrNotExist) {
		// A file may vanish between the walk and the open (a rotated log, a
		// deleted upload). Optional tree content is skipped with a bounded
		// manifest note instead of aborting the whole export.
		a.exclude(name, BackupExclusionVanished)
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: read %q: %w", current, err)
	}
	entryInfo, err := entry.Info()
	if errors.Is(err, os.ErrNotExist) {
		_ = file.Close()
		a.exclude(name, BackupExclusionVanished)
		return nil
	}
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("backup: stat %q: %w", current, err)
	}
	// The open follows the path, so the walk's dirent is not proof of what was
	// opened: a post-open fstat rejects a swapped non-regular file, and the
	// identity check rejects a swap to a symlink pointing at another file.
	openedInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("backup: inspect opened %q: %w", current, err)
	}
	if !openedInfo.Mode().IsRegular() {
		_ = file.Close()
		a.exclude(name, BackupExclusionSpecialFile)
		return nil
	}
	if !os.SameFile(entryInfo, openedInfo) {
		_ = file.Close()
		a.exclude(name, BackupExclusionVanished)
		return nil
	}
	entryErr := a.addEntry(name, archiveFileMode(entryInfo.Mode()), entryInfo.ModTime(), file)
	closeErr := file.Close()
	if entryErr != nil {
		return entryErr
	}
	if closeErr != nil {
		return fmt.Errorf("backup: close %q: %w", current, closeErr)
	}
	return nil
}

// archiveFileMode keeps a readable default for files with no permission bits.
func archiveFileMode(mode fs.FileMode) fs.FileMode {
	perm := mode.Perm()
	if perm == 0 {
		return BackupModePublic
	}
	return perm
}

// addDeployment archives the whitelisted deployment files from the read-only
// mount. A regular file is archived directly; a symlink is followed only when
// it resolves to a regular file inside the deployment root (the common
// secret-management pattern), and anything else is recorded as an exclusion.
// Every entry is bounded in count and size.
func (a *backupArchive) addDeployment(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: inspect deployment directory %q: %w", dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		a.exclude(BackupDeploymentPrefix, BackupExclusionSymlink)
		return nil
	}
	if !info.IsDir() {
		return fmt.Errorf("backup: deployment path %q is not a directory", dir)
	}
	resolvedRoot, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("backup: resolve deployment directory %q: %w", dir, err)
	}
	resolvedRoot = absoluteClean(resolvedRoot)
	archived := 0
	for _, name := range BackupDeploymentFiles {
		entryName := path.Join(BackupDeploymentPrefix, name)
		source := filepath.Join(dir, name)
		entryInfo, err := os.Lstat(source)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("backup: inspect deployment file %q: %w", source, err)
		}
		if entryInfo.Mode()&fs.ModeSymlink != 0 {
			resolved, resolveErr := filepath.EvalSymlinks(source)
			if resolveErr != nil {
				a.exclude(entryName, BackupExclusionSymlink)
				continue
			}
			targetInfo, statErr := os.Stat(resolved)
			if statErr != nil || !targetInfo.Mode().IsRegular() || !pathWithinAny(absoluteClean(resolved), []string{resolvedRoot}) {
				a.exclude(entryName, BackupExclusionSymlink)
				continue
			}
			source = resolved
			entryInfo = targetInfo
		}
		switch {
		case !entryInfo.Mode().IsRegular():
			if name == ".env" {
				return fmt.Errorf("backup: deployment .env must be a regular file")
			}
			a.exclude(entryName, BackupExclusionSpecialFile)
			continue
		case archived >= BackupDeploymentMaxFiles || entryInfo.Size() > BackupDeploymentMaxFileBytes:
			if name == ".env" {
				return fmt.Errorf("backup: deployment .env exceeds the %d-byte bound required for disaster recovery", BackupDeploymentMaxFileBytes)
			}
			a.exclude(entryName, BackupExclusionDeploymentLimit)
			continue
		}
		file, err := os.Open(source)
		if err != nil {
			return fmt.Errorf("backup: read deployment file %q: %w", source, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(file, BackupDeploymentMaxFileBytes+1))
		closeErr := file.Close()
		if readErr != nil {
			return fmt.Errorf("backup: read deployment file %q: %w", source, readErr)
		}
		if closeErr != nil {
			return fmt.Errorf("backup: close deployment file %q: %w", source, closeErr)
		}
		if int64(len(data)) > BackupDeploymentMaxFileBytes {
			if name == ".env" {
				return fmt.Errorf("backup: deployment .env exceeds the %d-byte bound required for disaster recovery", BackupDeploymentMaxFileBytes)
			}
			a.exclude(entryName, BackupExclusionDeploymentLimit)
			continue
		}
		mode := BackupModePublic
		if name == ".env" {
			mode = BackupModePrivate
		}
		if err := a.addBytes(entryName, mode, data); err != nil {
			return err
		}
		archived++
	}
	return nil
}
