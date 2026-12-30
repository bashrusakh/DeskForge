package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

const (
	testOrganizationMemberSQLiteLimit = 999
	sqliteLimitVariableNumberID       = 9
)

func openOrganizationMemberTokenTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "organization-member-tokens.db") +
		"?_txlock=immediate&_busy_timeout=5000"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(orgUsersTestModels()...); err != nil {
		t.Fatalf("migrate organization member token tables: %v", err)
	}
	return db
}

func setOrganizationMemberSQLiteVariableLimit(t *testing.T, db *gorm.DB, limit int) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sqlite handle: %v", err)
	}
	conn, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatalf("acquire sqlite connection: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.Raw(func(driverConn any) error {
		limiter, ok := driverConn.(interface{ SetLimit(int, int) int })
		if !ok {
			return fmt.Errorf("sqlite connection %T does not support SetLimit", driverConn)
		}
		if previous := limiter.SetLimit(sqliteLimitVariableNumberID, limit); previous < 0 {
			return errors.New("sqlite SetLimit failed")
		}
		return nil
	}); err != nil {
		t.Fatalf("set sqlite variable limit: %v", err)
	}
}

func TestDisableOrganizationMemberTokenRevocation(t *testing.T) {
	t.Run("large member set stays within sqlite placeholder limit", func(t *testing.T) {
		db := openOrganizationMemberTokenTestDB(t)
		env := newOrgUsersServiceEnv(t, db)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("Large Member Organization", 0)
		otherOrg := env.createOrg("Outside Member Organization", 0)
		admin := env.createUser("large-org-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

		const memberCount = 1200
		members := make([]model.User, memberCount)
		for i := range members {
			members[i] = model.User{
				Username:       fmt.Sprintf("large-org-member-%04d", i),
				Role:           model.RoleSelfService,
				OrganizationId: org.Id,
				OrgRole:        model.OrgRoleMember,
				Status:         model.COMMON_STATUS_ENABLE,
			}
		}
		if err := db.CreateInBatches(&members, 200).Error; err != nil {
			t.Fatalf("seed large organization members: %v", err)
		}
		expiresAt := time.Now().Add(time.Hour).Unix()
		tokens := make([]model.UserToken, 0, memberCount+2)
		for i := range members {
			tokens = append(tokens, model.UserToken{
				UserId: members[i].Id, Token: fmt.Sprintf("large-org-member-token-%04d", i), ExpiredAt: expiresAt,
			})
		}
		tokens = append(tokens,
			model.UserToken{UserId: members[0].Id, Token: "large-org-member-token-extra-first", ExpiredAt: expiresAt},
			model.UserToken{UserId: members[memberCount-1].Id, Token: "large-org-member-token-extra-last", ExpiredAt: expiresAt},
		)
		if err := db.CreateInBatches(&tokens, 200).Error; err != nil {
			t.Fatalf("seed large organization member tokens: %v", err)
		}

		staff := []*model.User{
			env.createUser("large-org-staff-admin", model.RoleAdmin, org.Id, "", model.COMMON_STATUS_ENABLE),
			env.createUser("large-org-staff-operator", model.RoleOperator, org.Id, "", model.COMMON_STATUS_ENABLE),
			env.createUser("large-org-staff-auditor", model.RoleAuditor, org.Id, "", model.COMMON_STATUS_ENABLE),
		}
		outside := env.createUser("large-org-outside-member", model.RoleSelfService, otherOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		preservedTokens := make([]string, 0, len(staff)+1)
		for i, user := range staff {
			token := fmt.Sprintf("large-org-preserved-staff-token-%d", i)
			env.addToken(user, token)
			preservedTokens = append(preservedTokens, token)
		}
		env.addToken(outside, "large-org-preserved-outside-token")
		preservedTokens = append(preservedTokens, "large-org-preserved-outside-token")

		setOrganizationMemberSQLiteVariableLimit(t, db, testOrganizationMemberSQLiteLimit)
		var tokenDeleteVarCounts []int
		const captureCallback = "test:capture_large_org_member_token_delete_vars"
		if err := db.Callback().Delete().After("gorm:delete").Register(captureCallback, func(tx *gorm.DB) {
			table := tx.Statement.Table
			if tx.Statement.Schema != nil {
				table = tx.Statement.Schema.Table
			}
			if table == "user_tokens" {
				tokenDeleteVarCounts = append(tokenDeleteVarCounts, len(tx.Statement.Vars))
			}
		}); err != nil {
			t.Fatalf("register token delete capture callback: %v", err)
		}
		t.Cleanup(func() { _ = db.Callback().Delete().Remove(captureCallback) })

		updated, revoked, err := DisableOrganizationAudited(db, admin, org.Id)
		if err != nil {
			t.Fatalf("disable large organization: %v", err)
		}
		if updated == nil || updated.Status != model.OrganizationStatusDisabled {
			t.Fatalf("disabled organization = %+v, want status disabled", updated)
		}
		if want := int64(len(tokens)); revoked != want {
			t.Fatalf("revoked member token count = %d, want %d", revoked, want)
		}
		if len(tokenDeleteVarCounts) == 0 {
			t.Fatal("disable issued no member token delete statement")
		}
		for _, count := range tokenDeleteVarCounts {
			if count > testOrganizationMemberSQLiteLimit {
				t.Fatalf("member token delete parameter count = %d, want <= %d", count, testOrganizationMemberSQLiteLimit)
			}
		}

		var remainingMemberTokens int64
		if err := db.Model(&model.UserToken{}).
			Where("token LIKE ?", "large-org-member-token-%").Count(&remainingMemberTokens).Error; err != nil {
			t.Fatalf("count remaining member tokens: %v", err)
		}
		if remainingMemberTokens != 0 {
			t.Fatalf("remaining member tokens = %d, want 0", remainingMemberTokens)
		}
		var preservedCount int64
		if err := db.Model(&model.UserToken{}).
			Where("token IN ?", preservedTokens).Count(&preservedCount).Error; err != nil {
			t.Fatalf("count preserved tokens: %v", err)
		}
		if preservedCount != int64(len(preservedTokens)) {
			t.Fatalf("preserved staff/outside tokens = %d, want %d", preservedCount, len(preservedTokens))
		}
		audits := env.auditRows(org.Id, model.ServerAuditActionOrganizationDisable)
		if len(audits) != 1 || !strings.Contains(audits[0].Context, fmt.Sprintf("revoked_sessions=%d", len(tokens))) {
			t.Fatalf("disable audits = %+v, want one audit with revoked_sessions=%d", audits, len(tokens))
		}
	})

	t.Run("member role transition between scans still revokes tokens", func(t *testing.T) {
		forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
			env := newOrgUsersServiceEnv(t, db)
			org := env.createOrg("Role Transition "+name, 0)
			admin := env.createUser("role-transition-admin-"+name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			member := env.createUser("role-transition-member-"+name, model.RoleOperator, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
			env.addToken(member, "role-transition-token-"+name)
			armed := true
			round4QueryAfter(t, db, "test:role_transition_between_member_scans", func(tx *gorm.DB) {
				if !armed || lockTestTable(tx) != "users" || !lockTestLocksUpdate(tx) {
					return
				}
				if _, inTx := tx.Statement.ConnPool.(gorm.TxCommitter); !inTx {
					return
				}
				armed = false
				if err := tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE users SET role = ? WHERE id = ?", string(model.RoleSelfService), member.Id).Error; err != nil {
					_ = tx.AddError(err)
				}
			})
			updated, revoked, err := DisableOrganizationAudited(db, admin, org.Id)
			testRequire(t, err == nil && updated != nil && updated.Status == model.OrganizationStatusDisabled && revoked == 1, "disable during role transition org=%+v revoked=%d armed=%v err=%v", updated, revoked, armed, err)
			var remaining int64
			testRequire(t, db.Model(&model.UserToken{}).Where("user_id = ?", member.Id).Count(&remaining).Error == nil && remaining == 0, "member tokens after disable = %d, want 0", remaining)
		})
	})

	t.Run("injected member token delete failure rolls back disable", func(t *testing.T) {
		db := openOrganizationMemberTokenTestDB(t)
		env := newOrgUsersServiceEnv(t, db)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("Rollback Organization", 0)
		admin := env.createUser("rollback-org-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		member := env.createUser("rollback-org-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		memberToken := env.addToken(member, "rollback-org-member-token")
		deviceToken := &model.DeviceApiToken{
			OrganizationId: org.Id, Name: "rollback-org-device-token",
			TokenHash: strings.Repeat("a", 64), CreatedByUserId: admin.Id,
		}
		if err := db.Create(deviceToken).Error; err != nil {
			t.Fatalf("seed rollback device token: %v", err)
		}
		deployment := &model.DeviceDeployment{
			OrganizationId: org.Id, Id: "rollback-org-deployment",
			UuidHex: strings.Repeat("b", 32), PkHex: strings.Repeat("c", 64),
			TokenId: deviceToken.Id, ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}
		if err := db.Create(deployment).Error; err != nil {
			t.Fatalf("seed rollback deployment: %v", err)
		}

		const deleteCallback = "test:inject_org_member_token_delete_failure"
		if err := db.Callback().Delete().Before("gorm:delete").Register(deleteCallback, func(tx *gorm.DB) {
			table := tx.Statement.Table
			if tx.Statement.Schema != nil {
				table = tx.Statement.Schema.Table
			}
			if table == "user_tokens" {
				tx.AddError(errors.New("injected member token delete failure"))
			}
		}); err != nil {
			t.Fatalf("register delete failure callback: %v", err)
		}
		t.Cleanup(func() { _ = db.Callback().Delete().Remove(deleteCallback) })

		if _, _, err := DisableOrganizationAudited(db, admin, org.Id); err == nil {
			t.Fatal("disable succeeded despite injected member token delete failure")
		}
		var storedOrg model.Organization
		if err := db.First(&storedOrg, org.Id).Error; err != nil || storedOrg.Status != model.OrganizationStatusEnabled {
			t.Fatalf("organization after failed disable = %+v err=%v, want enabled", storedOrg, err)
		}
		var tokenCount int64
		if err := db.Model(&model.UserToken{}).Where("id = ?", memberToken.Id).Count(&tokenCount).Error; err != nil || tokenCount != 1 {
			t.Fatalf("member token after failed disable = %d err=%v, want 1", tokenCount, err)
		}
		var storedDeviceToken model.DeviceApiToken
		if err := db.First(&storedDeviceToken, deviceToken.Id).Error; err != nil || storedDeviceToken.RevokedAt != 0 {
			t.Fatalf("device token after failed disable = %+v err=%v, want unrevoked", storedDeviceToken, err)
		}
		var deploymentCount int64
		if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", deployment.Id).Count(&deploymentCount).Error; err != nil || deploymentCount != 1 {
			t.Fatalf("deployment after failed disable = %d err=%v, want 1", deploymentCount, err)
		}
		if audits := env.auditRows(org.Id, model.ServerAuditActionOrganizationDisable); len(audits) != 0 {
			t.Fatalf("failed disable wrote %d audit rows, want 0", len(audits))
		}
	})
}
