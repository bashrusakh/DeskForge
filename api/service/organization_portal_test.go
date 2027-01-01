package service

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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

func openOrgPortalDirectoryTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Organization{}, &model.Group{}, &model.User{}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestOrgUserByIdInScope(t *testing.T) {
	db := openOrgPortalDirectoryTestDB(t)
	orgA, err := CreateOrganization(db, &model.Organization{Name: "Alpha"})
	if err != nil {
		t.Fatal(err)
	}
	orgB, err := CreateOrganization(db, &model.Organization{Name: "Beta"})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := CreateOrganization(db, &model.Organization{Name: "Gamma"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Organization{}).Where("id = ?", disabled.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	ownAdmin := &model.User{Username: "a-admin", Role: model.RoleSelfService, OrganizationId: orgA.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	ownDisabled := &model.User{Username: "a-disabled", Role: model.RoleSelfService, OrganizationId: orgA.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_DISABLED}
	foreign := &model.User{Username: "b-member", Role: model.RoleSelfService, OrganizationId: orgB.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	staffInOrg := &model.User{Username: "staff-in-a", Role: model.RoleAdmin, OrganizationId: orgA.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	globalStaff := &model.User{Username: "global-staff", Role: model.RoleAuditor, Status: model.COMMON_STATUS_ENABLE}
	orgZero := &model.User{Username: "org-zero", Role: model.RoleSelfService, OrganizationId: 0, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE}
	disabledAdmin := &model.User{Username: "disabled-admin", Role: model.RoleSelfService, OrganizationId: disabled.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	for _, u := range []*model.User{ownAdmin, ownDisabled, foreign, staffInOrg, globalStaff, orgZero, disabledAdmin} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	scopeA, err := OrgScope(orgA.Id)
	if err != nil {
		t.Fatal(err)
	}

	for _, own := range []*model.User{ownAdmin, ownDisabled} {
		got, err := OrgUserByIdInScope(db, scopeA, own.Id)
		if err != nil || got == nil || got.Id != own.Id || got.Username != own.Username {
			t.Fatalf("own member %d = %+v, %v", own.Id, got, err)
		}
	}
	for _, tc := range []struct {
		name string
		id   uint
	}{
		{"foreign", foreign.Id},
		{"global staff in organization", staffInOrg.Id},
		{"global staff org 0", globalStaff.Id},
		{"organization 0", orgZero.Id},
		{"missing", 999999},
		{"zero id", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := OrgUserByIdInScope(db, scopeA, tc.id)
			if !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
				t.Fatalf("OrgUserByIdInScope(%d) = %+v, %v; want nil, record not found", tc.id, got, err)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		scope Scope
		id    uint
		want  error
	}{
		{"global scope", GlobalScope(), ownAdmin.Id, ErrOrgScopeRequired},
		{"zero scope", Scope{}, ownAdmin.Id, ErrOrgScopeRequired},
		{"mixed scope", Scope{Global: true, OrgId: orgA.Id}, ownAdmin.Id, ErrScopeInvalid},
		{"disabled organization", Scope{OrgId: disabled.Id}, disabledAdmin.Id, ErrOrgContextDenied},
		{"unknown organization", Scope{OrgId: 999999}, ownAdmin.Id, ErrOrgContextDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := OrgUserByIdInScope(db, tc.scope, tc.id)
			if !errors.Is(err, tc.want) || got != nil {
				t.Fatalf("OrgUserByIdInScope(%+v, %d) = %+v, %v; want nil, %v", tc.scope, tc.id, got, err, tc.want)
			}
		})
	}
}

func TestGroupServiceListInScope(t *testing.T) {
	db := openOrgPortalDirectoryTestDB(t)
	orgA := &model.Organization{Name: "Alpha"}
	orgB := &model.Organization{Name: "Beta"}
	disabled := &model.Organization{Name: "Gamma"}
	for _, org := range []*model.Organization{orgA, orgB, disabled} {
		if err := db.Create(org).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.Organization{}).Where("id = ?", disabled.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	groups := []*model.Group{
		{Name: "Charlie", OrganizationId: orgA.Id},
		{Name: "Alpha", OrganizationId: orgA.Id},
		{Name: "Bravo", OrganizationId: orgA.Id},
		{Name: "Alpine", OrganizationId: orgA.Id},
		{Name: "Foreign Alpha", OrganizationId: orgB.Id},
		{Name: "Foreign Bravo", OrganizationId: orgB.Id},
		{Name: "Global Alpha", OrganizationId: 0},
		{Name: "Global Bravo", OrganizationId: 0},
	}
	for _, group := range groups {
		if err := db.Create(group).Error; err != nil {
			t.Fatal(err)
		}
	}
	previousDB := DB
	DB = db
	t.Cleanup(func() { DB = previousDB })
	scopeA, err := OrgScope(orgA.Id)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		scope Scope
		want  error
	}{
		{"global scope", GlobalScope(), ErrOrgScopeRequired},
		{"zero scope", Scope{}, ErrOrgScopeRequired},
		{"mixed scope", Scope{Global: true, OrgId: orgA.Id}, ErrScopeInvalid},
		{"disabled organization", Scope{OrgId: disabled.Id}, ErrOrgContextDenied},
		{"unknown organization", Scope{OrgId: 999999}, ErrOrgContextDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := (&GroupService{}).ListInScope(tc.scope, 1, 10, nil)
			if !errors.Is(err, tc.want) || res != nil {
				t.Fatalf("ListInScope(%+v) = %+v, %v; want nil, %v", tc.scope, res, err, tc.want)
			}
		})
	}

	unfiltered, err := (&GroupService{}).ListInScope(scopeA, 1, 10, nil)
	if err != nil || unfiltered == nil || unfiltered.Total != 4 || len(unfiltered.Groups) != 4 {
		t.Fatalf("unfiltered own-org list = %+v, %v", unfiltered, err)
	}
	for _, group := range unfiltered.Groups {
		if group.OrganizationId != orgA.Id {
			t.Fatalf("ListInScope leaked group %+v", group)
		}
	}

	ordered := func(tx *gorm.DB) {
		tx.Where("name like ?", "%Al%")
		tx.Order("name asc")
	}
	filtered, err := (&GroupService{}).ListInScope(scopeA, 1, 10, ordered)
	if err != nil || filtered == nil || filtered.Total != 2 || len(filtered.Groups) != 2 {
		t.Fatalf("filtered own-org list = %+v, %v", filtered, err)
	}
	if filtered.Groups[0].Name != "Alpha" || filtered.Groups[1].Name != "Alpine" {
		t.Fatalf("filtered names = %q, %q; want Alpha, Alpine", filtered.Groups[0].Name, filtered.Groups[1].Name)
	}
	for _, group := range filtered.Groups {
		if group.OrganizationId != orgA.Id {
			t.Fatalf("filtered list leaked group %+v", group)
		}
	}

	page1, err := (&GroupService{}).ListInScope(scopeA, 1, 2, func(tx *gorm.DB) { tx.Order("name asc") })
	if err != nil || page1 == nil || page1.Total != 4 || page1.Page != 1 || page1.PageSize != 2 || len(page1.Groups) != 2 {
		t.Fatalf("page 1 = %+v, %v", page1, err)
	}
	if page1.Groups[0].Name != "Alpha" || page1.Groups[1].Name != "Alpine" {
		t.Fatalf("page 1 names = %q, %q; want Alpha, Alpine", page1.Groups[0].Name, page1.Groups[1].Name)
	}
	page2, err := (&GroupService{}).ListInScope(scopeA, 2, 2, func(tx *gorm.DB) { tx.Order("name asc") })
	if err != nil || page2 == nil || page2.Total != 4 || page2.Page != 2 || len(page2.Groups) != 2 {
		t.Fatalf("page 2 = %+v, %v", page2, err)
	}
	if page2.Groups[0].Name != "Bravo" || page2.Groups[1].Name != "Charlie" {
		t.Fatalf("page 2 names = %q, %q; want Bravo, Charlie", page2.Groups[0].Name, page2.Groups[1].Name)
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

func assertNoOrgLicenseForbiddenFields(t *testing.T, status *OrgLicenseStatus) {
	t.Helper()
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("marshal org license: %v", err)
	}
	for _, key := range []string{
		`"artifact_hash"`, `"license_id"`, `"scope_type"`, `"scope_identifier"`,
		`"public_keys_configured"`, `"source"`, `"policy_version"`, `"revoked_at"`,
		`"imported_at"`, `"last_seen_at"`, `"relay_caps"`,
	} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("org license leaked forbidden field %s: %s", key, raw)
		}
	}
}

func TestOrgLicenseStatusFeatureMatrixStatesAndUsageIsolation(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	env.now = base
	orgA := env.createOrg("Alpha", 5)
	orgB := env.createOrg("Beta", 2)
	env.createUser("a-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	aMember := env.createUser("a-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	aDisabled := env.createUser("a-disabled", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	env.createUser("staff-in-a", model.RoleAdmin, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	env.createUser("b-admin", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	bMember := env.createUser("b-member", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	globalAdmin := env.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	env.createUser("zero-member", model.RoleSelfService, 0, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	env.addOrgGroup(orgA.Id, "A Extra")
	if err := env.db.Create(&model.Group{Name: "Zero", OrganizationId: 0}).Error; err != nil {
		t.Fatal(err)
	}
	dgA := &model.DeviceGroup{Name: "A Devices", OrganizationId: orgA.Id}
	dgB := &model.DeviceGroup{Name: "B Devices", OrganizationId: orgB.Id}
	dgZero := &model.DeviceGroup{Name: "Zero Devices", OrganizationId: 0}
	for _, dg := range []*model.DeviceGroup{dgA, dgB, dgZero} {
		if err := env.db.Create(dg).Error; err != nil {
			t.Fatal(err)
		}
	}
	peers := []*model.Peer{
		{Id: "a-owned", Uuid: "a-owned", OrganizationId: orgA.Id, UserId: aMember.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "a-group", Uuid: "a-group", OrganizationId: orgA.Id, GroupId: dgA.Id, MatchState: model.PeerMatchStateMatched},
		{Id: "a-gone", Uuid: "a-gone", OrganizationId: orgA.Id, UserId: aMember.Id, MatchState: model.PeerMatchStateRegistrationGone, AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "a-quarantine", Uuid: "a-quarantine", OrganizationId: orgA.Id, GroupId: dgA.Id, MatchState: model.PeerMatchStateQuarantined},
		{Id: "b-owned", Uuid: "b-owned", OrganizationId: orgB.Id, UserId: bMember.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "zero-peer", Uuid: "zero-peer", UserId: globalAdmin.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
	}
	for _, peer := range peers {
		if err := env.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, book := range []struct {
		id, password, hash string
		userID             uint
	}{
		{"ab-a1", "x", "y", aMember.Id},
		{"ab-a2", "x", "y", aMember.Id},
		{"ab-a3", "x", "y", aDisabled.Id},
		{"ab-b1", "x", "y", bMember.Id},
	} {
		if err := env.db.Create(&model.AddressBook{
			Id: book.id, UserId: book.userID, Password: book.password, Hash: book.hash,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	scopeA := env.scope(orgA.Id)
	scopeB := env.scope(orgB.Id)
	allFeatures := model.LicenseFeatureIDs()
	noLicense, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil {
		t.Fatalf("no-license status: %v", err)
	}
	assertNoOrgLicenseForbiddenFields(t, noLicense)
	if noLicense.Profile != model.LicenseProfileOff || noLicense.Enforced {
		t.Fatalf("default profile status = %+v, want unenforced off", noLicense)
	}

	expires := base.Add(24 * time.Hour)
	for _, feature := range allFeatures {
		env.configureLicense([]string{feature}, nil, base.Add(-time.Hour), expires)
		status, err := OrgLicenseStatusForScope(env.db, scopeA)
		if err != nil {
			t.Fatalf("feature %s status: %v", feature, err)
		}
		wantDenied := make([]string, 0, len(allFeatures)-1)
		for _, other := range allFeatures {
			if other != feature {
				wantDenied = append(wantDenied, other)
			}
		}
		if !slices.Equal(status.Features, []string{feature}) || !slices.Equal(status.DeniedFeatures, wantDenied) {
			t.Fatalf("feature %s projection features=%v denied=%v, want [%s]/%v",
				feature, status.Features, status.DeniedFeatures, feature, wantDenied)
		}
		if !status.Enforced || !status.Pro || status.Profile != model.LicenseProfileSelfHosted ||
			status.State != model.LicenseStateValid {
			t.Fatalf("feature %s license state = %+v", feature, status)
		}
		assertNoOrgLicenseForbiddenFields(t, status)
	}

	env.configureLicense(allFeatures, nil, base.Add(-time.Hour), expires)
	allGranted, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil || !slices.Equal(allGranted.Features, allFeatures) || len(allGranted.DeniedFeatures) != 0 {
		t.Fatalf("all-granted projection = %+v err=%v", allGranted, err)
	}
	omitted := allFeatures[0]
	grantedWithout := append([]string{}, allFeatures[1:]...)
	env.configureLicense(grantedWithout, nil, base.Add(-time.Hour), expires)
	allButOne, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil || !slices.Equal(allButOne.Features, grantedWithout) || !slices.Equal(allButOne.DeniedFeatures, []string{omitted}) {
		t.Fatalf("all-but-one projection = %+v err=%v, want denied [%s]", allButOne, err, omitted)
	}

	quotas := map[string]uint64{
		model.LicenseQuotaUsers:              10,
		model.LicenseQuotaManagedDevices:     2,
		model.LicenseQuotaAssignments:        5,
		model.LicenseQuotaAddressBookEntries: 2,
		model.LicenseQuotaRelayChannels:      2,
	}
	env.configureLicense(allFeatures, quotas, base.Add(-48*time.Hour), expires)
	env.now = expires.Add(LicenseGracePeriod + time.Hour)
	expired, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil {
		t.Fatalf("expired status: %v", err)
	}
	if !expired.Enforced || expired.Profile != model.LicenseProfileSelfHosted ||
		expired.State != model.LicenseStateExpired || expired.StateReason != "license_expired" ||
		expired.Pro || expired.Features == nil || len(expired.Features) != 0 ||
		!slices.Equal(expired.DeniedFeatures, allFeatures) ||
		expired.ExpiresAt != expires.Unix() || expired.Now != env.now.Unix() ||
		expired.GraceUntil != expires.Add(LicenseGracePeriod).Unix() {
		t.Fatalf("expired projection = %+v", expired)
	}
	if expired.SeatLimit != 5 || expired.SeatsUsed != 2 ||
		expired.Usage[model.LicenseQuotaUsers] != 3 ||
		expired.Usage[model.LicenseQuotaManagedDevices] != 3 ||
		expired.Usage[model.LicenseQuotaAssignments] != 1 ||
		expired.Usage[model.LicenseQuotaAddressBookEntries] != 3 {
		t.Fatalf("expired org A seats/usage = seat %d/%d usage %v", expired.SeatsUsed, expired.SeatLimit, expired.Usage)
	}
	if _, ok := expired.Usage[model.LicenseQuotaRelayChannels]; ok {
		t.Fatalf("relay_channels must not report row usage: %v", expired.Usage)
	}
	assertNoOrgLicenseForbiddenFields(t, expired)

	env.now = expires.Add(time.Hour)
	grace, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil {
		t.Fatalf("grace status: %v", err)
	}
	if !grace.Enforced || grace.State != model.LicenseStateGrace || grace.StateReason != "grace_period" ||
		!grace.Pro || !slices.Equal(grace.Features, allFeatures) || len(grace.DeniedFeatures) != 0 {
		t.Fatalf("grace projection = %+v", grace)
	}

	env.now = expires.Add(LicenseGracePeriod + time.Hour)
	if err := env.svc.SetProfile(model.LicenseProfileOff, true); err != nil {
		t.Fatal(err)
	}
	profileOff, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil {
		t.Fatalf("profile off status: %v", err)
	}
	if profileOff.Enforced || profileOff.Profile != model.LicenseProfileOff ||
		profileOff.State != model.LicenseStateExpired || profileOff.Pro ||
		!slices.Equal(profileOff.Features, allFeatures) || len(profileOff.DeniedFeatures) != 0 {
		t.Fatalf("profile off projection = %+v", profileOff)
	}
	assertNoOrgLicenseForbiddenFields(t, profileOff)

	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	validNow := env.now.Add(2 * time.Hour)
	env.now = validNow
	env.configureLicense(allFeatures, quotas, validNow.Add(-time.Hour), validNow.Add(24*time.Hour))
	statusA, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil {
		t.Fatal(err)
	}
	statusB, err := OrgLicenseStatusForScope(env.db, scopeB)
	if err != nil {
		t.Fatal(err)
	}
	if statusA.State != model.LicenseStateValid || statusB.State != model.LicenseStateValid {
		t.Fatalf("valid license states = A=%s B=%s", statusA.State, statusB.State)
	}
	if statusA.SeatLimit != 5 || statusA.SeatsUsed != 2 || statusB.SeatLimit != 2 || statusB.SeatsUsed != 2 {
		t.Fatalf("seats A=%d/%d B=%d/%d", statusA.SeatsUsed, statusA.SeatLimit, statusB.SeatsUsed, statusB.SeatLimit)
	}
	if statusA.Usage[model.LicenseQuotaUsers] != 3 || statusA.Usage[model.LicenseQuotaManagedDevices] != 3 ||
		statusA.Usage[model.LicenseQuotaAssignments] != 1 || statusA.Usage[model.LicenseQuotaAddressBookEntries] != 3 {
		t.Fatalf("org A usage = %v", statusA.Usage)
	}
	if statusA.Quotas[model.LicenseQuotaUsers] != 10 || statusA.Quotas[model.LicenseQuotaRelayChannels] != 2 {
		t.Fatalf("org A quotas = %v", statusA.Quotas)
	}
	if !slices.Equal(statusA.OverQuota, []string{model.LicenseQuotaAddressBookEntries, model.LicenseQuotaManagedDevices}) {
		t.Fatalf("org A over_quota = %v, want address_book_entries+managed_devices", statusA.OverQuota)
	}
	if statusB.Usage[model.LicenseQuotaUsers] != 2 || statusB.Usage[model.LicenseQuotaManagedDevices] != 1 ||
		statusB.Usage[model.LicenseQuotaAssignments] != 1 || statusB.Usage[model.LicenseQuotaAddressBookEntries] != 1 {
		t.Fatalf("org B usage = %v", statusB.Usage)
	}
	if _, ok := statusB.Usage[model.LicenseQuotaRelayChannels]; ok {
		t.Fatalf("org B relay_channels usage = %v", statusB.Usage)
	}

	dashboardA, err := OrgDashboardForScope(env.db, scopeA)
	if err != nil {
		t.Fatalf("dashboard A: %v", err)
	}
	if *dashboardA != (OrgDashboardStats{
		OrganizationId: orgA.Id, TotalUsers: 3, EnabledUsers: 2, DisabledUsers: 1,
		TotalGroups: 3, TotalDeviceGroups: 1, TotalDevices: 2,
	}) {
		t.Fatalf("dashboard A = %+v", dashboardA)
	}
	dashboardB, err := OrgDashboardForScope(env.db, scopeB)
	if err != nil {
		t.Fatalf("dashboard B: %v", err)
	}
	if *dashboardB != (OrgDashboardStats{
		OrganizationId: orgB.Id, TotalUsers: 2, EnabledUsers: 2, DisabledUsers: 0,
		TotalGroups: 2, TotalDeviceGroups: 1, TotalDevices: 1,
	}) {
		t.Fatalf("dashboard B = %+v", dashboardB)
	}
	if _, err := OrgDashboardForScope(env.db, GlobalScope()); !errors.Is(err, ErrOrgScopeRequired) {
		t.Fatalf("dashboard global scope error = %v, want ErrOrgScopeRequired", err)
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
