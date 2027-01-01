package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// TestPostgresRestoreCommandUsesAtomicPsql pins the restore contract: the
// plain dump is replayed by psql in one transaction with errors fatal, and no
// credential reaches argv.
func TestPostgresRestoreCommandUsesAtomicPsql(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "psql")
	writeBackupTestFile(t, client, "#!/bin/sh\n", 0o755)
	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	backupLookPath = func(name string) (string, error) {
		if name == "psql" {
			return client, nil
		}
		return "", fmt.Errorf("unexpected lookup %q", name)
	}
	cfg := &config.Config{Postgresql: config.Postgresql{
		Dbname: "deskforge", Host: "db.example.com", Port: "5432", User: "operator", Password: "dump-secret",
	}}
	command, err := postgresRestoreCommand(cfg)
	if err != nil {
		t.Fatalf("postgresRestoreCommand: %v", err)
	}
	joined := strings.Join(command.args, " ")
	for _, want := range []string{"--no-psqlrc", "--single-transaction", "--set=ON_ERROR_STOP=1", "--dbname=deskforge"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("psql args %v are missing %q", command.args, want)
		}
	}
	if strings.Contains(joined, "dump-secret") {
		t.Fatalf("password leaked into argv: %v", command.args)
	}
	if !strings.Contains(strings.Join(command.env, " "), "PGPASSWORD=dump-secret") {
		t.Fatalf("credential env = %v", command.env)
	}
}

// TestPostgresDumpCommand pins the plain-SQL dump, including the --clean
// statements the restore relies on, that psql consumes.
func TestPostgresDumpCommand(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "pg_dump")
	writeBackupTestFile(t, client, "#!/bin/sh\n", 0o755)
	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	backupLookPath = func(name string) (string, error) {
		if name == "pg_dump" {
			return client, nil
		}
		return "", fmt.Errorf("unexpected lookup %q", name)
	}
	cfg := &config.Config{Postgresql: config.Postgresql{Dbname: "deskforge", Host: "db.example.com"}}
	command, err := postgresDumpCommand(cfg)
	if err != nil {
		t.Fatalf("postgresDumpCommand: %v", err)
	}
	joined := strings.Join(command.args, " ")
	for _, want := range []string{"--format=plain", "--clean", "--if-exists", "--dbname=deskforge"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("pg_dump args %v are missing %q", command.args, want)
		}
	}
}

// TestPostgresRestoreReaderDropsTransactionTimeout reproduces the client/server
// skew: a PG17+ pg_dump header sets transaction_timeout, which a PG16 server
// rejects. Only that statement is dropped, and COPY data that looks like it is
// preserved. Small reads exercise the buffering.
func TestPostgresRestoreReaderDropsTransactionTimeout(t *testing.T) {
	input := "SET statement_timeout = 0;\n" +
		"SET transaction_timeout = 0;\n" +
		"COPY public.sample (value) FROM stdin;\n" +
		"SET transaction_timeout = 0;\n" +
		"\\.\n" +
		"SET transaction_timeout = 0;\n"
	want := "SET statement_timeout = 0;\n" +
		"COPY public.sample (value) FROM stdin;\n" +
		"SET transaction_timeout = 0;\n" +
		"\\.\n"
	var got bytes.Buffer
	buffer := make([]byte, 7)
	if _, err := io.CopyBuffer(&got, newPostgresRestoreReader(strings.NewReader(input)), buffer); err != nil {
		t.Fatalf("read filtered dump: %v", err)
	}
	if got.String() != want {
		t.Fatalf("filtered dump = %q, want %q", got.String(), want)
	}
}

// TestMySQLRestoreCommandClientResolution keeps dump and restore symmetric: a
// MariaDB-only installation resolves its client instead of failing.
func TestMySQLRestoreCommandClientResolution(t *testing.T) {
	dir := t.TempDir()
	mariadb := filepath.Join(dir, "mariadb")
	writeBackupTestFile(t, mariadb, "#!/bin/sh\n", 0o755)
	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	backupLookPath = func(name string) (string, error) {
		if name == "mariadb" {
			return mariadb, nil
		}
		return "", errors.New("not found")
	}
	command, err := mysqlRestoreCommand(&config.Config{Mysql: config.Mysql{Dbname: "deskforge"}})
	if err != nil {
		t.Fatalf("mysqlRestoreCommand: %v", err)
	}
	if command.path != mariadb {
		t.Fatalf("client path = %q, want %q", command.path, mariadb)
	}
}

// mysqlTestConfig parses the repository's MySQL test DSN
// (user:password@tcp(host:port)/dbname?params) into API configuration.
func mysqlTestConfig(t *testing.T, dsn string) *config.Config {
	t.Helper()
	pattern := regexp.MustCompile(`^(?:(?P<user>[^:@/]*)(?::(?P<password>[^@]*))?@)?(?:tcp\((?P<addr>[^)]*)\))?/(?P<dbname>[^?]*)(?:\?.*)?$`)
	match := pattern.FindStringSubmatch(dsn)
	if match == nil {
		t.Fatalf("cannot parse MySQL test DSN into connection settings")
	}
	groups := make(map[string]string)
	for i, name := range pattern.SubexpNames() {
		if name != "" {
			groups[name] = match[i]
		}
	}
	if groups["dbname"] == "" {
		t.Fatalf("MySQL test DSN has no database name")
	}
	return &config.Config{Mysql: config.Mysql{
		Addr: groups["addr"], Username: groups["user"], Password: groups["password"], Dbname: groups["dbname"],
	}}
}

// postgresTestConfig parses a URL or keyword PostgreSQL DSN into API
// configuration.
func postgresTestConfig(t *testing.T, dsn string) *config.Config {
	t.Helper()
	pg := config.Postgresql{}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse PostgreSQL test DSN: %v", err)
		}
		if parsed.User != nil {
			pg.User = parsed.User.Username()
			pg.Password, _ = parsed.User.Password()
		}
		pg.Host = parsed.Hostname()
		pg.Port = parsed.Port()
		pg.Dbname = strings.TrimPrefix(parsed.Path, "/")
		pg.Sslmode = parsed.Query().Get("sslmode")
	} else {
		for _, field := range strings.Fields(dsn) {
			key, value, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			switch key {
			case "host":
				pg.Host = value
			case "port":
				pg.Port = value
			case "user":
				pg.User = value
			case "password":
				pg.Password = value
			case "dbname":
				pg.Dbname = value
			case "sslmode":
				pg.Sslmode = value
			}
		}
	}
	if pg.Dbname == "" {
		t.Fatalf("PostgreSQL test DSN has no database name")
	}
	return &config.Config{Postgresql: pg}
}

// TestMySQLDumpRestoreIntegration exercises the real client pair against the
// database of the configured DSN (a disposable database in CI). It dumps the
// whole database including the organization/MFA/session/audit fixture and
// restores it over itself, and treats unexpected client stderr as a failure:
// the dump passes --no-tablespaces, so the PROCESS-privilege tablespace warning
// must not appear. Once the DSN is set, an unusable database or missing client
// fails the test instead of skipping it.
func TestMySQLDumpRestoreIntegration(t *testing.T) {
	dsn := os.Getenv("DESKFORGE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("external test database not configured")
	}
	cfg := mysqlTestConfig(t, dsn)
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256}), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	table := fmt.Sprintf("deskforge_backup_test_%d", time.Now().UnixNano())
	if err := db.Exec("CREATE TABLE `" + table + "` (value TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec("DROP TABLE IF EXISTS `" + table + "`").Error })
	if err := db.Exec("INSERT INTO `" + table + "` (value) VALUES ('kept')").Error; err != nil {
		t.Fatalf("insert: %v", err)
	}
	fixture := setupBackupDumpRestoreOrganizationFixture(t, db)

	dumpCommand, err := mysqlDumpCommand(cfg)
	if err != nil {
		t.Fatalf("mysqlDumpCommand: %v", err)
	}
	cmd := exec.Command(dumpCommand.path, dumpCommand.args...)
	cmd.Env = dumpCommand.env
	var dump, stderr bytes.Buffer
	cmd.Stdout = &dump
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("dump: %v: %s", err, stderr.String())
	}
	if dump.Len() == 0 {
		t.Fatal("dump is empty")
	}
	if unexpected := unexpectedMySQLDumpStderr(stderr.String()); len(unexpected) != 0 {
		t.Fatalf("dump wrote unexpected stderr: %v", unexpected)
	}
	if err := db.Exec("DROP TABLE `" + table + "`").Error; err != nil {
		t.Fatalf("drop before restore: %v", err)
	}
	requireNoError(t, dropBackupDumpRestoreTables(db))

	if err := restoreExternalDatabase(context.Background(), config.TypeMysql, cfg, bytes.NewReader(dump.Bytes())); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var values []string
	if err := db.Raw("SELECT value FROM `" + table + "`").Scan(&values).Error; err != nil {
		t.Fatalf("read restored table: %v", err)
	}
	if len(values) != 1 || values[0] != "kept" {
		t.Fatalf("restored rows = %v", values)
	}
	assertBackupDumpRestoreOrganizationFixture(t, db, fixture)
}

// TestPostgresDumpRestoreIntegration exercises pg_dump and psql when a test
// database is configured. It dumps the dedicated disposable database as the
// product export does (including the organization/MFA/session/audit fixture)
// and restores it over itself, running the real restore path including the
// client/server skew filter.
func TestPostgresDumpRestoreIntegration(t *testing.T) {
	dsn := os.Getenv("DESKFORGE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("external test database not configured")
	}
	for _, client := range []string{"pg_dump", "psql"} {
		if _, err := exec.LookPath(client); err != nil {
			t.Skipf("%s is not installed", client)
		}
	}
	cfg := postgresTestConfig(t, dsn)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	table := fmt.Sprintf("deskforge_backup_test_%d", time.Now().UnixNano())
	if err := db.Exec("CREATE TABLE " + table + " (value TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec("DROP TABLE IF EXISTS " + table).Error })
	if err := db.Exec("INSERT INTO " + table + " (value) VALUES ('kept')").Error; err != nil {
		t.Fatalf("insert: %v", err)
	}
	fixture := setupBackupDumpRestoreOrganizationFixture(t, db)

	dumpCommand, err := postgresDumpCommand(cfg)
	if err != nil {
		t.Fatalf("postgresDumpCommand: %v", err)
	}
	var dump bytes.Buffer
	if err := runBackupDatabaseCommand(context.Background(), dumpCommand, nil, &dump); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if dump.Len() == 0 {
		t.Fatal("dump is empty")
	}
	if err := db.Exec("DROP TABLE " + table).Error; err != nil {
		t.Fatalf("drop before restore: %v", err)
	}
	requireNoError(t, dropBackupDumpRestoreTables(db))

	if err := restoreExternalDatabase(context.Background(), config.TypePostgresql, cfg, bytes.NewReader(dump.Bytes())); err != nil {
		t.Fatalf("restore over an existing database: %v", err)
	}
	var values []string
	if err := db.Raw("SELECT value FROM " + table).Scan(&values).Error; err != nil {
		t.Fatalf("read restored table: %v", err)
	}
	if len(values) != 1 || values[0] != "kept" {
		t.Fatalf("restored rows = %v", values)
	}
	assertBackupDumpRestoreOrganizationFixture(t, db, fixture)
}

// backupDumpRestoreOrgFixture is the organization/MFA/session/audit dataset
// seeded before the real external dump so the dump/restore round-trip proves
// the schema-314 organization state survives production MySQL/PostgreSQL
// logical backups. Every fixture table is created by AutoMigrate from the
// current models and dropped again after the test.
type backupDumpRestoreOrgFixture struct {
	marker               string
	orgA, orgB           model.Organization
	globalAdmin          model.User
	orgAAdmin            model.User
	orgAMember           model.User
	orgBAdmin            model.User
	orgBMember           model.User
	mfaPlainA            string
	mfaSecretA           string
	mfaRecoveryA         string
	mfaPlainB            string
	mfaSecretB           string
	mfaRecoveryB         string
	tokenActiveA         string
	tokenExpiredA        string
	tokenActiveB         string
	tokenExpiredB        string
	challengeDigest      string
	challengeFingerprint string
	groupA, groupB       model.Group
	deviceGroupA         model.DeviceGroup
	deviceGroupB         model.DeviceGroup
	peerA                model.Peer
	peerB                model.Peer
	peerGlobal           model.Peer
	deviceTokenA         model.DeviceApiToken
	deviceTokenB         model.DeviceApiToken
	deploymentA          model.DeviceDeployment
	deploymentB          model.DeviceDeployment
	loginA               model.LoginLog
	loginB               model.LoginLog
	loginGlobal          model.LoginLog
	auditConnA           model.AuditConn
	auditConnB           model.AuditConn
	auditFileA           model.AuditFile
	auditFileB           model.AuditFile
	serverAuditA         model.ServerAudit
	serverAuditB         model.ServerAudit
	serverAuditGlobal    model.ServerAudit
}

func backupDumpRestoreModels() []any {
	return []any{
		&model.Organization{},
		&model.User{},
		&model.UserToken{},
		&model.MFAChallenge{},
		&model.Group{},
		&model.DeviceGroup{},
		&model.Peer{},
		&model.DeviceApiToken{},
		&model.DeviceDeployment{},
		&model.LoginLog{},
		&model.AuditConn{},
		&model.AuditFile{},
		&model.ServerAudit{},
		&model.Version{},
		&model.DataMigration{},
		&model.MutationGuard{},
	}
}

func dropBackupDumpRestoreTables(db *gorm.DB) error {
	models := backupDumpRestoreModels()
	for i := len(models) - 1; i >= 0; i-- {
		if !db.Migrator().HasTable(models[i]) {
			continue
		}
		if err := db.Migrator().DropTable(models[i]); err != nil {
			return fmt.Errorf("drop %T: %w", models[i], err)
		}
	}
	return nil
}

func backupDumpTestStringPtr(value string) *string { return &value }

func setupBackupDumpRestoreOrganizationFixture(t *testing.T, db *gorm.DB) backupDumpRestoreOrgFixture {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "stage6-backup-dump-restore-key")
	requireNoError(t, dropBackupDumpRestoreTables(db))
	models := backupDumpRestoreModels()
	requireNoError(t, db.AutoMigrate(models...))
	t.Cleanup(func() {
		for i := len(models) - 1; i >= 0; i-- {
			_ = db.Migrator().DropTable(models[i])
		}
	})

	marker := fmt.Sprintf("stage6-backup-%d", time.Now().UnixNano())
	fx := backupDumpRestoreOrgFixture{marker: marker}
	fx.orgA = model.Organization{Name: marker + "-org-a", Status: model.OrganizationStatusEnabled, SeatLimit: 25}
	fx.orgB = model.Organization{Name: marker + "-org-b", Status: model.OrganizationStatusDisabled, SeatLimit: 10}
	requireNoError(t, db.Create(&fx.orgA).Error)
	requireNoError(t, db.Create(&fx.orgB).Error)
	requireNoError(t, db.Model(&model.Organization{}).Where("id = ?", fx.orgB.Id).
		Update("status", model.OrganizationStatusDisabled).Error)
	fx.orgB.Status = model.OrganizationStatusDisabled

	fx.groupA = model.Group{OrganizationId: fx.orgA.Id, Name: marker + "-group-a", Type: model.GroupTypeDefault}
	fx.groupB = model.Group{OrganizationId: fx.orgB.Id, Name: marker + "-group-b", Type: model.GroupTypeShare}
	requireNoError(t, db.Create(&fx.groupA).Error)
	requireNoError(t, db.Create(&fx.groupB).Error)
	fx.deviceGroupA = model.DeviceGroup{OrganizationId: fx.orgA.Id, Name: marker + "-devices-a"}
	fx.deviceGroupB = model.DeviceGroup{OrganizationId: fx.orgB.Id, Name: marker + "-devices-b"}
	requireNoError(t, db.Create(&fx.deviceGroupA).Error)
	requireNoError(t, db.Create(&fx.deviceGroupB).Error)

	var err error
	fx.mfaPlainA = "backup-dump-mfa-a"
	fx.mfaSecretA, err = utils.EncryptSecret(fx.mfaPlainA)
	requireNoError(t, err)
	fx.mfaRecoveryA = strings.Repeat("1", 64) + "," + strings.Repeat("2", 64)
	fx.mfaPlainB = "backup-dump-mfa-b"
	fx.mfaSecretB, err = utils.EncryptSecret(fx.mfaPlainB)
	requireNoError(t, err)
	fx.mfaRecoveryB = strings.Repeat("3", 64) + "," + strings.Repeat("4", 64)

	newUser := func(user model.User) model.User {
		status := user.Status
		user.UsernameKey = CanonicalIdentityKey(user.Username)
		if user.EmailLinkEligible {
			user.EmailKey = CanonicalIdentityKey(user.Email)
		}
		requireNoError(t, db.Create(&user).Error)
		if status == model.COMMON_STATUS_DISABLED {
			requireNoError(t, db.Model(&model.User{}).Where("id = ?", user.Id).
				Update("status", status).Error)
			user.Status = status
		}
		return user
	}
	fx.globalAdmin = newUser(model.User{
		Username: marker + "-global", Password: "hash-global", Role: model.RoleAdmin,
		OrganizationId: 0, OrgRole: "", Status: model.COMMON_STATUS_ENABLE,
	})
	fx.orgAAdmin = newUser(model.User{
		Username: marker + "-a-admin", Email: marker + "-a-admin@example.test", EmailLinkEligible: true,
		Password: "hash-a-admin", Role: model.RoleSelfService, OrganizationId: fx.orgA.Id,
		OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE, GroupId: fx.groupA.Id,
		MFASecret: fx.mfaSecretA, MFARecovery: fx.mfaRecoveryA,
		MFALastStep: 70000001, MFAFailures: 2, MFABlockedUntil: 1893456100,
	})
	fx.orgAMember = newUser(model.User{
		Username: marker + "-a-member", Password: "hash-a-member", Role: model.RoleSelfService,
		OrganizationId: fx.orgA.Id, OrgRole: model.OrgRoleMember,
		Status: model.COMMON_STATUS_ENABLE, GroupId: fx.groupA.Id,
	})
	fx.orgBAdmin = newUser(model.User{
		Username: marker + "-b-admin", Email: marker + "-b-admin@example.test", EmailLinkEligible: true,
		Password: "hash-b-admin", Role: model.RoleSelfService, OrganizationId: fx.orgB.Id,
		OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE, GroupId: fx.groupB.Id,
		MFASecret: fx.mfaSecretB, MFARecovery: fx.mfaRecoveryB,
		MFALastStep: 70000002, MFAFailures: 1, MFABlockedUntil: 1893456101,
	})
	fx.orgBMember = newUser(model.User{
		Username: marker + "-b-member", Password: "hash-b-member", Role: model.RoleSelfService,
		OrganizationId: fx.orgB.Id, OrgRole: model.OrgRoleMember,
		Status: model.COMMON_STATUS_DISABLED, GroupId: fx.groupB.Id,
	})

	fx.tokenActiveA = marker + "-a-active-token"
	fx.tokenExpiredA = marker + "-a-expired-token"
	fx.tokenActiveB = marker + "-b-active-token"
	fx.tokenExpiredB = marker + "-b-expired-token"
	activeTokenA := model.UserToken{
		UserId: fx.orgAAdmin.Id, DeviceId: marker + "-a-active-device", Token: fx.tokenActiveA,
		ExpiredAt: 4102444800, AuthenticatedAt: 1700000000,
	}
	requireNoError(t, db.Create(&activeTokenA).Error)
	requireNoError(t, db.Create(&model.UserToken{
		UserId: fx.orgAMember.Id, DeviceId: marker + "-a-expired-device", Token: fx.tokenExpiredA,
		ExpiredAt: 1000000000, AuthenticatedAt: 1699999000,
	}).Error)
	requireNoError(t, db.Create(&model.UserToken{
		UserId: fx.orgBAdmin.Id, DeviceId: marker + "-b-active-device", Token: fx.tokenActiveB,
		ExpiredAt: 4102444800, AuthenticatedAt: 1700000001,
	}).Error)
	requireNoError(t, db.Create(&model.UserToken{
		UserId: fx.orgBMember.Id, DeviceId: marker + "-b-expired-device", Token: fx.tokenExpiredB,
		ExpiredAt: 1000000000, AuthenticatedAt: 1699999001,
	}).Error)

	fx.challengeDigest = strings.Repeat("5", 64)
	fx.challengeFingerprint = strings.Repeat("6", 64)
	requireNoError(t, db.Create(&model.MFAChallenge{
		UserId: fx.orgAAdmin.Id, Digest: fx.challengeDigest,
		Fingerprint: fx.challengeFingerprint, ExpiresAt: 4102444800,
		Client: "webadmin", DeviceId: marker + "-challenge-device",
		Uuid: marker + "-challenge-uuid", Ip: "192.0.2.60",
		Type: "account", Platform: "linux",
	}).Error)

	fx.peerA = model.Peer{
		Id: marker + "-peer-a", OrganizationId: fx.orgA.Id, UserId: fx.orgAAdmin.Id,
		GroupId: fx.deviceGroupA.Id, Guid: backupDumpTestStringPtr(strings.Repeat("a", 32)),
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		Hostname: marker + "-host-a",
	}
	fx.peerB = model.Peer{
		Id: marker + "-peer-b", OrganizationId: fx.orgB.Id, UserId: fx.orgBAdmin.Id,
		GroupId: fx.deviceGroupB.Id, Guid: backupDumpTestStringPtr(strings.Repeat("b", 32)),
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		Hostname: marker + "-host-b",
	}
	fx.peerGlobal = model.Peer{
		Id: marker + "-peer-global", OrganizationId: 0,
		Guid:       backupDumpTestStringPtr(strings.Repeat("c", 32)),
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateNone,
	}
	requireNoError(t, db.Create(&fx.peerA).Error)
	requireNoError(t, db.Create(&fx.peerB).Error)
	requireNoError(t, db.Create(&fx.peerGlobal).Error)

	fx.deviceTokenA = model.DeviceApiToken{
		OrganizationId: fx.orgA.Id, Name: marker + "-device-token-a",
		TokenHash: strings.Repeat("d", 64), Scopes: "devices:read,devices:write",
		CreatedByUserId: fx.orgAAdmin.Id,
	}
	fx.deviceTokenB = model.DeviceApiToken{
		OrganizationId: fx.orgB.Id, Name: marker + "-device-token-b",
		TokenHash: strings.Repeat("e", 64), Scopes: "devices:read",
		CreatedByUserId: fx.orgBAdmin.Id, RevokedAt: 1700000100,
	}
	requireNoError(t, db.Create(&fx.deviceTokenA).Error)
	requireNoError(t, db.Create(&fx.deviceTokenB).Error)

	fx.deploymentA = model.DeviceDeployment{
		OrganizationId: fx.orgA.Id, Id: fx.peerA.Id, UuidHex: marker + "-deploy-uuid-a",
		PkHex: strings.Repeat("f", 64), TokenId: fx.deviceTokenA.Id,
		ExpiresAt: 4102444800,
	}
	fx.deploymentB = model.DeviceDeployment{
		OrganizationId: fx.orgB.Id, Id: fx.peerB.Id, UuidHex: marker + "-deploy-uuid-b",
		PkHex: strings.Repeat("0", 64), TokenId: fx.deviceTokenB.Id,
		ExpiresAt: 1700000000, ConsumedAt: 1700000200,
	}
	requireNoError(t, db.Create(&fx.deploymentA).Error)
	requireNoError(t, db.Create(&fx.deploymentB).Error)

	fx.loginA = model.LoginLog{
		OrganizationId: fx.orgA.Id, UserId: fx.orgAAdmin.Id,
		Client: model.LoginLogClientWebAdmin, DeviceId: marker + "-login-a",
		Uuid: marker + "-login-uuid-a", Ip: "192.0.2.61",
		Type: model.LoginLogTypeAccount, Platform: "linux", UserTokenId: activeTokenA.Id,
	}
	fx.loginB = model.LoginLog{
		OrganizationId: fx.orgB.Id, UserId: fx.orgBAdmin.Id,
		Client: model.LoginLogClientApp, DeviceId: marker + "-login-b",
		Uuid: marker + "-login-uuid-b", Ip: "192.0.2.62",
		Type: model.LoginLogTypeAccount, Platform: "windows",
	}
	fx.loginGlobal = model.LoginLog{
		OrganizationId: 0, UserId: fx.globalAdmin.Id,
		Client: model.LoginLogClientWebAdmin, DeviceId: marker + "-login-global",
		Uuid: marker + "-login-uuid-global", Ip: "192.0.2.63",
		Type: model.LoginLogTypeAccount, Platform: "linux",
	}
	requireNoError(t, db.Create(&fx.loginA).Error)
	requireNoError(t, db.Create(&fx.loginB).Error)
	requireNoError(t, db.Create(&fx.loginGlobal).Error)

	fx.auditConnA = model.AuditConn{
		OrganizationId: fx.orgA.Id, Action: model.AuditActionNew, ConnId: 501,
		PeerId: fx.peerA.Id, FromPeer: marker + "-from-a", FromName: "Drill A",
		Ip: "192.0.2.64", SessionId: marker + "-session-a", Type: 1,
		Uuid: marker + "-audit-conn-uuid-a", RegistrationGuid: fx.peerA.Guid,
		Source: model.AuditSourceClient,
	}
	fx.auditConnB = model.AuditConn{
		OrganizationId: fx.orgB.Id, Action: model.AuditActionNew, ConnId: 502,
		PeerId: fx.peerB.Id, FromPeer: marker + "-from-b", FromName: "Drill B",
		Ip: "192.0.2.65", SessionId: marker + "-session-b", Type: 1,
		Uuid: marker + "-audit-conn-uuid-b", RegistrationGuid: fx.peerB.Guid,
		Source: model.AuditSourceClient,
	}
	requireNoError(t, db.Create(&fx.auditConnA).Error)
	requireNoError(t, db.Create(&fx.auditConnB).Error)
	fx.auditFileA = model.AuditFile{
		OrganizationId: fx.orgA.Id, FromPeer: fx.peerA.Id, Info: "[]", IsFile: true,
		Path: marker + "-audit-file-a", PeerId: fx.peerA.Id, Type: 1,
		Uuid: marker + "-audit-file-uuid-a", Ip: "192.0.2.64", Num: 1,
		FromName: "Drill A", ConnId: 501, RegistrationGuid: fx.peerA.Guid,
		Source: model.AuditSourceClient,
	}
	fx.auditFileB = model.AuditFile{
		OrganizationId: fx.orgB.Id, FromPeer: fx.peerB.Id, Info: "[]", IsFile: false,
		Path: marker + "-audit-file-b", PeerId: fx.peerB.Id, Type: 2,
		Uuid: marker + "-audit-file-uuid-b", Ip: "192.0.2.65", Num: 2,
		FromName: "Drill B", ConnId: 502, RegistrationGuid: fx.peerB.Guid,
		Source: model.AuditSourceClient,
	}
	requireNoError(t, db.Create(&fx.auditFileA).Error)
	requireNoError(t, db.Create(&fx.auditFileB).Error)

	fx.serverAuditA = model.ServerAudit{
		OrganizationId: fx.orgA.Id, OperatorUserId: fx.orgAAdmin.Id,
		OperatorName: fx.orgAAdmin.Username, Action: model.ServerAuditActionOrganizationUserCreate,
		ObjectId: marker + "-audit-a", Result: model.ServerAuditResultSuccess,
		Context: "role=org_member",
	}
	fx.serverAuditB = model.ServerAudit{
		OrganizationId: fx.orgB.Id, OperatorUserId: fx.globalAdmin.Id,
		OperatorName: fx.globalAdmin.Username, Action: model.ServerAuditActionOrganizationDisable,
		ObjectId: marker + "-audit-b", Result: model.ServerAuditResultSuccess,
		Context: "status=disabled",
	}
	fx.serverAuditGlobal = model.ServerAudit{
		OrganizationId: 0, OperatorUserId: fx.globalAdmin.Id,
		OperatorName: fx.globalAdmin.Username, Action: model.ServerAuditActionOrganizationDelete,
		ObjectId: marker + "-audit-global", Result: model.ServerAuditResultSuccess,
		Context: "retained_history=1",
	}
	requireNoError(t, db.Create(&fx.serverAuditA).Error)
	requireNoError(t, db.Create(&fx.serverAuditB).Error)
	requireNoError(t, db.Create(&fx.serverAuditGlobal).Error)

	requireNoError(t, db.Create(&model.Version{Version: 314}).Error)
	requireNoError(t, db.Create(&model.DataMigration{Name: "organization_backfill_v313"}).Error)
	requireNoError(t, db.Create(&model.DataMigration{Name: "organization_data_backfill_v314"}).Error)
	requireNoError(t, db.Create(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error)
	return fx
}

func findBackupDumpRestoreRow(t *testing.T, db *gorm.DB, dest any, label, query string, args ...any) {
	t.Helper()
	value := reflect.ValueOf(dest).Elem()
	value.Set(reflect.Zero(value.Type()))
	if err := db.Where(query, args...).First(dest).Error; err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func assertBackupDumpRestoreOrganizationFixture(t *testing.T, db *gorm.DB, fx backupDumpRestoreOrgFixture) {
	t.Helper()
	for _, tc := range []struct {
		label string
		value any
		want  int64
	}{
		{"organizations", &model.Organization{}, 2},
		{"users", &model.User{}, 5},
		{"user tokens", &model.UserToken{}, 4},
		{"mfa challenges", &model.MFAChallenge{}, 1},
		{"groups", &model.Group{}, 2},
		{"device groups", &model.DeviceGroup{}, 2},
		{"peers", &model.Peer{}, 3},
		{"device api tokens", &model.DeviceApiToken{}, 2},
		{"device deployments", &model.DeviceDeployment{}, 2},
		{"login logs", &model.LoginLog{}, 3},
		{"audit conns", &model.AuditConn{}, 2},
		{"audit files", &model.AuditFile{}, 2},
		{"server audits", &model.ServerAudit{}, 3},
		{"versions", &model.Version{}, 1},
		{"data migrations", &model.DataMigration{}, 2},
		{"mutation guards", &model.MutationGuard{}, 1},
	} {
		var got int64
		requireNoError(t, db.Model(tc.value).Count(&got).Error)
		if got != tc.want {
			t.Fatalf("%s count = %d, want %d", tc.label, got, tc.want)
		}
	}

	var org model.Organization
	findBackupDumpRestoreRow(t, db, &org, "org A", "id = ?", fx.orgA.Id)
	if org.Name != fx.orgA.Name || org.Status != model.OrganizationStatusEnabled || org.SeatLimit != 25 {
		t.Fatalf("org A state changed: %+v", org)
	}
	findBackupDumpRestoreRow(t, db, &org, "org B", "id = ?", fx.orgB.Id)
	if org.Name != fx.orgB.Name || org.Status != model.OrganizationStatusDisabled || org.SeatLimit != 10 {
		t.Fatalf("org B state changed: %+v", org)
	}

	checkUser := func(label string, expected model.User, mfaPlain, mfaSecret, mfaRecovery string, lastStep int64, failures int, blockedUntil int64) {
		t.Helper()
		var user model.User
		findBackupDumpRestoreRow(t, db, &user, label, "id = ?", expected.Id)
		if user.Username != expected.Username || user.Role != expected.Role ||
			user.OrganizationId != expected.OrganizationId || user.OrgRole != expected.OrgRole ||
			user.Status != expected.Status || user.GroupId != expected.GroupId {
			t.Fatalf("%s attribution/status changed", label)
		}
		wantKey := CanonicalIdentityKey(expected.Username)
		if wantKey == nil || user.UsernameKey == nil || *user.UsernameKey != *wantKey {
			t.Fatalf("%s username key changed", label)
		}
		if expected.EmailLinkEligible {
			wantEmailKey := CanonicalIdentityKey(expected.Email)
			if !user.EmailLinkEligible || wantEmailKey == nil || user.EmailKey == nil || *user.EmailKey != *wantEmailKey {
				t.Fatalf("%s email identity changed", label)
			}
		}
		if mfaSecret == "" {
			if user.MFASecret != "" || user.MFARecovery != "" {
				t.Fatalf("%s acquired unexpected MFA state", label)
			}
			return
		}
		if !utils.IsEncryptedSecret(user.MFASecret) || user.MFASecret != mfaSecret ||
			user.MFASecret == mfaPlain || user.MFARecovery != mfaRecovery ||
			user.MFALastStep != lastStep || user.MFAFailures != failures ||
			user.MFABlockedUntil != blockedUntil {
			t.Fatalf("%s MFA state changed", label)
		}
		decrypted, err := utils.DecryptSecret(user.MFASecret)
		if err != nil || decrypted != mfaPlain {
			t.Fatalf("%s MFA secret does not decrypt with the fixture key", label)
		}
	}
	checkUser("global admin", fx.globalAdmin, "", "", "", 0, 0, 0)
	checkUser("org A admin", fx.orgAAdmin, fx.mfaPlainA, fx.mfaSecretA, fx.mfaRecoveryA, 70000001, 2, 1893456100)
	checkUser("org A member", fx.orgAMember, "", "", "", 0, 0, 0)
	checkUser("org B admin", fx.orgBAdmin, fx.mfaPlainB, fx.mfaSecretB, fx.mfaRecoveryB, 70000002, 1, 1893456101)
	checkUser("org B member", fx.orgBMember, "", "", "", 0, 0, 0)

	for _, tc := range []struct {
		label     string
		token     string
		userID    uint
		expiredAt int64
		authAt    int64
		deviceID  string
	}{
		{"org A active token", fx.tokenActiveA, fx.orgAAdmin.Id, 4102444800, 1700000000, fx.marker + "-a-active-device"},
		{"org A expired token", fx.tokenExpiredA, fx.orgAMember.Id, 1000000000, 1699999000, fx.marker + "-a-expired-device"},
		{"org B active token", fx.tokenActiveB, fx.orgBAdmin.Id, 4102444800, 1700000001, fx.marker + "-b-active-device"},
		{"org B expired token", fx.tokenExpiredB, fx.orgBMember.Id, 1000000000, 1699999001, fx.marker + "-b-expired-device"},
	} {
		var token model.UserToken
		findBackupDumpRestoreRow(t, db, &token, tc.label, "token = ?", tc.token)
		if token.UserId != tc.userID || token.ExpiredAt != tc.expiredAt ||
			token.AuthenticatedAt != tc.authAt || token.DeviceId != tc.deviceID {
			t.Fatalf("%s state changed", tc.label)
		}
	}

	var challenge model.MFAChallenge
	findBackupDumpRestoreRow(t, db, &challenge, "org A MFA challenge", "user_id = ?", fx.orgAAdmin.Id)
	if challenge.Digest != fx.challengeDigest || challenge.Fingerprint != fx.challengeFingerprint ||
		challenge.ExpiresAt != 4102444800 || challenge.Client != "webadmin" ||
		challenge.DeviceId != fx.marker+"-challenge-device" || challenge.Uuid != fx.marker+"-challenge-uuid" ||
		challenge.Ip != "192.0.2.60" || challenge.Type != "account" || challenge.Platform != "linux" {
		t.Fatal("org A MFA challenge state changed")
	}

	var group model.Group
	findBackupDumpRestoreRow(t, db, &group, "org A group", "id = ?", fx.groupA.Id)
	if group.OrganizationId != fx.orgA.Id || group.Name != fx.groupA.Name || group.Type != model.GroupTypeDefault {
		t.Fatal("org A group state changed")
	}
	findBackupDumpRestoreRow(t, db, &group, "org B group", "id = ?", fx.groupB.Id)
	if group.OrganizationId != fx.orgB.Id || group.Name != fx.groupB.Name || group.Type != model.GroupTypeShare {
		t.Fatal("org B group state changed")
	}
	var deviceGroup model.DeviceGroup
	findBackupDumpRestoreRow(t, db, &deviceGroup, "org A device group", "id = ?", fx.deviceGroupA.Id)
	if deviceGroup.OrganizationId != fx.orgA.Id || deviceGroup.Name != fx.deviceGroupA.Name {
		t.Fatal("org A device group state changed")
	}
	findBackupDumpRestoreRow(t, db, &deviceGroup, "org B device group", "id = ?", fx.deviceGroupB.Id)
	if deviceGroup.OrganizationId != fx.orgB.Id || deviceGroup.Name != fx.deviceGroupB.Name {
		t.Fatal("org B device group state changed")
	}

	var peer model.Peer
	for _, tc := range []struct {
		label    string
		expected model.Peer
	}{
		{"org A peer", fx.peerA},
		{"org B peer", fx.peerB},
		{"org-0 peer", fx.peerGlobal},
	} {
		findBackupDumpRestoreRow(t, db, &peer, tc.label, "id = ?", tc.expected.Id)
		if peer.OrganizationId != tc.expected.OrganizationId || peer.UserId != tc.expected.UserId ||
			peer.GroupId != tc.expected.GroupId || peer.Hostname != tc.expected.Hostname ||
			peer.MatchState != tc.expected.MatchState || peer.AssignmentState != tc.expected.AssignmentState ||
			(peer.Guid == nil) != (tc.expected.Guid == nil) ||
			(peer.Guid != nil && *peer.Guid != *tc.expected.Guid) {
			t.Fatalf("%s state changed", tc.label)
		}
	}

	var deviceToken model.DeviceApiToken
	findBackupDumpRestoreRow(t, db, &deviceToken, "org A device token", "id = ?", fx.deviceTokenA.Id)
	if deviceToken.OrganizationId != fx.orgA.Id || deviceToken.Name != fx.deviceTokenA.Name ||
		deviceToken.TokenHash != fx.deviceTokenA.TokenHash || deviceToken.Scopes != fx.deviceTokenA.Scopes ||
		deviceToken.CreatedByUserId != fx.orgAAdmin.Id || deviceToken.RevokedAt != 0 {
		t.Fatal("org A device token state changed")
	}
	findBackupDumpRestoreRow(t, db, &deviceToken, "org B device token", "id = ?", fx.deviceTokenB.Id)
	if deviceToken.OrganizationId != fx.orgB.Id || deviceToken.Name != fx.deviceTokenB.Name ||
		deviceToken.TokenHash != fx.deviceTokenB.TokenHash || deviceToken.Scopes != fx.deviceTokenB.Scopes ||
		deviceToken.CreatedByUserId != fx.orgBAdmin.Id || deviceToken.RevokedAt != 1700000100 {
		t.Fatal("org B device token state changed")
	}

	var deployment model.DeviceDeployment
	findBackupDumpRestoreRow(t, db, &deployment, "org A deployment", "id = ?", fx.deploymentA.Id)
	if deployment.OrganizationId != fx.orgA.Id || deployment.TokenId != fx.deviceTokenA.Id ||
		deployment.ExpiresAt != 4102444800 || deployment.ConsumedAt != 0 {
		t.Fatal("org A deployment state changed")
	}
	findBackupDumpRestoreRow(t, db, &deployment, "org B deployment", "id = ?", fx.deploymentB.Id)
	if deployment.OrganizationId != fx.orgB.Id || deployment.TokenId != fx.deviceTokenB.Id ||
		deployment.ConsumedAt != 1700000200 {
		t.Fatal("org B deployment state changed")
	}

	var login model.LoginLog
	findBackupDumpRestoreRow(t, db, &login, "org A login log", "device_id = ?", fx.loginA.DeviceId)
	if login.OrganizationId != fx.orgA.Id || login.UserId != fx.orgAAdmin.Id ||
		login.UserTokenId != fx.loginA.UserTokenId || login.Client != model.LoginLogClientWebAdmin {
		t.Fatal("org A login log state changed")
	}
	findBackupDumpRestoreRow(t, db, &login, "org B login log", "device_id = ?", fx.loginB.DeviceId)
	if login.OrganizationId != fx.orgB.Id || login.UserId != fx.orgBAdmin.Id {
		t.Fatal("org B login log state changed")
	}
	findBackupDumpRestoreRow(t, db, &login, "org-0 login log", "device_id = ?", fx.loginGlobal.DeviceId)
	if login.OrganizationId != 0 || login.UserId != fx.globalAdmin.Id {
		t.Fatal("org-0 login log state changed")
	}

	var auditConn model.AuditConn
	findBackupDumpRestoreRow(t, db, &auditConn, "org A audit conn", "session_id = ?", fx.auditConnA.SessionId)
	if auditConn.OrganizationId != fx.orgA.Id || auditConn.PeerId != fx.peerA.Id ||
		auditConn.ConnId != 501 || auditConn.RegistrationGuid == nil || *auditConn.RegistrationGuid != *fx.peerA.Guid {
		t.Fatal("org A audit conn state changed")
	}
	findBackupDumpRestoreRow(t, db, &auditConn, "org B audit conn", "session_id = ?", fx.auditConnB.SessionId)
	if auditConn.OrganizationId != fx.orgB.Id || auditConn.PeerId != fx.peerB.Id || auditConn.ConnId != 502 {
		t.Fatal("org B audit conn state changed")
	}
	var auditFile model.AuditFile
	findBackupDumpRestoreRow(t, db, &auditFile, "org A audit file", "path = ?", fx.auditFileA.Path)
	if auditFile.OrganizationId != fx.orgA.Id || auditFile.PeerId != fx.peerA.Id ||
		!auditFile.IsFile || auditFile.FromPeer != fx.peerA.Id {
		t.Fatal("org A audit file state changed")
	}
	findBackupDumpRestoreRow(t, db, &auditFile, "org B audit file", "path = ?", fx.auditFileB.Path)
	if auditFile.OrganizationId != fx.orgB.Id || auditFile.PeerId != fx.peerB.Id || auditFile.IsFile {
		t.Fatal("org B audit file state changed")
	}

	var serverAudit model.ServerAudit
	findBackupDumpRestoreRow(t, db, &serverAudit, "org A server audit", "object_id = ?", fx.serverAuditA.ObjectId)
	if serverAudit.OrganizationId != fx.orgA.Id || serverAudit.OperatorUserId != fx.orgAAdmin.Id ||
		serverAudit.Action != model.ServerAuditActionOrganizationUserCreate ||
		serverAudit.Result != model.ServerAuditResultSuccess || serverAudit.Context != "role=org_member" {
		t.Fatal("org A server audit state changed")
	}
	findBackupDumpRestoreRow(t, db, &serverAudit, "org B server audit", "object_id = ?", fx.serverAuditB.ObjectId)
	if serverAudit.OrganizationId != fx.orgB.Id || serverAudit.OperatorUserId != fx.globalAdmin.Id ||
		serverAudit.Action != model.ServerAuditActionOrganizationDisable ||
		serverAudit.Context != "status=disabled" {
		t.Fatal("org B server audit state changed")
	}
	findBackupDumpRestoreRow(t, db, &serverAudit, "org-0 server audit", "object_id = ?", fx.serverAuditGlobal.ObjectId)
	if serverAudit.OrganizationId != 0 || serverAudit.Action != model.ServerAuditActionOrganizationDelete ||
		serverAudit.Context != "retained_history=1" {
		t.Fatal("org-0 server audit state changed")
	}

	var version model.Version
	findBackupDumpRestoreRow(t, db, &version, "app schema version", "version = ?", 314)
	if version.Version != 314 {
		t.Fatalf("restored app schema version = %d, want 314", version.Version)
	}
	for _, marker := range []string{"organization_backfill_v313", "organization_data_backfill_v314"} {
		var count int64
		requireNoError(t, db.Model(&model.DataMigration{}).Where("name = ?", marker).Count(&count).Error)
		if count != 1 {
			t.Fatalf("data migration marker %s count = %d, want 1", marker, count)
		}
	}
	var guardCount int64
	requireNoError(t, db.Model(&model.MutationGuard{}).Where("name = ?", model.MutationGuardGlobal).Count(&guardCount).Error)
	if guardCount != 1 {
		t.Fatalf("global mutation guard count = %d, want 1", guardCount)
	}
}

// unexpectedMySQLDumpStderr returns dump diagnostics that are not a
// documented non-fatal notice: the MariaDB deprecation notice for the old
// client name, or its TLS advisory when the deployment did not request TLS.
func unexpectedMySQLDumpStderr(stderr string) []string {
	unexpected := make([]string, 0)
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" ||
			strings.Contains(line, "Deprecated program name") ||
			strings.Contains(line, "ssl-verify-server-cert is disabled") {
			continue
		}
		unexpected = append(unexpected, line)
	}
	return unexpected
}

// TestMySQLTLSArgs pins the verification contract: true needs a CA bundle and
// fails closed without one, while skip-verify never claims verification.
func TestMySQLTLSArgs(t *testing.T) {
	previous := mysqlCABundle
	t.Cleanup(func() { mysqlCABundle = previous })

	mysqlCABundle = func() (string, error) { return "/test/ca.pem", nil }
	args, err := mysqlTLSArgs("true")
	if err != nil {
		t.Fatalf("tls=true with a CA: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--ssl-verify-server-cert") || !strings.Contains(joined, "--ssl-ca=/test/ca.pem") {
		t.Fatalf("tls=true args = %v", args)
	}

	mysqlCABundle = func() (string, error) { return "", errors.New("no CA bundle") }
	if _, err := mysqlTLSArgs("true"); err == nil {
		t.Fatal("tls=true without a CA bundle did not fail closed")
	}

	args, err = mysqlTLSArgs("skip-verify")
	if err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(args, " "); strings.Contains(joined, "--ssl-verify-server-cert") || strings.Contains(joined, "--ssl-ca") {
		t.Fatalf("tls=skip-verify args = %v", args)
	}
}

// TestBackupExternalDumpStopsOnCancel proves a canceled request kills a blocked
// dump child and releases the export lock.
func TestBackupExternalDumpStopsOnCancel(t *testing.T) {
	fixture := newBackupTestFixture(t)
	fixture.paths.APIDBPath = ""
	fixture.paths.APIDataDir = t.TempDir()
	fixture.paths.DatabaseEngine = "mysql"
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	writeBackupTestFile(t, filepath.Join(dir, "mysqldump"),
		fmt.Sprintf("#!/bin/sh\n: > '%s'\n/bin/sleep 30\n", started), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := fixture.export(t, func(request *BackupRequest) {
			request.Context = ctx
			request.DB = nil
			request.Config = &config.Config{
				Gorm:  config.Gorm{Type: config.TypeMysql},
				Mysql: config.Mysql{Dbname: "deskforge"},
			}
		})
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("dump child did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("export error = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("export did not stop after cancel")
	}
	if !backupExportMu.TryLock() {
		t.Fatal("export lock was not released")
	}
	backupExportMu.Unlock()
}
