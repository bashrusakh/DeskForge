package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type organizationTestEngine struct {
	name string
	env  string
	open func(*testing.T, string) gorm.Dialector
}

func organizationTestEngines() []organizationTestEngine {
	return []organizationTestEngine{
		{"sqlite", "", func(t *testing.T, _ string) gorm.Dialector {
			return sqlite.Open(filepath.Join(t.TempDir(), "organization-migration.db"))
		}},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(_ *testing.T, dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", func(_ *testing.T, dsn string) gorm.Dialector {
			return postgres.Open(dsn)
		}},
	}
}

func openOrganizationTestEngine(t *testing.T, tc organizationTestEngine) (*gorm.DB, bool) {
	t.Helper()
	dsn := ""
	if tc.env != "" {
		dsn = os.Getenv(tc.env)
		if dsn == "" {
			return nil, false
		}
	}
	db, err := gorm.Open(tc.open(t, dsn), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open %s: %v", tc.name, err)
	}
	sqlDB, err := db.DB()
	mustNoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	dropAllTestTables(t, db)
	return db, true
}

// setOrganizationMigrationGlobals binds the real serving migration entry points
// to the test database and restores process globals afterwards.
func setOrganizationMigrationGlobals(t *testing.T, db *gorm.DB, engine string) {
	t.Helper()
	prevDB, prevLogger, prevGormType := global.DB, global.Logger, global.Config.Gorm.Type
	prevServiceDB, prevServices := service.DB, service.AllService
	global.DB, global.Logger = db, slog.New(slog.DiscardHandler)
	service.DB, service.AllService = db, &service.Service{GroupService: &service.GroupService{}}
	switch engine {
	case "mysql":
		global.Config.Gorm.Type = config.TypeMysql
	case "postgresql":
		global.Config.Gorm.Type = config.TypePostgresql
	default:
		global.Config.Gorm.Type = config.TypeSqlite
	}
	t.Cleanup(func() {
		global.DB, global.Logger, global.Config.Gorm.Type = prevDB, prevLogger, prevGormType
		service.DB, service.AllService = prevServiceDB, prevServices
	})
}

// dropOrganizationSchema314 removes the additive schema-314 DDL from a freshly
// migrated database so upgrade tests start from the real schema-313 shape.
func dropOrganizationSchema314(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, tc := range []struct {
		model any
		index string
	}{
		{&model.Peer{}, "idx_peers_org_match"},
		{&model.Peer{}, "idx_peers_org_id"},
		{&model.User{}, "idx_users_username_key"},
		{&model.User{}, "idx_users_org_email_key"},
		{&model.User{}, "idx_users_org_role_status"},
		{&model.Group{}, "idx_groups_org_type"},
		{&model.DeviceGroup{}, "idx_device_groups_org_name"},
		{&model.DeviceApiToken{}, "idx_device_api_tokens_org_revoked"},
	} {
		if db.Migrator().HasIndex(tc.model, tc.index) {
			mustNoError(t, db.Migrator().DropIndex(tc.model, tc.index))
		}
	}
	for _, tc := range []struct {
		model  any
		column string
	}{
		{&model.Peer{}, "organization_id"},
		{&model.User{}, "username_key"},
		{&model.User{}, "email_key"},
		{&model.User{}, "email_link_eligible"},
	} {
		if db.Migrator().HasColumn(tc.model, tc.column) {
			mustNoError(t, db.Migrator().DropColumn(tc.model, tc.column))
		}
	}
	if db.Migrator().HasTable(&model.MutationGuard{}) {
		mustNoError(t, db.Migrator().DropTable(&model.MutationGuard{}))
	}
}

// dropOrganizationSchema313 removes the additive schema-313 DDL from a freshly
// migrated database so upgrade tests start from the real schema-312 shape.
func dropOrganizationSchema313(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, tc := range []struct {
		model any
		index string
	}{
		{&model.User{}, "idx_users_org"},
		{&model.User{}, "idx_users_org_role"},
		{&model.User{}, "idx_users_org_status"},
		{&model.Group{}, "idx_groups_org"},
		{&model.DeviceGroup{}, "idx_device_groups_org"},
		{&model.LoginLog{}, "idx_login_logs_org"},
		{&model.LoginLog{}, "idx_login_logs_org_created"},
		{&model.LoginLog{}, "idx_login_logs_org_user_created"},
		{&model.AuditConn{}, "idx_audit_conns_org"},
		{&model.AuditConn{}, "idx_audit_conns_org_created"},
		{&model.AuditFile{}, "idx_audit_files_org"},
		{&model.AuditFile{}, "idx_audit_files_org_created"},
		{&model.ServerAudit{}, "idx_server_audits_org"},
		{&model.ServerAudit{}, "idx_server_audits_org_created"},
		{&model.DeviceApiToken{}, "idx_device_api_tokens_org"},
		{&model.DeviceDeployment{}, "idx_device_deployments_org"},
	} {
		if db.Migrator().HasIndex(tc.model, tc.index) {
			mustNoError(t, db.Migrator().DropIndex(tc.model, tc.index))
		}
	}
	for _, value := range []any{
		&model.User{}, &model.Group{}, &model.DeviceGroup{}, &model.LoginLog{},
		&model.AuditConn{}, &model.AuditFile{}, &model.ServerAudit{},
		&model.DeviceApiToken{}, &model.DeviceDeployment{},
	} {
		if db.Migrator().HasColumn(value, "organization_id") {
			mustNoError(t, db.Migrator().DropColumn(value, "organization_id"))
		}
	}
	if db.Migrator().HasColumn(&model.User{}, "org_role") {
		mustNoError(t, db.Migrator().DropColumn(&model.User{}, "org_role"))
	}
	if db.Migrator().HasTable(&model.Organization{}) {
		mustNoError(t, db.Migrator().DropTable(&model.Organization{}))
	}
}

const (
	orgVerifiedOwnerGUID = "11111111111111111111111111111111"
	orgGroupOnlyGUID     = "22222222222222222222222222222222"
	orgConflictGUID      = "33333333333333333333333333333333"
	orgUnknownGUID       = "44444444444444444444444444444444"
)

type organization312Fixture struct {
	admin, operator, auditor, alice, bob uint
	verifiedPeerGUID, groupPeerGUID      string
}

func guidPtr(value string) *string { return &value }

// seedOrganization312 creates a pre-313 dataset covering every backfill rule,
// including global staff, self-service users, verified/group/unambiguous peers,
// client audit rows, login logs, user-owned rows and server audits.
func seedOrganization312(t *testing.T, db *gorm.DB) organization312Fixture {
	t.Helper()
	mustNoError(t, autoMigrateModels(db))

	users := []model.User{
		{Username: "admin", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE, GroupId: 1},
		{Username: "operator", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE, GroupId: 1},
		{Username: "auditor", Role: model.RoleAuditor, Status: model.COMMON_STATUS_ENABLE, GroupId: 1},
		{Username: "alice", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE, GroupId: 1},
		{Username: "bob", Role: model.RoleSelfService, Status: model.COMMON_STATUS_DISABLED, GroupId: 1},
	}
	for i := range users {
		mustNoError(t, db.Create(&users[i]).Error)
	}
	groups := []model.Group{
		{Name: "Default Group", Type: model.GroupTypeDefault},
		{Name: "Share Group", Type: model.GroupTypeShare},
		{Name: "ACL Group", Type: 3},
	}
	for i := range groups {
		mustNoError(t, db.Create(&groups[i]).Error)
	}
	deviceGroup := model.DeviceGroup{Name: "Laptops"}
	mustNoError(t, db.Create(&deviceGroup).Error)

	peers := []model.Peer{
		{Id: "verified-peer", UserId: users[3].Id, GroupId: deviceGroup.Id,
			Guid: guidPtr(orgVerifiedOwnerGUID), MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "group-peer", GroupId: deviceGroup.Id,
			Guid: guidPtr(orgGroupOnlyGUID), MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateNone},
		{Id: "conflict-peer", UserId: users[3].Id, GroupId: 9999,
			Guid: guidPtr(orgConflictGUID), MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "unknown-peer",
			Guid: guidPtr(orgUnknownGUID), MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateNone},
	}
	for i := range peers {
		mustNoError(t, db.Create(&peers[i]).Error)
	}
	for _, guid := range []*string{guidPtr(orgVerifiedOwnerGUID), guidPtr(orgGroupOnlyGUID), guidPtr(orgConflictGUID), guidPtr(orgUnknownGUID), nil} {
		mustNoError(t, db.Create(&model.AuditConn{Action: model.AuditActionNew, RegistrationGuid: guid}).Error)
		mustNoError(t, db.Create(&model.AuditFile{Info: "[]", Path: "/tmp", RegistrationGuid: guid}).Error)
	}
	for _, userID := range []uint{users[3].Id, users[4].Id, users[0].Id, 0} {
		mustNoError(t, db.Create(&model.LoginLog{UserId: userID, Client: model.LoginLogClientWebAdmin}).Error)
	}
	for _, userID := range []uint{users[3].Id, users[4].Id} {
		mustNoError(t, db.Create(&model.AddressBook{Id: fmt.Sprintf("peer-%d", userID), UserId: userID, Password: "x", Hash: "y"}).Error)
		mustNoError(t, db.Create(&model.AddressBookCollection{UserId: userID, Name: "col"}).Error)
		mustNoError(t, db.Create(&model.AddressBookCollectionRule{UserId: userID, CollectionId: 1, Type: 1, Rule: 1, ToId: userID}).Error)
		mustNoError(t, db.Create(&model.Tag{UserId: userID, Name: "tag"}).Error)
		mustNoError(t, db.Create(&model.ShareRecord{UserId: userID, PeerId: "peer-1", ShareToken: fmt.Sprintf("share-%d", userID), Password: "x"}).Error)
		mustNoError(t, db.Create(&model.UserToken{UserId: userID, Token: fmt.Sprintf("token-%d", userID)}).Error)
		mustNoError(t, db.Create(&model.UserThird{UserId: userID, OauthUser: model.OauthUser{OpenId: fmt.Sprintf("open-%d", userID)}}).Error)
	}
	for _, userID := range []uint{users[0].Id, users[3].Id} {
		mustNoError(t, db.Create(&model.ServerAudit{OperatorUserId: userID, Action: model.ServerAuditActionPeerDelete, Result: model.ServerAuditResultSuccess}).Error)
	}
	mustNoError(t, db.Create(&model.DeviceApiToken{Name: "token", TokenHash: "a1"}).Error)
	mustNoError(t, db.Create(&model.DeviceDeployment{Id: "peer-1"}).Error)
	// Remove the additive 313 and 314 DDL so the migration must recreate both.
	dropOrganizationSchema314(t, db)
	dropOrganizationSchema313(t, db)
	mustNoError(t, db.Create(&model.Version{Version: 312}).Error)

	return organization312Fixture{
		admin: users[0].Id, operator: users[1].Id, auditor: users[2].Id,
		alice: users[3].Id, bob: users[4].Id,
		verifiedPeerGUID: orgVerifiedOwnerGUID, groupPeerGUID: orgGroupOnlyGUID,
	}
}

func organizationRowCount(t *testing.T, db *gorm.DB, value any, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(value).Where(query, args...).Count(&count).Error; err != nil {
		t.Fatalf("count %T where %s: %v", value, query, err)
	}
	return count
}

func assertOrganizationIndexes(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, tc := range []struct {
		model any
		index string
	}{
		{&model.Organization{}, "idx_organizations_status"},
		{&model.User{}, "idx_users_org"},
		{&model.User{}, "idx_users_org_role"},
		{&model.User{}, "idx_users_org_status"},
		{&model.Group{}, "idx_groups_org"},
		{&model.DeviceGroup{}, "idx_device_groups_org"},
		{&model.LoginLog{}, "idx_login_logs_org"},
		{&model.LoginLog{}, "idx_login_logs_org_created"},
		{&model.LoginLog{}, "idx_login_logs_org_user_created"},
		{&model.AuditConn{}, "idx_audit_conns_org"},
		{&model.AuditConn{}, "idx_audit_conns_org_created"},
		{&model.AuditFile{}, "idx_audit_files_org"},
		{&model.AuditFile{}, "idx_audit_files_org_created"},
		{&model.ServerAudit{}, "idx_server_audits_org"},
		{&model.ServerAudit{}, "idx_server_audits_org_created"},
		{&model.DeviceApiToken{}, "idx_device_api_tokens_org"},
		{&model.DeviceApiToken{}, "idx_device_api_tokens_org_revoked"},
		{&model.DeviceDeployment{}, "idx_device_deployments_org"},
		{&model.Peer{}, "idx_peers_org_match"},
		{&model.Peer{}, "idx_peers_org_id"},
		{&model.User{}, "idx_users_username_key"},
		{&model.User{}, "idx_users_org_email_key"},
		{&model.User{}, "idx_users_org_role_status"},
		{&model.Group{}, "idx_groups_org_type"},
		{&model.DeviceGroup{}, "idx_device_groups_org_name"},
	} {
		if !db.Migrator().HasIndex(tc.model, tc.index) {
			t.Fatalf("missing organization index %s", tc.index)
		}
	}
	if db.Dialector.Name() != "sqlite" {
		return
	}
	for _, index := range []expectedHotPathIndex{
		{name: "idx_peers_org_match", columns: []string{"organization_id", "match_state", "row_id"}},
		{name: "idx_peers_org_id", columns: []string{"organization_id", "id"}},
		{name: "idx_users_username_key", columns: []string{"username_key"}},
		{name: "idx_users_org_email_key", columns: []string{"organization_id", "email_key"}},
		{name: "idx_users_org_role_status", columns: []string{"organization_id", "org_role", "status"}},
		{name: "idx_groups_org_type", columns: []string{"organization_id", "type"}},
		{name: "idx_device_groups_org_name", columns: []string{"organization_id", "name"}},
		{name: "idx_device_api_tokens_org_revoked", columns: []string{"organization_id", "revoked_at"}},
	} {
		assertSQLiteIndexColumns(t, db, index)
	}
}

func assertOrganizationBackfill(t *testing.T, db *gorm.DB, orgID uint, fx organization312Fixture) {
	t.Helper()
	var org model.Organization
	if err := db.First(&org, orgID).Error; err != nil {
		t.Fatalf("read default organization: %v", err)
	}
	if org.Name != service.DefaultOrganizationName || org.Status != model.OrganizationStatusEnabled || org.SeatLimit != 0 {
		t.Fatalf("default organization = %+v", org)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
	}
	if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationBackfillMarker); got != 1 {
		t.Fatalf("313 backfill marker count = %d, want 1", got)
	}
	if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationDataBackfillMarker); got != 1 {
		t.Fatalf("314 backfill marker count = %d, want 1", got)
	}
	if got := organizationRowCount(t, db, &model.MutationGuard{}, "name = ?", model.MutationGuardGlobal); got != 1 {
		t.Fatalf("mutation guard count = %d, want 1", got)
	}
	assertOrganizationIndexes(t, db)
	// Schema 314 attributes peers after the 313 owner/group derivation.
	// conflict-peer points at missing group 9999, so the strict verified-owner
	// rule leaves it unattributed.
	if got := organizationRowCount(t, db, &model.Peer{}, "organization_id = ?", orgID); got != 2 {
		t.Fatalf("org peers = %d, want 2", got)
	}
	if got := organizationRowCount(t, db, &model.Peer{}, "organization_id = 0"); got != 2 {
		t.Fatalf("unattributed peers = %d, want 2", got)
	}

	// Global staff are excluded from org attribution completely.
	for _, tc := range []struct {
		userID uint
		role   model.Role
	}{
		{fx.admin, model.RoleAdmin}, {fx.operator, model.RoleOperator}, {fx.auditor, model.RoleAuditor},
	} {
		var user model.User
		if err := db.First(&user, tc.userID).Error; err != nil {
			t.Fatalf("read global user %d: %v", tc.userID, err)
		}
		if user.OrganizationId != 0 || user.OrgRole != "" || user.Role != tc.role {
			t.Fatalf("global user %d = org %d role %q / %q, want 0 / '' / %q",
				tc.userID, user.OrganizationId, user.OrgRole, user.Role, tc.role)
		}
	}
	if got := organizationRowCount(t, db, &model.User{}, "organization_id = 0"); got != 3 {
		t.Fatalf("global org-0 user count = %d, want 3", got)
	}
	if got := organizationRowCount(t, db, &model.User{}, "organization_id = ? AND org_role = ?", orgID, model.OrgRoleMember); got != 2 {
		t.Fatalf("org member count = %d, want 2", got)
	}
	if got := organizationRowCount(t, db, &model.User{}, "organization_id = ? AND org_role <> ?", orgID, model.OrgRoleMember); got != 0 {
		t.Fatalf("org users with unexpected org_role = %d", got)
	}
	if got := organizationRowCount(t, db, &model.Group{}, "organization_id = ?", orgID); got != 3 {
		t.Fatalf("org groups = %d, want 3", got)
	}
	if got := organizationRowCount(t, db, &model.Group{}, "organization_id = 0"); got != 0 {
		t.Fatalf("unattributed groups = %d, want 0", got)
	}
	if got := organizationRowCount(t, db, &model.DeviceGroup{}, "organization_id = ?", orgID); got != 1 {
		t.Fatalf("org device groups = %d, want 1", got)
	}
	if got := organizationRowCount(t, db, &model.DeviceGroup{}, "organization_id = 0"); got != 0 {
		t.Fatalf("unattributed device groups = %d, want 0", got)
	}
	if got := organizationRowCount(t, db, &model.LoginLog{}, "organization_id = ?", orgID); got != 2 {
		t.Fatalf("org login logs = %d, want 2", got)
	}
	if got := organizationRowCount(t, db, &model.LoginLog{}, "organization_id = 0"); got != 2 {
		t.Fatalf("global login logs = %d, want 2", got)
	}
	for _, value := range []any{&model.AuditConn{}, &model.AuditFile{}} {
		if got := organizationRowCount(t, db, value, "organization_id = ?", orgID); got != 2 {
			t.Fatalf("org %T count = %d, want 2", value, got)
		}
		if got := organizationRowCount(t, db, value, "organization_id = 0"); got != 3 {
			t.Fatalf("unattributed %T count = %d, want 3", value, got)
		}
	}
	if got := organizationRowCount(t, db, &model.ServerAudit{}, "organization_id = 0"); got != 2 {
		t.Fatalf("server audits at 0 = %d, want 2", got)
	}
	if got := organizationRowCount(t, db, &model.DeviceApiToken{}, "organization_id = ?", orgID); got != 1 {
		t.Fatalf("legacy device tokens in default org = %d, want 1", got)
	}
	if got := organizationRowCount(t, db, &model.DeviceApiToken{}, "organization_id = 0"); got != 0 {
		t.Fatalf("unattributed device tokens = %d, want 0", got)
	}
	if got := organizationRowCount(t, db, &model.DeviceDeployment{}, "organization_id = ?", orgID); got != 1 {
		t.Fatalf("legacy device deployments in default org = %d, want 1", got)
	}
	if got := organizationRowCount(t, db, &model.DeviceDeployment{}, "organization_id = 0"); got != 0 {
		t.Fatalf("unattributed device deployments = %d, want 0", got)
	}
	// User-owned tables have no org column; their org is derived from users.
	for _, table := range []string{"address_books", "address_book_collections", "address_book_collection_rules", "tags", "share_records", "user_tokens", "user_thirds"} {
		var count int64
		mustNoError(t, db.Table(table).
			Joins("JOIN users ON users.id = "+table+".user_id").
			Where("users.organization_id = ?", orgID).Count(&count).Error)
		if count != 2 {
			t.Fatalf("%s derived org rows = %d, want 2", table, count)
		}
	}
}

func TestOrganizationMigrationFreshInstall(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			mustNoError(t, Migrate(DatabaseVersion))

			var org model.Organization
			mustNoError(t, db.First(&org).Error)
			if org.Id == 0 || org.Status != model.OrganizationStatusEnabled || org.SeatLimit != 0 {
				t.Fatalf("fresh default organization = %+v", org)
			}
			if got := organizationRowCount(t, db, &model.Organization{}, ""); got != 1 {
				t.Fatalf("organization count = %d, want 1", got)
			}
			if got := latestVersion(t, db); got != DatabaseVersion {
				t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationBackfillMarker); got != 1 {
				t.Fatalf("313 marker count = %d, want 1", got)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationDataBackfillMarker); got != 1 {
				t.Fatalf("314 marker count = %d, want 1", got)
			}
			if got := organizationRowCount(t, db, &model.MutationGuard{}, "name = ?", model.MutationGuardGlobal); got != 1 {
				t.Fatalf("mutation guard count = %d, want 1", got)
			}
			assertOrganizationIndexes(t, db)

			defaultGroupID, err := service.DefaultGroupIdFor(db, org.Id)
			if err != nil {
				t.Fatalf("DefaultGroupIdFor: %v", err)
			}
			var groups []model.Group
			mustNoError(t, db.Order("id asc").Find(&groups).Error)
			if len(groups) != 2 || groups[0].Id != defaultGroupID || groups[0].Type != model.GroupTypeDefault ||
				groups[1].Type != model.GroupTypeShare || groups[0].OrganizationId != org.Id || groups[1].OrganizationId != org.Id {
				t.Fatalf("fresh groups = %+v", groups)
			}
			var admin model.User
			mustNoError(t, db.Where("username = ?", "admin").First(&admin).Error)
			if admin.Role != model.RoleAdmin || admin.OrganizationId != 0 || admin.OrgRole != "" || admin.GroupId != defaultGroupID {
				t.Fatalf("bootstrap admin = %+v", admin)
			}
			wantAdminKey := service.CanonicalIdentityKey("admin")
			if admin.UsernameKey == nil || wantAdminKey == nil || *admin.UsernameKey != *wantAdminKey {
				t.Fatalf("bootstrap admin username_key = %v, want %v", admin.UsernameKey, wantAdminKey)
			}
			if admin.EmailLinkEligible || admin.EmailKey != nil {
				t.Fatalf("bootstrap admin email fields = eligible %v key %v, want false/nil", admin.EmailLinkEligible, admin.EmailKey)
			}
		})
	}
}

// TestOrganizationMigrationUpgrade312To313 keeps its historical name while
// verifying a schema-312 fixture upgrades through the 313 and 314 migrations to
// the current DatabaseVersion.
func TestOrganizationMigrationUpgrade312To313(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			fx := seedOrganization312(t, db)

			mustNoError(t, migrateSchemaAndRecordVersion(db, DatabaseVersion, autoMigrateModels))
			var org model.Organization
			mustNoError(t, db.Order("id asc").First(&org).Error)
			assertOrganizationBackfill(t, db, org.Id, fx)

			// Idempotency: a second migration run changes no attributed rows or markers.
			before := organizationRowCount(t, db, &model.User{}, "organization_id = ?", org.Id)
			mustNoError(t, migrateSchemaAndRecordVersion(db, DatabaseVersion, autoMigrateModels))
			if got := organizationRowCount(t, db, &model.User{}, "organization_id = ?", org.Id); got != before {
				t.Fatalf("repeat migration changed org user count from %d to %d", before, got)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationBackfillMarker); got != 1 {
				t.Fatalf("repeat migration 313 marker count = %d, want 1", got)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationDataBackfillMarker); got != 1 {
				t.Fatalf("repeat migration 314 marker count = %d, want 1", got)
			}

			// Marker gate: rows left at org 0 after the migration (e.g. created by
			// a downgraded binary) must never be silently attributed by the 313 or
			// 314 backfills on re-upgrade. The separate flag-on startup
			// attribution is the explicit exception.
			mustNoError(t, db.Create(&model.User{Username: "post-downgrade", Role: model.RoleSelfService, GroupId: 1}).Error)
			mustNoError(t, db.Create(&model.LoginLog{UserId: fx.alice, Client: model.LoginLogClientWebAdmin}).Error)
			mustNoError(t, migrateOrganizationBackfill(db, DatabaseVersion))
			mustNoError(t, migrateOrganizationDataBackfill(db, DatabaseVersion))
			var lateUser model.User
			mustNoError(t, db.Where("username = ?", "post-downgrade").First(&lateUser).Error)
			if lateUser.OrganizationId != 0 || lateUser.OrgRole != "" {
				t.Fatalf("post-migration org-0 user was attributed: %+v", lateUser)
			}
			if got := organizationRowCount(t, db, &model.LoginLog{}, "organization_id = 0"); got != 3 {
				t.Fatalf("post-migration org-0 login logs = %d, want 3", got)
			}
		})
	}
}

func TestOrganizationMigrationFailureRollsBackDataAndMarker(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			fx := seedOrganization312(t, db)

			injectedFailure := errors.New("injected backfill failure")
			organizationBackfillFault = func(tx *gorm.DB) error {
				// Prove every backfill update ran inside this transaction before
				// failing, so the rollback assertions below are not vacuous.
				for _, table := range []struct {
					model any
					label string
					want  int64
				}{
					{&model.User{}, "users", 2},
					{&model.LoginLog{}, "login_logs", 2},
					{&model.AuditConn{}, "audit_conns", 2},
					{&model.AuditFile{}, "audit_files", 2},
				} {
					var attributed int64
					if err := tx.Model(table.model).Where("organization_id <> 0").Count(&attributed).Error; err != nil {
						return err
					}
					if attributed != table.want {
						// Not the injected sentinel: the test treats a precondition
						// miss as a hard failure instead of a successful rollback.
						return fmt.Errorf("expected %d attributed %s inside the transaction, got %d", table.want, table.label, attributed)
					}
				}
				return injectedFailure
			}
			t.Cleanup(func() { organizationBackfillFault = nil })
			err := migrateSchemaAndRecordVersion(db, DatabaseVersion, autoMigrateModels)
			if !errors.Is(err, injectedFailure) {
				t.Fatalf("migration error = %v, want injected backfill failure after all data updates", err)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationBackfillMarker); got != 0 {
				t.Fatalf("marker survived rolled-back backfill: %d", got)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationDataBackfillMarker); got != 0 {
				t.Fatalf("314 marker survived rolled-back backfill: %d", got)
			}
			if got := organizationRowCount(t, db, &model.Organization{}, ""); got != 0 {
				t.Fatalf("default organization survived rolled-back backfill: %d", got)
			}
			for _, tc := range []struct {
				model any
				label string
			}{
				{&model.Group{}, "groups"}, {&model.DeviceGroup{}, "device_groups"},
				{&model.User{}, "users"}, {&model.LoginLog{}, "login_logs"},
				{&model.AuditConn{}, "audit_conns"}, {&model.AuditFile{}, "audit_files"},
			} {
				if got := organizationRowCount(t, db, tc.model, "organization_id <> 0"); got != 0 {
					t.Fatalf("partial attribution of %s survived rollback: %d", tc.label, got)
				}
			}
			var v model.Version
			if err := db.Last(&v).Error; err != nil {
				t.Fatalf("read version: %v", err)
			}
			if v.Version != 312 {
				t.Fatalf("recorded version after failed migration = %d, want 312", v.Version)
			}

			// A clean retry after the failure completes the marker-gated backfill.
			organizationBackfillFault = nil
			mustNoError(t, migrateSchemaAndRecordVersion(db, DatabaseVersion, autoMigrateModels))
			var org model.Organization
			mustNoError(t, db.Order("id asc").First(&org).Error)
			assertOrganizationBackfill(t, db, org.Id, fx)
		})
	}
}

// TestOrganizationMigrationBackupRestoreDrill exercises a real backup/restore
// cycle on SQLite without external dump clients: VACUUM INTO produces a
// consistent standalone database file, which is then opened as the restored
// database and migrated. The second cycle documents downgrade/restore
// semantics: once the backfill marker is durable in a backup, restoring it and
// re-running Migrate never auto-attributes org-0 rows created later.
func TestOrganizationMigrationBackupRestoreDrill(t *testing.T) {
	openSQLite := func(path string) (*gorm.DB, *sql.DB) {
		t.Helper()
		db, err := gorm.Open(sqlite.Open(path), &gorm.Config{
			Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
			DisableForeignKeyConstraintWhenMigrating: true,
		})
		if err != nil {
			t.Fatalf("open sqlite %s: %v", path, err)
		}
		sqlDB, err := db.DB()
		mustNoError(t, err)
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db, sqlDB
	}
	backupSQLite := func(db *gorm.DB, path string) {
		t.Helper()
		mustNoError(t, db.Exec("VACUUM INTO ?", path).Error)
	}

	dir := t.TempDir()
	source, sourceSQL := openSQLite(filepath.Join(dir, "pre313.db"))
	setOrganizationMigrationGlobals(t, source, "sqlite")
	fx := seedOrganization312(t, source)

	pre313Backup := filepath.Join(dir, "pre313-backup.db")
	backupSQLite(source, pre313Backup)
	mustNoError(t, sourceSQL.Close())

	restored, _ := openSQLite(pre313Backup)
	setOrganizationMigrationGlobals(t, restored, "sqlite")
	mustNoError(t, Migrate(DatabaseVersion))

	var org model.Organization
	mustNoError(t, restored.Order("id asc").First(&org).Error)
	assertOrganizationBackfill(t, restored, org.Id, fx)

	// Simulate a self-service row left at org 0 (downgraded binary or explicit
	// unassignment), then back up the 313 database, restore it and re-migrate.
	late := model.User{
		Username: "post-restore-org0", Role: model.RoleSelfService,
		Status: model.COMMON_STATUS_ENABLE, GroupId: 1,
	}
	mustNoError(t, restored.Create(&late).Error)
	post313Backup := filepath.Join(dir, "post313-backup.db")
	backupSQLite(restored, post313Backup)

	restored313, _ := openSQLite(post313Backup)
	setOrganizationMigrationGlobals(t, restored313, "sqlite")
	mustNoError(t, Migrate(DatabaseVersion))

	if got := organizationRowCount(t, restored313, &model.DataMigration{}, "name = ?", organizationBackfillMarker); got != 1 {
		t.Fatalf("313 backfill marker count after restore = %d, want 1", got)
	}
	if got := organizationRowCount(t, restored313, &model.DataMigration{}, "name = ?", organizationDataBackfillMarker); got != 1 {
		t.Fatalf("314 backfill marker count after restore = %d, want 1", got)
	}
	var checked model.User
	mustNoError(t, restored313.Where("username = ?", late.Username).First(&checked).Error)
	if checked.OrganizationId != 0 || checked.OrgRole != "" {
		t.Fatalf("restored org-0 self-service user was re-attributed: %+v", checked)
	}
	if got := organizationRowCount(t, restored313, &model.User{}, "organization_id = ? AND org_role = ?", org.Id, model.OrgRoleMember); got != 2 {
		t.Fatalf("org member count after restore = %d, want 2", got)
	}
	if got := organizationRowCount(t, restored313, &model.Group{}, "organization_id = ?", org.Id); got != 3 {
		t.Fatalf("org groups after restore = %d, want 3", got)
	}
	if got := organizationRowCount(t, restored313, &model.LoginLog{}, "organization_id = ?", org.Id); got != 2 {
		t.Fatalf("org login logs after restore = %d, want 2", got)
	}
}
