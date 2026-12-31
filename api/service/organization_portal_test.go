package service

import (
	"errors"
	"slices"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

func openOrgContextTestDB(t *testing.T) (*gorm.DB, *model.Organization, *model.Organization) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Organization{}, &model.Group{}, &model.User{}, &model.UserToken{}); err != nil {
		t.Fatal(err)
	}
	enabled, err := CreateOrganization(db, &model.Organization{Name: "Enabled"})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := CreateOrganization(db, &model.Organization{Name: "Disabled"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Organization{}).Where("id = ?", disabled.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	return db, enabled, disabled
}

func TestOrganizationContextResolutionFailsClosed(t *testing.T) {
	db, enabled, disabled := openOrgContextTestDB(t)
	orgAdmin := &model.User{Username: "org-admin", Role: model.RoleSelfService, OrganizationId: enabled.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	orgMember := &model.User{Username: "org-member", Role: model.RoleSelfService, OrganizationId: enabled.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	invalidRole := &model.User{Username: "invalid-role", Role: model.RoleSelfService, OrganizationId: enabled.Id, OrgRole: "owner", Status: model.COMMON_STATUS_ENABLE}
	unscoped := &model.User{Username: "unscoped", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE}
	disabledAdmin := &model.User{Username: "disabled-org-admin", Role: model.RoleSelfService, OrganizationId: disabled.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	admin := &model.User{Username: "admin", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	operator := &model.User{Username: "operator", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE}
	auditor := &model.User{Username: "auditor", Role: model.RoleAuditor, OrganizationId: enabled.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	for _, u := range []*model.User{orgAdmin, orgMember, invalidRole, unscoped, disabledAdmin, admin, operator, auditor} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}

	ctx, err := ResolveOrgContext(db, orgAdmin.Id, "999999", true)
	if err != nil || ctx.Organization.Id != enabled.Id || ctx.Scope.OrgId != enabled.Id || ctx.OrgRole != model.OrgRoleAdmin || ctx.GlobalAdmin {
		t.Fatalf("org admin context = %+v err=%v", ctx, err)
	}
	ctx, err = ResolveOrgContext(db, orgMember.Id, "", false)
	if err != nil || ctx.OrgRole != model.OrgRoleMember || ctx.Organization.Id != enabled.Id {
		t.Fatalf("org member context = %+v err=%v", ctx, err)
	}
	for _, actor := range []uint{invalidRole.Id, unscoped.Id, disabledAdmin.Id, operator.Id, auditor.Id} {
		if ctx, err := ResolveOrgContext(db, actor, "", false); err == nil || ctx != nil {
			t.Fatalf("actor %d context = %+v err=%v, want denial", actor, ctx, err)
		}
	}
	ctx, err = ResolveOrgContext(db, admin.Id, "1", true)
	if err != nil || ctx.Organization.Id != enabled.Id || !ctx.GlobalAdmin || !ctx.SelectedByAdmin || ctx.Scope.OrgId != enabled.Id {
		t.Fatalf("global admin selected enabled org = %+v err=%v", ctx, err)
	}
	if ctx, err := ResolveOrgContext(db, admin.Id, "2", true); !errors.Is(err, ErrOrgSelectionInvalid) || ctx != nil {
		t.Fatalf("global admin selected disabled org = %+v err=%v, want ErrOrgSelectionInvalid", ctx, err)
	}
	for _, tc := range []struct {
		raw      string
		provided bool
		want     error
	}{
		{"", false, ErrOrgSelectionRequired},
		{"", true, ErrOrgSelectionRequired},
		{"abc", true, ErrOrgSelectionInvalid},
		{"0", true, ErrOrgSelectionInvalid},
		{"-1", true, ErrOrgSelectionInvalid},
		{"9999", true, ErrOrgSelectionInvalid},
	} {
		if ctx, err := ResolveOrgContext(db, admin.Id, tc.raw, tc.provided); !errors.Is(err, tc.want) || ctx != nil {
			t.Fatalf("global admin selection %q provided=%v = %+v err=%v, want %v", tc.raw, tc.provided, ctx, err, tc.want)
		}
	}

	for _, tc := range []struct {
		actor uint
		want  string
	}{
		{admin.Id, ScopeKindGlobal}, {operator.Id, ScopeKindGlobal}, {auditor.Id, ScopeKindGlobal},
		{orgAdmin.Id, ScopeKindOrg}, {orgMember.Id, ScopeKindOrg},
	} {
		scope, err := ResolvePrincipalScope(db, tc.actor)
		if err != nil || scope.Kind() != tc.want {
			t.Fatalf("principal scope %d = %+v %v, want %s", tc.actor, scope, err, tc.want)
		}
	}
	for _, actor := range []uint{invalidRole.Id, unscoped.Id, disabledAdmin.Id} {
		if scope, err := ResolvePrincipalScope(db, actor); err == nil || scope.Valid() {
			t.Fatalf("principal scope %d = %+v %v, want fail-closed error", actor, scope, err)
		}
	}
}

func TestOrganizationDisabledCheckIsFlagGated(t *testing.T) {
	db, enabled, disabled := openOrgContextTestDB(t)
	member := &model.User{Username: "member", Role: model.RoleSelfService, OrganizationId: disabled.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	staff := &model.User{Username: "staff", Role: model.RoleAdmin, OrganizationId: disabled.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	enabledMember := &model.User{Username: "enabled-member", Role: model.RoleSelfService, OrganizationId: enabled.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	for _, u := range []*model.User{member, staff, enabledMember} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	previous := Config
	t.Cleanup(func() { Config = previous })
	Config = &config.Config{App: config.App{OrganizationsEnabled: false}}
	if denied, err := organizationDisabledForUser(db, member); err != nil || denied {
		t.Fatalf("flag off denied=%v err=%v, want false", denied, err)
	}
	Config = &config.Config{App: config.App{OrganizationsEnabled: true}}
	if denied, err := organizationDisabledForUser(db, member); err != nil || !denied {
		t.Fatalf("flag on disabled member denied=%v err=%v, want true", denied, err)
	}
	if denied, err := organizationDisabledForUser(db, staff); err != nil || denied {
		t.Fatalf("global staff denied=%v err=%v, want false", denied, err)
	}
	if denied, err := organizationDisabledForUser(db, enabledMember); err != nil || denied {
		t.Fatalf("enabled org member denied=%v err=%v, want false", denied, err)
	}
}

func TestOrgLicenseStatusProjectsGrantedAndDeniedFeatures(t *testing.T) {
	env := newLicenseTestEnv(t)
	if err := env.db.AutoMigrate(
		&model.Organization{}, &model.Group{}, &model.User{}, &model.DeviceGroup{},
		&model.Peer{}, &model.AddressBook{},
	); err != nil {
		t.Fatalf("migrate organization tables: %v", err)
	}
	org, err := CreateOrganization(env.db, &model.Organization{Name: "Feature Projection", SeatLimit: 5})
	if err != nil {
		t.Fatalf("create organization: %v", err)
	}
	previousAll := AllService
	AllService = &Service{LicenseService: env.svc}
	t.Cleanup(func() { AllService = previousAll })
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	scope, err := OrgScope(org.Id)
	if err != nil {
		t.Fatalf("org scope: %v", err)
	}

	status, err := OrgLicenseStatusForScope(env.db, scope)
	if err != nil {
		t.Fatalf("no-license projection: %v", err)
	}
	if status.Features == nil || len(status.Features) != 0 {
		t.Fatalf("no-license features = %v, want empty array", status.Features)
	}
	if status.DeniedFeatures == nil || !slices.Equal(status.DeniedFeatures, model.LicenseFeatureIDs()) {
		t.Fatalf("no-license denied features = %v, want all known %v", status.DeniedFeatures, model.LicenseFeatureIDs())
	}

	payload := env.validPayload()
	payload.Features = []string{
		model.LicenseFeatureAPITokens,
		model.LicenseFeatureMultiUser,
		model.LicenseFeatureSSO,
	}
	env.importValid(t, payload)
	status, err = OrgLicenseStatusForScope(env.db, scope)
	if err != nil {
		t.Fatalf("licensed projection: %v", err)
	}
	wantGranted := []string{model.LicenseFeatureAPITokens, model.LicenseFeatureMultiUser, model.LicenseFeatureSSO}
	wantDenied := []string{
		model.LicenseFeatureAddressBook,
		model.LicenseFeatureAudit,
		model.LicenseFeatureConcurrentRelayLimit,
		model.LicenseFeatureCustomClientBuilder,
		model.LicenseFeatureDeviceGroups,
		model.LicenseFeatureLDAP,
		model.LicenseFeatureRelayBandwidthLimit,
		model.LicenseFeatureWebClient,
	}
	if !slices.Equal(status.Features, wantGranted) {
		t.Fatalf("granted features = %v, want %v", status.Features, wantGranted)
	}
	if !slices.Equal(status.DeniedFeatures, wantDenied) {
		t.Fatalf("denied features = %v, want %v", status.DeniedFeatures, wantDenied)
	}
}

func TestDisableOrganizationRollsBackOnAuditFailure(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Organization{}, &model.Group{}, &model.User{}, &model.UserToken{}, &model.ServerAudit{}, &model.MFAChallenge{}, &model.DeviceApiToken{}, &model.DeviceDeployment{}); err != nil {
		t.Fatal(err)
	}
	org, err := CreateOrganization(db, &model.Organization{Name: "Atomic"})
	if err != nil {
		t.Fatal(err)
	}
	member := &model.User{Username: "member", Role: model.RoleSelfService, OrganizationId: org.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(member).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserToken{UserId: member.Id, Token: "member-token", ExpiredAt: 4102444800}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.ServerAudit{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DisableOrganizationAudited(db, nil, org.Id); err == nil {
		t.Fatal("disable with failed audit write succeeded")
	}
	var stored model.Organization
	if err := db.First(&stored, org.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != model.OrganizationStatusEnabled {
		t.Fatalf("organization status = %d after failed disable, want enabled", stored.Status)
	}
	var tokens int64
	if err := db.Model(&model.UserToken{}).Where("token = ?", "member-token").Count(&tokens).Error; err != nil {
		t.Fatal(err)
	}
	if tokens != 1 {
		t.Fatalf("member tokens = %d after failed disable, want 1", tokens)
	}
}
