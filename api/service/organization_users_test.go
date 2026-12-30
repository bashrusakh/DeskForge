package service

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/lock"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

type orgUsersServiceEnv struct {
	t      *testing.T
	db     *gorm.DB
	svc    *LicenseService
	cfg    *config.Config
	now    time.Time
	events *[]string
}

func orgUsersTestModels() []any {
	return []any{
		&model.Organization{}, &model.Group{}, &model.User{}, &model.UserToken{},
		&model.ServerAudit{}, &model.Peer{}, &model.MFAChallenge{}, &model.UserThird{},
		&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{},
		&model.DeviceGroupGrant{}, &model.License{}, &model.LicenseActivation{}, &model.Oauth{},
		&model.DeviceGroup{}, &model.DeviceApiToken{}, &model.DeviceDeployment{}, &model.AccessPolicy{},
	}
}

func dropOrgUsersTestTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, value := range []any{
		&model.DeviceGroupGrant{}, &model.AddressBookCollectionRule{},
		&model.AddressBookCollection{}, &model.AddressBook{}, &model.UserThird{},
		&model.MFAChallenge{}, &model.UserToken{}, &model.Peer{}, &model.ServerAudit{},
		&model.DeviceDeployment{}, &model.DeviceApiToken{}, &model.DeviceGroup{}, &model.AccessPolicy{},
		&model.User{}, &model.Group{}, &model.Organization{}, &model.License{},
		&model.LicenseActivation{}, &model.Oauth{},
	} {
		if db.Migrator().HasTable(value) {
			if err := db.Migrator().DropTable(value); err != nil {
				t.Fatalf("drop table: %v", err)
			}
		}
	}
}

func openOrgUsersSQLite(t *testing.T, path string, maxConns int) *gorm.DB {
	t.Helper()
	dsn := path
	if path == ":memory:" {
		dsn = ":memory:"
	} else {
		dsn = path + "?_txlock=immediate&_busy_timeout=5000"
	}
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
	sqlDB.SetMaxOpenConns(maxConns)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(orgUsersTestModels()...); err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}
	return db
}

func newOrgUsersServiceEnv(t *testing.T, db *gorm.DB) *orgUsersServiceEnv {
	t.Helper()
	previousDB, previousServices, previousConfig, previousLogger, previousLock := DB, AllService, Config, Logger, Lock
	previousGlobalConfig, previousGlobalLogger := global.Config, global.Logger
	t.Cleanup(func() {
		DB, AllService, Config, Logger, Lock = previousDB, previousServices, previousConfig, previousLogger, previousLock
		global.Config, global.Logger = previousGlobalConfig, previousGlobalLogger
	})
	cfg := &config.Config{}
	Config = cfg
	global.Config = config.Config{}
	DB = db
	Logger = slog.New(slog.DiscardHandler)
	global.Logger = slog.New(slog.DiscardHandler)
	Lock = lock.NewLocal()
	env := &orgUsersServiceEnv{t: t, db: db, cfg: cfg, now: time.Now().UTC()}
	env.svc = &LicenseService{Now: func() time.Time { return env.now }}
	AllService = &Service{
		UserService:        &UserService{},
		GroupService:       &GroupService{},
		PeerService:        &PeerService{},
		LicenseService:     env.svc,
		LdapService:        &LdapService{},
		OauthService:       &OauthService{},
		ServerAuditService: &ServerAuditService{},
		AddressBookService: &AddressBookService{},
	}
	return env
}

func newOrgUsersMemoryEnv(t *testing.T) *orgUsersServiceEnv {
	t.Helper()
	return newOrgUsersServiceEnv(t, openOrgUsersSQLite(t, ":memory:", 1))
}

func newOrgUsersFileEnv(t *testing.T) *orgUsersServiceEnv {
	t.Helper()
	db := openOrgUsersSQLite(t, filepath.Join(t.TempDir(), "org-users.db"), 4)
	return newOrgUsersServiceEnv(t, db)
}

func (e *orgUsersServiceEnv) createOrg(name string, seatLimit int) *model.Organization {
	e.t.Helper()
	org, err := CreateOrganization(e.db, &model.Organization{Name: name, SeatLimit: seatLimit})
	if err != nil {
		e.t.Fatalf("create organization %q: %v", name, err)
	}
	return org
}

func (e *orgUsersServiceEnv) createUser(username string, role model.Role, orgID uint, orgRole string, status model.StatusCode) *model.User {
	e.t.Helper()
	u := &model.User{
		Username: username, Role: role, OrganizationId: orgID, OrgRole: orgRole, Status: status,
	}
	if err := e.db.Create(u).Error; err != nil {
		e.t.Fatalf("create user %q: %v", username, err)
	}
	return u
}

func (e *orgUsersServiceEnv) addToken(user *model.User, token string) *model.UserToken {
	e.t.Helper()
	ut := &model.UserToken{UserId: user.Id, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix()}
	if err := e.db.Create(ut).Error; err != nil {
		e.t.Fatalf("create token %q: %v", token, err)
	}
	return ut
}

func (e *orgUsersServiceEnv) scope(orgID uint) Scope {
	return Scope{OrgId: orgID}
}

func (e *orgUsersServiceEnv) auditRows(orgID uint, action string) []model.ServerAudit {
	e.t.Helper()
	var rows []model.ServerAudit
	query := e.db.Model(&model.ServerAudit{})
	if action != "" {
		query = query.Where("action = ?", action)
	}
	if orgID != 0 {
		query = query.Where("organization_id = ?", orgID)
	}
	if err := query.Order("id asc").Find(&rows).Error; err != nil {
		e.t.Fatal(err)
	}
	return rows
}

func uintString(v uint) string { return strconv.FormatUint(uint64(v), 10) }

func (e *orgUsersServiceEnv) userCount(username string) int64 {
	e.t.Helper()
	var count int64
	if err := e.db.Model(&model.User{}).Where("username = ?", username).Count(&count).Error; err != nil {
		e.t.Fatal(err)
	}
	return count
}

func (e *orgUsersServiceEnv) configureLicense(features []string, quotas map[string]uint64, notBefore, expiresAt time.Time) {
	e.t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	e.cfg.License.PublicKeys = base64.StdEncoding.EncodeToString(pub)
	payload := model.LicensePayload{
		Version:       LicenseArtifactVersion,
		LicenseId:     "org-user-license",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "org-user-install"},
		Features:      features,
		Quotas:        quotas,
		IssuedAt:      notBefore.Unix(),
		NotBefore:     notBefore.Unix(),
		ExpiresAt:     expiresAt.Unix(),
		PolicyVersion: "2026.1",
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.svc.Import(signLicenseArtifact(payloadBytes, priv)); err != nil {
		e.t.Fatalf("import license: %v", err)
	}
	if err := e.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		e.t.Fatalf("set license profile: %v", err)
	}
}

func orgUserErrorCode(err error) string {
	var rejection interface {
		error
		EntitlementCode() string
		EntitlementMessage() string
	}
	if errors.As(err, &rejection) {
		return rejection.EntitlementCode()
	}
	return ""
}

func TestOrgUserValidationSeatQuotaAndAudit(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	orgA := env.createOrg("Alpha", 2)
	orgB := env.createOrg("Beta", 0)
	globalAdmin := env.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	orgAdmin := env.createUser("org-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	member := env.createUser("member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	disabledMember := env.createUser("disabled-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	staffInOrg := env.createUser("staff-a", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	foreignAdmin := env.createUser("foreign-admin", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	tokenMember := env.addToken(member, "member-token")
	tokenOther := env.addToken(orgAdmin, "org-admin-token")

	authScope := env.scope(orgA.Id)
	status, err := OrgLicenseStatusForScope(env.db, authScope)
	if err != nil {
		t.Fatalf("org license status: %v", err)
	}
	if status.SeatsUsed != 2 || status.SeatLimit != 2 {
		t.Fatalf("seats used = %d/%d, want 2/2", status.SeatsUsed, status.SeatLimit)
	}
	if disabledMember.Status != model.COMMON_STATUS_DISABLED || staffInOrg.Role != model.RoleAdmin {
		t.Fatalf("fixtures = disabled=%+v staff=%+v", disabledMember, staffInOrg)
	}
	if _, err := CreateOrgUserAudited(env.db, orgAdmin.Id, authScope, OrgUserCreateInput{Username: "over-limit"}); !errors.Is(err, ErrOrgSeatLimitExceeded) {
		t.Fatalf("create at seat limit error = %v, want ErrOrgSeatLimitExceeded", err)
	}
	if env.userCount("over-limit") != 0 || len(env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserCreate)) != 0 {
		t.Fatal("rejected create wrote a row or audit")
	}
	disabled, err := CreateOrgUserAudited(env.db, orgAdmin.Id, authScope, OrgUserCreateInput{
		Username: "created-disabled", Status: intPtr(int(model.COMMON_STATUS_DISABLED)),
	})
	if err != nil {
		t.Fatalf("create disabled at seat limit: %v", err)
	}
	defaultGroup, err := DefaultGroupIdFor(env.db, orgA.Id)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Status != model.COMMON_STATUS_DISABLED || disabled.OrganizationId != orgA.Id ||
		disabled.OrgRole != model.OrgRoleMember || disabled.Role != model.RoleSelfService ||
		disabled.GroupId != defaultGroup || disabled.Password != "" {
		t.Fatalf("disabled created user = %+v", disabled)
	}
	createAudits := env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserCreate)
	if len(createAudits) != 1 || createAudits[0].ObjectId != uintString(disabled.Id) ||
		createAudits[0].OperatorUserId != orgAdmin.Id || createAudits[0].OrganizationId != orgA.Id {
		t.Fatalf("create audit = %+v", createAudits)
	}
	if msg := createAudits[0].Context; !strings.Contains(msg, "org_role=org_member") ||
		!strings.Contains(msg, "status=->disabled") || strings.Contains(msg, "created-disabled") {
		t.Fatalf("create audit context = %q", msg)
	}
	if _, err := UpdateOrgUserStatusAudited(env.db, orgAdmin.Id, authScope, OrgUserStatusInput{
		Id: disabled.Id, Status: model.COMMON_STATUS_ENABLE,
	}); !errors.Is(err, ErrOrgSeatLimitExceeded) {
		t.Fatalf("enable at seat limit error = %v, want ErrOrgSeatLimitExceeded", err)
	}
	if env.userCount("created-disabled") != 1 || len(env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserStatus)) != 0 {
		t.Fatal("rejected enable changed state or wrote audit")
	}

	if _, err := UpdateOrgUserStatusAudited(env.db, orgAdmin.Id, authScope, OrgUserStatusInput{
		Id: member.Id, Status: model.COMMON_STATUS_DISABLED,
	}); err != nil {
		t.Fatalf("disable member: %v", err)
	}
	var remainingMemberTokens int64
	if err := env.db.Model(&model.UserToken{}).Where("token = ?", tokenMember.Token).Count(&remainingMemberTokens).Error; err != nil || remainingMemberTokens != 0 {
		t.Fatalf("member token after disable = %d (%v), want 0", remainingMemberTokens, err)
	}
	var remainingOther int64
	if err := env.db.Model(&model.UserToken{}).Where("token = ?", tokenOther.Token).Count(&remainingOther).Error; err != nil || remainingOther != 1 {
		t.Fatalf("other token after disable = %d (%v), want 1", remainingOther, err)
	}
	statusAudits := env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserStatus)
	if len(statusAudits) != 1 || !strings.Contains(statusAudits[0].Context, "status=enabled->disabled") ||
		!strings.Contains(statusAudits[0].Context, "revoked_sessions=1") {
		t.Fatalf("status audit = %+v", statusAudits)
	}

	ownGroup := env.addOrgGroup(orgA.Id, "Org A Team")
	foreignGroup := env.addOrgGroup(orgB.Id, "Org B Team")
	globalGroup := &model.Group{Name: "Server Group", OrganizationId: 0, Type: 3}
	if err := env.db.Create(globalGroup).Error; err != nil {
		t.Fatal(err)
	}
	created, err := CreateOrgUserAudited(env.db, orgAdmin.Id, authScope, OrgUserCreateInput{
		Username: " NewUser ", Email: "new@example.com", Nickname: "New", Remark: "note",
		Password: "correct-horse", GroupId: ownGroup.Id, Role: string(model.RoleSelfService),
	})
	if err != nil {
		t.Fatalf("create with formatted username and password: %v", err)
	}
	if created.Username != "newuser" || created.Password == "" || created.GroupId != ownGroup.Id ||
		created.OrgRole != model.OrgRoleMember || created.Role != model.RoleSelfService {
		t.Fatalf("created user = %+v", created)
	}
	if ok, _, err := utils.VerifyPassword(created.Password, "correct-horse"); err != nil || !ok {
		t.Fatalf("stored password hash not verifiable: ok=%v err=%v", ok, err)
	}
	auditRaw := created.Username + created.Email
	for _, row := range env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserCreate) {
		for _, secret := range []string{auditRaw, "correct-horse", "newuser", "new@example.com", "member-token"} {
			if strings.Contains(row.Context, secret) {
				t.Fatalf("audit context leaked %q: %s", secret, row.Context)
			}
		}
	}
	status, err = OrgLicenseStatusForScope(env.db, authScope)
	if err != nil || status.SeatsUsed != 2 {
		t.Fatalf("seats after disable/create = %+v err=%v", status, err)
	}

	if err := env.db.Model(&model.Organization{}).Where("id = ?", orgA.Id).Update("seat_limit", 1).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := CreateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserCreateInput{Username: "lowered"}); !errors.Is(err, ErrOrgSeatLimitExceeded) {
		t.Fatalf("lowered seat limit create error = %v", err)
	}
	if _, err := UpdateOrgUserStatusAudited(env.db, globalAdmin.Id, authScope, OrgUserStatusInput{
		Id: created.Id, Status: model.COMMON_STATUS_DISABLED,
	}); err != nil {
		t.Fatalf("disable while over lowered limit: %v", err)
	}

	beforeUsers := countAllOrgUsers(t, env.db)
	beforeAudits := len(env.auditRows(0, ""))
	invalidCreates := []struct {
		name  string
		input OrgUserCreateInput
		want  error
	}{
		{"short username after format", OrgUserCreateInput{Username: " a "}, ErrOrgUserUsernameInvalid},
		{"long username", OrgUserCreateInput{Username: strings.Repeat("a", 33)}, ErrOrgUserUsernameInvalid},
		{"bad password", OrgUserCreateInput{Username: "bad-password", Password: "abc"}, ErrOrgUserPasswordInvalid},
		{"bad status", OrgUserCreateInput{Username: "bad-status", Status: intPtr(3)}, ErrOrgUserStatusInvalid},
		{"zero status", OrgUserCreateInput{Username: "zero-status", Status: intPtr(0)}, ErrOrgUserStatusInvalid},
		{"bad org role", OrgUserCreateInput{Username: "bad-role", OrgRole: strPtr("owner")}, ErrOrgUserOrgRoleInvalid},
		{"empty org role", OrgUserCreateInput{Username: "empty-role", OrgRole: strPtr("")}, ErrOrgUserOrgRoleInvalid},
		{"global role admin", OrgUserCreateInput{Username: "role-admin", Role: string(model.RoleAdmin)}, ErrOrgUserRoleForbidden},
		{"global role operator", OrgUserCreateInput{Username: "role-operator", Role: string(model.RoleOperator)}, ErrOrgUserRoleForbidden},
		{"global role auditor", OrgUserCreateInput{Username: "role-auditor", Role: string(model.RoleAuditor)}, ErrOrgUserRoleForbidden},
		{"unknown role", OrgUserCreateInput{Username: "role-owner", Role: "owner"}, ErrOrgUserRoleForbidden},
		{"foreign group", OrgUserCreateInput{Username: "foreign-group", GroupId: foreignGroup.Id}, ErrOrgUserGroupInvalid},
		{"global group", OrgUserCreateInput{Username: "global-group", GroupId: globalGroup.Id}, ErrOrgUserGroupInvalid},
	}
	for _, tc := range invalidCreates {
		t.Run("invalid create "+tc.name, func(t *testing.T) {
			if _, err := CreateOrgUserAudited(env.db, globalAdmin.Id, authScope, tc.input); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if got := countAllOrgUsers(t, env.db); got != beforeUsers {
				t.Fatalf("user count = %d, want %d", got, beforeUsers)
			}
		})
	}
	if got := len(env.auditRows(0, "")); got != beforeAudits {
		t.Fatalf("invalid creates wrote audits: %d -> %d", beforeAudits, got)
	}

	invalidUpdates := []struct {
		name  string
		input OrgUserUpdateInput
		want  error
	}{
		{"missing id", OrgUserUpdateInput{}, ErrOrgUserIDInvalid},
		{"no update", OrgUserUpdateInput{Id: member.Id}, ErrOrgUserNoUpdate},
		{"status forbidden", OrgUserUpdateInput{Id: member.Id, Status: intPtr(1)}, ErrOrgUserStatusNotAllowed},
		{"role injection", OrgUserUpdateInput{Id: member.Id, Role: string(model.RoleAdmin)}, ErrOrgUserRoleForbidden},
		{"zero group", OrgUserUpdateInput{Id: member.Id, GroupId: uintPtr(0)}, ErrOrgUserGroupInvalid},
		{"foreign group", OrgUserUpdateInput{Id: member.Id, GroupId: uintPtr(foreignGroup.Id)}, ErrOrgUserGroupInvalid},
		{"global group", OrgUserUpdateInput{Id: member.Id, GroupId: uintPtr(globalGroup.Id)}, ErrOrgUserGroupInvalid},
		{"invalid org role", OrgUserUpdateInput{Id: member.Id, OrgRole: strPtr("admin")}, ErrOrgUserOrgRoleInvalid},
		{"invalid username", OrgUserUpdateInput{Id: member.Id, Username: strPtr(" ")}, ErrOrgUserUsernameInvalid},
	}
	for _, tc := range invalidUpdates {
		t.Run("invalid update "+tc.name, func(t *testing.T) {
			if _, err := UpdateOrgUserAudited(env.db, globalAdmin.Id, authScope, tc.input); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}

	if _, err := UpdateOrgUserAudited(env.db, orgAdmin.Id, authScope, OrgUserUpdateInput{
		Id: orgAdmin.Id, OrgRole: strPtr(model.OrgRoleMember),
	}); !errors.Is(err, ErrOrgUserSelfRoleChange) {
		t.Fatalf("self role change error = %v", err)
	}
	if _, err := UpdateOrgUserStatusAudited(env.db, orgAdmin.Id, authScope, OrgUserStatusInput{
		Id: orgAdmin.Id, Status: model.COMMON_STATUS_DISABLED,
	}); !errors.Is(err, ErrOrgUserSelfStatusChange) {
		t.Fatalf("self disable error = %v", err)
	}
	if err := DeleteOrgUserAudited(env.db, orgAdmin.Id, authScope, OrgUserDeleteInput{Id: orgAdmin.Id}); !errors.Is(err, ErrOrgUserSelfDelete) {
		t.Fatalf("self delete error = %v", err)
	}
	if err := DeleteOrgUserAudited(env.db, orgAdmin.Id, authScope, OrgUserDeleteInput{Id: orgAdmin.Id, Permanent: true}); !errors.Is(err, ErrOrgUserSelfDelete) {
		t.Fatalf("self permanent delete error = %v", err)
	}

	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"demote", func() error {
			_, err := UpdateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserUpdateInput{
				Id: orgAdmin.Id, OrgRole: strPtr(model.OrgRoleMember),
			})
			return err
		}},
		{"disable", func() error {
			_, err := UpdateOrgUserStatusAudited(env.db, globalAdmin.Id, authScope, OrgUserStatusInput{
				Id: orgAdmin.Id, Status: model.COMMON_STATUS_DISABLED,
			})
			return err
		}},
		{"disable by delete", func() error {
			return DeleteOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserDeleteInput{Id: orgAdmin.Id})
		}},
		{"delete", func() error {
			return DeleteOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserDeleteInput{Id: orgAdmin.Id, Permanent: true})
		}},
	} {
		t.Run("last admin "+tc.name, func(t *testing.T) {
			if err := tc.run(); !errors.Is(err, ErrOrgUserLastAdmin) {
				t.Fatalf("error = %v, want ErrOrgUserLastAdmin", err)
			}
		})
	}
	// Disabled administrators never count as active last-admin protection.
	disabledAdmin := env.createUser("disabled-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_DISABLED)
	before := len(env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserUpdate))
	if _, err := UpdateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserUpdateInput{
		Id: disabledAdmin.Id, OrgRole: strPtr(model.OrgRoleMember),
	}); err != nil {
		t.Fatalf("demote disabled org admin: %v", err)
	}
	if got := len(env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserUpdate)); got != before+1 {
		t.Fatalf("disabled admin demote audit count = %d, want %d", got, before+1)
	}
	// Promoting another active administrator makes the original demotable.
	if err := env.db.Model(&model.Organization{}).Where("id = ?", orgA.Id).Update("seat_limit", 0).Error; err != nil {
		t.Fatal(err)
	}
	secondAdmin, err := CreateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserCreateInput{
		Username: "second-admin", OrgRole: strPtr(model.OrgRoleAdmin),
	})
	if err != nil {
		t.Fatalf("create second admin: %v", err)
	}
	if _, err := UpdateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserUpdateInput{
		Id: orgAdmin.Id, OrgRole: strPtr(model.OrgRoleMember), Email: strPtr("updated@example.com"),
	}); err != nil {
		t.Fatalf("demote original admin after promotion: %v", err)
	}
	var adminTokens int64
	if err := env.db.Model(&model.UserToken{}).Where("user_id = ?", orgAdmin.Id).Count(&adminTokens).Error; err != nil || adminTokens != 0 {
		t.Fatalf("demoted admin tokens = %d (%v), want 0", adminTokens, err)
	}
	updateAudits := env.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserUpdate)
	lastUpdate := updateAudits[len(updateAudits)-1]
	if !strings.Contains(lastUpdate.Context, "org_role=org_admin->org_member") ||
		!strings.Contains(lastUpdate.Context, "email_changed=1") ||
		!strings.Contains(lastUpdate.Context, "revoked_sessions=1") {
		t.Fatalf("update audit context = %q", lastUpdate.Context)
	}
	if secondAdmin.Id == 0 {
		t.Fatal("second admin was not created")
	}

	for _, target := range []uint{globalAdmin.Id, staffInOrg.Id, foreignAdmin.Id} {
		if _, err := UpdateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserUpdateInput{
			Id: target, Email: strPtr("nope@example.com"),
		}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign/global update target %d error = %v", target, err)
		}
		if _, err := UpdateOrgUserStatusAudited(env.db, globalAdmin.Id, authScope, OrgUserStatusInput{
			Id: target, Status: model.COMMON_STATUS_DISABLED,
		}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign/global status target %d error = %v", target, err)
		}
		if err := DeleteOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserDeleteInput{Id: target}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign/global delete target %d error = %v", target, err)
		}
		if _, err := ResetOrgUserPasswordAudited(env.db, globalAdmin.Id, authScope, OrgUserPasswordInput{
			Id: target, Password: "new-password",
		}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign/global password target %d error = %v", target, err)
		}
	}

	// Global users quota counts every account row, including disabled users
	// and global staff, even when the organization has no seat limit.
	if err := env.db.Model(&model.Organization{}).Where("id = ?", orgA.Id).Update("seat_limit", 0).Error; err != nil {
		t.Fatal(err)
	}
	allUsers := countAllOrgUsers(t, env.db)
	env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(allUsers)}
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	_, err = CreateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserCreateInput{Username: "quota-over"})
	if !errors.Is(err, ErrOrgUsersQuotaExceeded) {
		t.Fatalf("global users quota error = %v, want ErrOrgUsersQuotaExceeded", err)
	}
	if code := orgUserErrorCode(err); code != EntitlementCodeQuota {
		t.Fatalf("global quota entitlement code = %q, want %q", code, EntitlementCodeQuota)
	}
	if strings.Contains(err.Error(), "(") || strings.Contains(err.Error(), "/") {
		t.Fatalf("global quota message leaked usage: %q", err.Error())
	}
	if env.userCount("quota-over") != 0 {
		t.Fatal("over-quota create stored a user")
	}
	env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(allUsers + 1)}
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateOrgUserAudited(env.db, globalAdmin.Id, authScope, OrgUserCreateInput{Username: "quota-fits"}); err != nil {
		t.Fatalf("create within global quota: %v", err)
	}
}

func TestLockOrgUserTargetForeignPrecheck(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	orgA := env.createOrg("Lock Org A", 0)
	orgB := env.createOrg("Lock Org B", 0)
	foreign := env.createUser("lock-foreign-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	staff := env.createUser("lock-global-staff", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	var before model.User
	if err := env.db.First(&before, foreign.Id).Error; err != nil {
		t.Fatal(err)
	}
	var foreignErr, missingErr, staffErr error
	if err := env.db.Transaction(func(tx *gorm.DB) error {
		_, foreignErr = lockOrgUserTarget(tx, orgA.Id, foreign.Id)
		_, missingErr = lockOrgUserTarget(tx, orgA.Id, 999999)
		_, staffErr = lockOrgUserTarget(tx, orgA.Id, staff.Id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"foreign organization target": foreignErr,
		"missing target":              missingErr,
		"global staff target":         staffErr,
	} {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("%s error = %v, want ErrRecordNotFound", name, err)
		}
	}
	var after model.User
	if err := env.db.First(&after, foreign.Id).Error; err != nil {
		t.Fatal(err)
	}
	if after.Username != before.Username || after.Email != before.Email || after.Status != before.Status ||
		after.OrganizationId != before.OrganizationId || after.OrgRole != before.OrgRole ||
		after.Role != before.Role {
		t.Fatalf("foreign target changed: before=%+v after=%+v", before, after)
	}
}

type orgUserTargetQueryEvent struct {
	seq     int
	table   string
	locking bool
	inTx    bool
	sql     string
	vars    []any
}

func watchOrgUserTargetQueries(t *testing.T, db *gorm.DB) *[]orgUserTargetQueryEvent {
	var events []orgUserTargetQueryEvent
	round4QueryAfter(t, db, "test:org_user_target_precheck_queries", func(tx *gorm.DB) {
		table := lockTestTable(tx)
		if table != "organizations" && table != "users" {
			return
		}
		_, inTx := tx.Statement.ConnPool.(gorm.TxCommitter)
		events = append(events, orgUserTargetQueryEvent{seq: len(events) + 1, table: table, locking: lockTestLocksUpdate(tx), inTx: inTx, sql: normalizeTestSQL(tx.Statement.SQL.String()), vars: append([]any(nil), tx.Statement.Vars...)})
	})
	return &events
}

func classifyOrgUserTargetLockEvent(event orgUserTargetQueryEvent, orgID, actorID, targetID uint) string {
	switch {
	case event.table == "organizations" && len(event.vars) > 0 && fmt.Sprint(event.vars[0]) == fmt.Sprint(orgID):
		return "organization"
	case event.table == "users" && strings.Contains(event.sql, "where role = ?") && strings.Contains(event.sql, "order by id asc"):
		return "global_admins"
	case event.table == "users" && strings.Contains(event.sql, "where id = ?") && strings.Contains(event.sql, "organization_id") && strings.Contains(event.sql, "org_role"):
		return "target"
	case event.table == "users" && strings.Contains(event.sql, "organization_id") && strings.Contains(event.sql, "org_role"):
		return "admin_rows"
	case event.table == "users" && len(event.vars) > 0 && fmt.Sprint(event.vars[0]) == fmt.Sprint(targetID):
		return "target"
	case event.table == "users" && len(event.vars) > 0 && fmt.Sprint(event.vars[0]) == fmt.Sprint(actorID):
		return "actor"
	}
	return "unexpected " + event.table + ": " + event.sql
}

func TestOrgUserTargetPrecheckRunsBeforeMutationTransactionLocks(t *testing.T) {
	for _, tc := range []struct{ name, op string }{
		{"update org role", "role"}, {"status", "status"}, {"delete permanent", "delete"}, {"reset password", "password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newOrgUsersMemoryEnv(t)
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("Target Precheck "+tc.name, 0)
			env.createUser("target-precheck-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			actor := env.createUser("target-precheck-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
			target := env.createUser("target-precheck-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			events := watchOrgUserTargetQueries(t, env.db)
			var err error
			switch tc.op {
			case "role":
				_, err = UpdateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserUpdateInput{Id: target.Id, OrgRole: strPtr(model.OrgRoleAdmin)})
			case "status":
				_, err = UpdateOrgUserStatusAudited(env.db, actor.Id, env.scope(org.Id), OrgUserStatusInput{Id: target.Id, Status: model.COMMON_STATUS_DISABLED})
			case "delete":
				err = DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id, Permanent: true})
			case "password":
				_, err = ResetOrgUserPasswordAudited(env.db, actor.Id, env.scope(org.Id), OrgUserPasswordInput{Id: target.Id, Password: "new-password"})
			}
			testNoErr(t, err, tc.name+" mutation")
			var precheck, targetLock *orgUserTargetQueryEvent
			firstLock := 0
			var gotLocks []string
			for i := range *events {
				e := &(*events)[i]
				if e.locking {
					if firstLock == 0 {
						firstLock = e.seq
					}
					gotLocks = append(gotLocks, classifyOrgUserTargetLockEvent(*e, org.Id, actor.Id, target.Id))
				}
				if e.table == "users" && len(e.vars) > 0 && fmt.Sprint(e.vars[0]) == fmt.Sprint(target.Id) {
					if e.locking && targetLock == nil {
						targetLock = e
					}
					if !e.locking && precheck == nil {
						precheck = e
					}
				}
			}
			testRequire(t, precheck != nil && targetLock != nil, "precheck=%v target lock=%v, want both observed", precheck, targetLock)
			testRequire(t, strings.Contains(targetLock.sql, "organization_id") && strings.Contains(targetLock.sql, "role not in") && strings.Contains(targetLock.sql, "org_role in") && !strings.Contains(targetLock.sql, "skip locked"), "target lock SQL = %q, want eligibility-scoped filter without skip locked", targetLock.sql)
			testRequire(t, !precheck.inTx && firstLock != 0 && precheck.seq < firstLock, "target precheck inTx=%v seq=%d firstLock=%d, want non-transactional before locks", precheck.inTx, precheck.seq, firstLock)
			for _, e := range *events {
				testRequire(t, e.locking || e.table != "users" || !e.inTx || e.seq >= targetLock.seq, "non-locking users read inside transaction before target lock: seq=%d sql=%q", e.seq, e.sql)
			}
			wantLocks := map[bool][]string{true: {"organization", "global_admins", "actor", "admin_rows", "target"}, false: {"organization", "global_admins", "actor", "target"}}[tc.op != "password"]
			testRequire(t, strings.Join(gotLocks, ",") == strings.Join(wantLocks, ","), "locking order = %v, want %v", gotLocks, wantLocks)
		})
	}
}

func countAllOrgUsers(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.User{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func (e *orgUsersServiceEnv) addOrgGroup(orgID uint, name string) *model.Group {
	e.t.Helper()
	group := &model.Group{Name: name, OrganizationId: orgID, Type: model.GroupTypeShare}
	if err := e.db.Create(group).Error; err != nil {
		e.t.Fatal(err)
	}
	return group
}

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }
func uintPtr(v uint) *uint    { return &v }

func orgUsersCrossEngines() []struct {
	name string
	env  string
	open func(*testing.T, string) gorm.Dialector
} {
	return []struct {
		name string
		env  string
		open func(*testing.T, string) gorm.Dialector
	}{
		{"sqlite", "", func(t *testing.T, _ string) gorm.Dialector {
			return sqlite.Open(filepath.Join(t.TempDir(), "org-users.db") + "?_txlock=immediate&_busy_timeout=5000")
		}},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(_ *testing.T, dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", func(_ *testing.T, dsn string) gorm.Dialector {
			return postgres.Open(dsn)
		}},
	}
}

func openOrgUsersEngine(t *testing.T, spec struct {
	name string
	env  string
	open func(*testing.T, string) gorm.Dialector
}) (*gorm.DB, bool) {
	t.Helper()
	dsn := ""
	if spec.env != "" {
		dsn = os.Getenv(spec.env)
		if dsn == "" {
			return nil, false
		}
	}
	db, err := gorm.Open(spec.open(t, dsn), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open %s: %v", spec.name, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("%s handle: %v", spec.name, err)
	}
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = sqlDB.Close() })
	dropOrgUsersTestTables(t, db)
	if err := db.AutoMigrate(orgUsersTestModels()...); err != nil {
		t.Fatalf("migrate %s: %v", spec.name, err)
	}
	return db, true
}

func forEachOrgUsersEngine(t *testing.T, fn func(t *testing.T, name string, db *gorm.DB)) {
	for _, spec := range orgUsersCrossEngines() {
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skipf("%s not configured", spec.env)
			}
			fn(t, spec.name, db)
		})
	}
}

func forEachExternalOrgUsersEngine(t *testing.T, reason string, fn func(t *testing.T, name string, db *gorm.DB)) {
	for _, spec := range orgUsersCrossEngines() {
		t.Run(spec.name, func(t *testing.T) {
			if spec.name == "sqlite" {
				t.Skip(reason)
			}
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			fn(t, spec.name, db)
		})
	}
}

func testRequire(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatal(fmt.Sprintf(format, args...))
	}
}

func testNoErr(t *testing.T, err error, l string) { testRequire(t, err == nil, "%s: %v", l, err) }

var testBindVarPattern = regexp.MustCompile(`\$[0-9]+`)

func normalizeTestSQL(sql string) string {
	return testBindVarPattern.ReplaceAllString(strings.NewReplacer("`", "", `"`, "", "\n", " ", "\t", " ").Replace(strings.ToLower(sql)), "?")
}
