package service

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

func TestOrganizationRoleValidationAndSeatPolicy(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	org := env.createOrg("Role Policy", 0)
	actor := env.createUser("role-actor", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)

	for _, role := range model.OrgRoles() {
		if got, err := validateOrgRole(role); err != nil || got != role {
			t.Fatalf("validateOrgRole(%q) = %q, %v", role, got, err)
		}
		if !model.OrgRoleOccupiesSeat(role) || !orgUserOccupiesSeat(model.RoleSelfService, role, model.COMMON_STATUS_ENABLE) {
			t.Fatalf("valid role %q does not occupy a seat", role)
		}
		if orgUserOccupiesSeat(model.RoleSelfService, role, model.COMMON_STATUS_DISABLED) ||
			orgUserOccupiesSeat(model.RoleAdmin, role, model.COMMON_STATUS_ENABLE) {
			t.Fatalf("disabled or global role %q occupied a seat", role)
		}
	}
	if !slices.Equal(model.OrgSeatRoles(), model.OrgRoles()) {
		t.Fatalf("OrgSeatRoles() = %v, want %v", model.OrgSeatRoles(), model.OrgRoles())
	}
	for _, invalid := range []string{"", "owner", "owner-leak", "admin", "self-service"} {
		if _, err := validateOrgRole(invalid); !errors.Is(err, ErrOrgUserOrgRoleInvalid) {
			t.Fatalf("validateOrgRole(%q) error = %v, want ErrOrgUserOrgRoleInvalid", invalid, err)
		} else if err.Error() != "org_role is not valid" || (invalid != "" && strings.Contains(err.Error(), invalid)) {
			t.Fatalf("invalid role message = %q", err.Error())
		}
	}

	for _, role := range []string{model.OrgRoleOperator, model.OrgRoleAuditor, model.OrgRoleAdmin, model.OrgRoleMember} {
		created, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{
			Username: "role-" + strings.TrimPrefix(role, "org_"),
			OrgRole:  strPtr(role),
		})
		if err != nil || created.OrgRole != role {
			t.Fatalf("create with role %q = %+v, %v", role, created, err)
		}
	}
	defaultCreated, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{Username: "role-default"})
	if err != nil || defaultCreated.OrgRole != model.OrgRoleMember {
		t.Fatalf("default create = %+v, %v", defaultCreated, err)
	}
	if _, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserCreateInput{
		Username: "role-invalid-create", OrgRole: strPtr("owner-leak"),
	}); !errors.Is(err, ErrOrgUserOrgRoleInvalid) || strings.Contains(err.Error(), "owner-leak") {
		t.Fatalf("invalid create role error = %v", err)
	}
	seats, err := countOrgSeats(env.db, org.Id)
	if err != nil || seats != 6 {
		t.Fatalf("seat count = %d, %v, want 6 (six enabled valid roles)", seats, err)
	}
	status, err := OrgLicenseStatusForScope(env.db, env.scope(org.Id))
	if err != nil || status.SeatsUsed != 6 || status.Usage[model.LicenseQuotaUsers] != 6 {
		t.Fatalf("license seats/usage = %+v err=%v", status, err)
	}

	seatOrg := env.createOrg("Seat Bound", 1)
	globalAdmin := env.createUser("role-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	seatOp, err := CreateOrgUserAudited(env.db, globalAdmin.Id, env.scope(seatOrg.Id), OrgUserCreateInput{
		Username: "seat-operator", OrgRole: strPtr(model.OrgRoleOperator),
	})
	if err != nil {
		t.Fatalf("create operator at seat limit: %v", err)
	}
	if _, err := CreateOrgUserAudited(env.db, globalAdmin.Id, env.scope(seatOrg.Id), OrgUserCreateInput{
		Username: "seat-auditor", OrgRole: strPtr(model.OrgRoleAuditor),
	}); !errors.Is(err, ErrOrgSeatLimitExceeded) {
		t.Fatalf("auditor over seat limit error = %v, want ErrOrgSeatLimitExceeded", err)
	}
	if _, err := UpdateOrgUserStatusAudited(env.db, globalAdmin.Id, env.scope(seatOrg.Id), OrgUserStatusInput{
		Id: seatOp.Id, Status: model.COMMON_STATUS_DISABLED,
	}); err != nil {
		t.Fatalf("disable operator: %v", err)
	}
	if _, err := CreateOrgUserAudited(env.db, globalAdmin.Id, env.scope(seatOrg.Id), OrgUserCreateInput{
		Username: "seat-auditor", OrgRole: strPtr(model.OrgRoleAuditor),
	}); err != nil {
		t.Fatalf("create auditor after operator disable: %v", err)
	}
	if seats, err := countOrgSeats(env.db, seatOrg.Id); err != nil || seats != 1 {
		t.Fatalf("bounded org seat count = %d, %v, want 1", seats, err)
	}
}

func TestOrgMemberQueriesIncludeAllOrgRoles(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	orgA := env.createOrg("Member Roles A", 10)
	orgB := env.createOrg("Member Roles B", 10)
	enabled := model.COMMON_STATUS_ENABLE
	disabled := model.COMMON_STATUS_DISABLED
	aAdmin := env.createUser("mr-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, enabled)
	aOperator := env.createUser("mr-operator", model.RoleSelfService, orgA.Id, model.OrgRoleOperator, enabled)
	aAuditor := env.createUser("mr-auditor", model.RoleSelfService, orgA.Id, model.OrgRoleAuditor, enabled)
	aMember := env.createUser("mr-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, enabled)
	disabledOperator := env.createUser("mr-disabled-operator", model.RoleSelfService, orgA.Id, model.OrgRoleOperator, disabled)
	disabledAuditor := env.createUser("mr-disabled-auditor", model.RoleSelfService, orgA.Id, model.OrgRoleAuditor, disabled)
	staffInA := env.createUser("mr-staff", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, enabled)
	invalidInA := env.createUser("mr-invalid", model.RoleSelfService, orgA.Id, "owner", enabled)
	zeroMember := env.createUser("mr-zero", model.RoleSelfService, 0, model.OrgRoleMember, enabled)
	bMember := env.createUser("mr-b-member", model.RoleSelfService, orgB.Id, model.OrgRoleMember, enabled)
	for _, book := range []struct {
		id     string
		userID uint
	}{{"mr-ab-operator", aOperator.Id}, {"mr-ab-auditor", aAuditor.Id}} {
		if err := env.db.Create(&model.AddressBook{Id: book.id, UserId: book.userID, Password: "x", Hash: "y"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	scopeA := env.scope(orgA.Id)
	list, err := ListOrgUsersChecked(env.db, scopeA, 1, 100, nil)
	if err != nil || list.Total != 6 || len(list.Users) != 6 {
		t.Fatalf("org A list = %+v err=%v, want 6 members", list, err)
	}
	names := map[string]bool{}
	for _, user := range list.Users {
		names[user.Username] = true
	}
	for _, user := range []*model.User{aAdmin, aOperator, aAuditor, aMember, disabledOperator, disabledAuditor} {
		if !names[user.Username] {
			t.Fatalf("org A list missing %q: %v", user.Username, names)
		}
		if got, err := OrgUserByIdInScope(env.db, scopeA, user.Id); err != nil || got.Id != user.Id {
			t.Fatalf("detail %q = %+v err=%v", user.Username, got, err)
		}
	}
	for _, excluded := range []*model.User{staffInA, invalidInA, zeroMember, bMember} {
		if names[excluded.Username] {
			t.Fatalf("org A list included %q", excluded.Username)
		}
		if got, err := OrgUserByIdInScope(env.db, scopeA, excluded.Id); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
			t.Fatalf("detail %q = %+v err=%v, want not found", excluded.Username, got, err)
		}
	}
	dashboard, err := OrgDashboardForScope(env.db, scopeA)
	if err != nil || dashboard.TotalUsers != 6 || dashboard.EnabledUsers != 4 || dashboard.DisabledUsers != 2 {
		t.Fatalf("dashboard = %+v err=%v", dashboard, err)
	}
	status, err := OrgLicenseStatusForScope(env.db, scopeA)
	if err != nil || status.SeatsUsed != 4 ||
		status.Usage[model.LicenseQuotaUsers] != 6 ||
		status.Usage[model.LicenseQuotaAddressBookEntries] != 2 {
		t.Fatalf("license status = %+v err=%v", status, err)
	}
}

func TestOrgActorPermissionRevalidationAndTargetGuard(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	org := env.createOrg("Actor Guard", 0)
	scope := env.scope(org.Id)
	enabled := model.COMMON_STATUS_ENABLE
	globalAdmin := env.createUser("ag-global-admin", model.RoleAdmin, 0, "", enabled)
	orgAdmin := env.createUser("ag-org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
	operator := env.createUser("ag-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, enabled)
	auditor := env.createUser("ag-auditor", model.RoleSelfService, org.Id, model.OrgRoleAuditor, enabled)
	member := env.createUser("ag-member", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
	targetMember := env.createUser("ag-target-member", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
	targetRole := env.createUser("ag-target-role", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
	env.addToken(targetRole, "ag-role-token")

	beforeAudits := len(env.auditRows(org.Id, ""))
	beforeUsers := countAllOrgUsers(t, env.db)
	for _, actor := range []*model.User{operator, auditor, member} {
		ops := []func() error{
			func() error {
				_, err := CreateOrgUserAudited(env.db, actor.Id, scope, OrgUserCreateInput{Username: "ag-denied-" + actor.Username})
				return err
			},
			func() error {
				_, err := UpdateOrgUserAudited(env.db, actor.Id, scope, OrgUserUpdateInput{Id: targetMember.Id, Email: strPtr("denied@example.com")})
				return err
			},
			func() error {
				_, err := UpdateOrgUserStatusAudited(env.db, actor.Id, scope, OrgUserStatusInput{Id: targetMember.Id, Status: model.COMMON_STATUS_DISABLED})
				return err
			},
			func() error {
				return DeleteOrgUserAudited(env.db, actor.Id, scope, OrgUserDeleteInput{Id: targetMember.Id})
			},
			func() error {
				_, err := ResetOrgUserPasswordAudited(env.db, actor.Id, scope, OrgUserPasswordInput{Id: targetMember.Id, Password: "denied-pass"})
				return err
			},
		}
		for _, op := range ops {
			if err := op(); !errors.Is(err, ErrOrgPermissionDenied) {
				t.Fatalf("actor %q error = %v, want ErrOrgPermissionDenied", actor.Username, err)
			}
		}
	}
	if countAllOrgUsers(t, env.db) != beforeUsers || len(env.auditRows(org.Id, "")) != beforeAudits {
		t.Fatal("denied org user mutations changed users or wrote audit")
	}
	storedTarget := &model.User{}
	if err := env.db.First(storedTarget, targetMember.Id).Error; err != nil ||
		storedTarget.Email != "" || storedTarget.Status != model.COMMON_STATUS_ENABLE || storedTarget.Password != "" {
		t.Fatalf("denied mutations changed target: %+v err=%v", storedTarget, err)
	}

	// Global administrator bypasses permission checks.
	globalCreated, err := CreateOrgUserAudited(env.db, globalAdmin.Id, scope, OrgUserCreateInput{Username: "ag-global-created"})
	if err != nil || globalCreated.OrganizationId != org.Id {
		t.Fatalf("global admin create = %+v err=%v", globalCreated, err)
	}
	if _, err := UpdateOrgUserAudited(env.db, globalAdmin.Id, scope, OrgUserUpdateInput{
		Id: targetMember.Id, Nickname: strPtr("global-edit"),
	}); err != nil {
		t.Fatalf("global admin update: %v", err)
	}
	if _, err := UpdateOrgUserStatusAudited(env.db, globalAdmin.Id, scope, OrgUserStatusInput{
		Id: globalCreated.Id, Status: model.COMMON_STATUS_DISABLED,
	}); err != nil {
		t.Fatalf("global admin status: %v", err)
	}
	if _, err := ResetOrgUserPasswordAudited(env.db, globalAdmin.Id, scope, OrgUserPasswordInput{
		Id: targetMember.Id, Password: "global-pass",
	}); err != nil {
		t.Fatalf("global admin password: %v", err)
	}
	if err := DeleteOrgUserAudited(env.db, globalAdmin.Id, scope, OrgUserDeleteInput{Id: globalCreated.Id}); err != nil {
		t.Fatalf("global admin delete: %v", err)
	}

	// org_admin may assign any valid role; a role change revokes target tokens.
	for _, role := range model.OrgRoles() {
		created, err := CreateOrgUserAudited(env.db, orgAdmin.Id, scope, OrgUserCreateInput{
			Username: "ag-assigned-" + strings.TrimPrefix(role, "org_"), OrgRole: strPtr(role),
		})
		if err != nil || created.OrgRole != role {
			t.Fatalf("org admin create role %q = %+v, %v", role, created, err)
		}
	}
	if _, err := UpdateOrgUserAudited(env.db, orgAdmin.Id, scope, OrgUserUpdateInput{
		Id: targetRole.Id, OrgRole: strPtr(model.OrgRoleOperator),
	}); err != nil {
		t.Fatalf("org admin role change: %v", err)
	}
	var tokensAfter int64
	if err := env.db.Model(&model.UserToken{}).Where("user_id = ?", targetRole.Id).Count(&tokensAfter).Error; err != nil || tokensAfter != 0 {
		t.Fatalf("role-changed target tokens = %d err=%v, want 0", tokensAfter, err)
	}
	storedRole := &model.User{}
	if err := env.db.First(storedRole, targetRole.Id).Error; err != nil || storedRole.OrgRole != model.OrgRoleOperator {
		t.Fatalf("role-changed target = %+v err=%v", storedRole, err)
	}
	if _, err := UpdateOrgUserAudited(env.db, orgAdmin.Id, scope, OrgUserUpdateInput{
		Id: orgAdmin.Id, OrgRole: strPtr(model.OrgRoleMember),
	}); !errors.Is(err, ErrOrgUserSelfRoleChange) {
		t.Fatalf("self role change error = %v, want ErrOrgUserSelfRoleChange", err)
	}

	for _, actor := range []*model.User{operator, auditor, member} {
		for _, target := range model.OrgRoles() {
			if err := requireOrgRoleAssignment(actor, target); !errors.Is(err, ErrOrgPermissionDenied) {
				t.Fatalf("role assign actor %q target %q error = %v", actor.OrgRole, target, err)
			}
		}
	}
	for _, target := range model.OrgRoles() {
		if err := requireOrgRoleAssignment(orgAdmin, target); err != nil {
			t.Fatalf("org_admin assign %q: %v", target, err)
		}
		if err := requireOrgRoleAssignment(globalAdmin, target); err != nil {
			t.Fatalf("global admin assign %q: %v", target, err)
		}
	}
	for _, tc := range []struct {
		actorRole, targetRole string
		denied                bool
	}{
		{model.OrgRoleAdmin, model.OrgRoleAdmin, false},
		{model.OrgRoleOperator, model.OrgRoleMember, false},
		{model.OrgRoleOperator, model.OrgRoleOperator, false},
		{model.OrgRoleOperator, model.OrgRoleAuditor, true},
		{model.OrgRoleOperator, model.OrgRoleAdmin, true},
		{model.OrgRoleAuditor, model.OrgRoleMember, false},
		{model.OrgRoleAuditor, model.OrgRoleOperator, true},
		{model.OrgRoleAuditor, model.OrgRoleAdmin, true},
		{model.OrgRoleMember, model.OrgRoleMember, false},
		{model.OrgRoleMember, model.OrgRoleOperator, true},
	} {
		actor := &model.User{Role: model.RoleSelfService, OrgRole: tc.actorRole}
		target := &model.User{Role: model.RoleSelfService, OrgRole: tc.targetRole}
		err := requireOrgTargetPrivilege(actor, target)
		if (err != nil) != tc.denied || (err != nil && !errors.Is(err, ErrOrgPermissionDenied)) {
			t.Fatalf("target guard %q -> %q error = %v, denied=%v", tc.actorRole, tc.targetRole, err, tc.denied)
		}
	}
	if err := requireOrgTargetPrivilege(globalAdmin, &model.User{Role: model.RoleSelfService, OrgRole: model.OrgRoleAdmin}); err != nil {
		t.Fatalf("global admin target privilege guard = %v", err)
	}

	// Last-active-admin counting still considers only org_admin.
	adminOrg := env.createOrg("Last Admin Roles", 0)
	onlyAdmin := env.createUser("ag-only-admin", model.RoleSelfService, adminOrg.Id, model.OrgRoleAdmin, enabled)
	env.createUser("ag-admin-org-operator", model.RoleSelfService, adminOrg.Id, model.OrgRoleOperator, enabled)
	if _, err := UpdateOrgUserStatusAudited(env.db, globalAdmin.Id, env.scope(adminOrg.Id), OrgUserStatusInput{
		Id: onlyAdmin.Id, Status: model.COMMON_STATUS_DISABLED,
	}); !errors.Is(err, ErrOrgUserLastAdmin) {
		t.Fatalf("disable last admin with operator present = %v, want ErrOrgUserLastAdmin", err)
	}
}

func TestOrgDelegatedRolesRecognizedByIdentityAndDeviceSelection(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	org := p6Org(t, env.db, "Delegated Roles Org", model.OrganizationStatusEnabled)
	operator := p6User(t, env.db, "delegated-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	auditor := p6User(t, env.db, "delegated-auditor", model.RoleSelfService, org.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)

	emailKey := "v1:stage6-delegated-email"
	if err := env.db.Model(&model.User{}).Where("id IN ?", []uint{operator.Id, auditor.Id}).Updates(map[string]any{
		"email_key": emailKey, "email_link_eligible": true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	candidates, err := oauthEmailLinkCandidatesTx(env.db, org.Id, &emailKey)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("oauth email link candidates = %+v err=%v, want operator and auditor", candidates, err)
	}
	ids := []uint{candidates[0].Id, candidates[1].Id}
	if !slices.Contains(ids, operator.Id) || !slices.Contains(ids, auditor.Id) {
		t.Fatalf("oauth email link candidates ids = %v, want %d/%d", ids, operator.Id, auditor.Id)
	}

	operatorKey := CanonicalIdentityKey(operator.Username)
	if operatorKey == nil {
		t.Fatal("operator username key is nil")
	}
	if err := env.db.Model(&model.User{}).Where("id = ?", operator.Id).Update("username_key", *operatorKey).Error; err != nil {
		t.Fatal(err)
	}
	token := p6bSeedToken(t, env.db, org.Id, "delegated-cli", 0)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	peer := p6bCliPeer(t, env.db, lookup, "delegated-cli-peer", 0x61, 0)
	result := AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(operator.Username),
	}, token)
	assertDeviceCliLines(t, result, []string{"user_name: assigned"})
	saved := loadPeer(t, env.db, peer.RowId)
	if saved.UserId != operator.Id || saved.OrganizationId != org.Id {
		t.Fatalf("delegated CLI assignment peer = %+v", saved)
	}
}

func TestDeviceGroupAndPeerAssignPermissionRevalidation(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	orgA := env.createOrg("Perm Devices A", 0)
	orgB := env.createOrg("Perm Devices B", 0)
	scopeA := env.scope(orgA.Id)
	enabled := model.COMMON_STATUS_ENABLE
	globalAdmin := env.createUser("pd-global-admin", model.RoleAdmin, 0, "", enabled)
	operatorA := env.createUser("pd-operator-a", model.RoleSelfService, orgA.Id, model.OrgRoleOperator, enabled)
	auditorA := env.createUser("pd-auditor-a", model.RoleSelfService, orgA.Id, model.OrgRoleAuditor, enabled)
	memberA := env.createUser("pd-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, enabled)
	disabledOperator := env.createUser("pd-disabled-operator", model.RoleSelfService, orgA.Id, model.OrgRoleOperator, model.COMMON_STATUS_DISABLED)
	operatorB := env.createUser("pd-operator-b", model.RoleSelfService, orgB.Id, model.OrgRoleOperator, enabled)
	foreignOrgAdmin := env.createUser("pd-foreign-org-admin", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, enabled)

	created := &model.DeviceGroup{Name: "pd-created-by-operator"}
	if err := AllService.GroupService.DeviceGroupCreateInScope(scopeA, orgA.Id, created, operatorA); err != nil {
		t.Fatalf("operator device group create: %v", err)
	}
	if created.Id == 0 || created.OrganizationId != orgA.Id {
		t.Fatalf("created device group = %+v", created)
	}
	globalCreated := &model.DeviceGroup{Name: "pd-created-by-global-admin"}
	if err := AllService.GroupService.DeviceGroupCreateInScope(scopeA, orgA.Id, globalCreated, globalAdmin); err != nil ||
		globalCreated.OrganizationId != orgA.Id {
		t.Fatalf("global admin selected-org device group create = %+v err=%v", globalCreated, err)
	}
	groupsBefore := orgUsersCountRows(t, env.db, &model.DeviceGroup{}, "organization_id = ?", orgA.Id)
	for _, actor := range []*model.User{auditorA, memberA, disabledOperator, operatorB, foreignOrgAdmin, nil} {
		u := &model.DeviceGroup{Name: "pd-denied-create"}
		if err := AllService.GroupService.DeviceGroupCreateInScope(scopeA, orgA.Id, u, actor); !errors.Is(err, ErrOrgPermissionDenied) {
			t.Fatalf("device group create actor=%+v error = %v, want ErrOrgPermissionDenied", actor, err)
		}
	}
	if got := orgUsersCountRows(t, env.db, &model.DeviceGroup{}, "organization_id = ?", orgA.Id); got != groupsBefore {
		t.Fatalf("denied device group create changed row count %d -> %d", groupsBefore, got)
	}

	target := &model.DeviceGroup{Name: "pd-update-target", OrganizationId: orgA.Id}
	if err := env.db.Create(target).Error; err != nil {
		t.Fatal(err)
	}
	if err := AllService.GroupService.DeviceGroupUpdateInScope(scopeA, &model.DeviceGroup{IdModel: target.IdModel, Name: "pd-updated"}, operatorA); err != nil {
		t.Fatalf("operator device group update: %v", err)
	}
	if err := AllService.GroupService.DeviceGroupUpdateInScope(scopeA, &model.DeviceGroup{IdModel: target.IdModel, Name: "pd-global-updated"}, globalAdmin); err != nil {
		t.Fatalf("global admin selected-org device group update: %v", err)
	}
	if err := AllService.GroupService.DeviceGroupUpdateInScope(GlobalScope(), &model.DeviceGroup{IdModel: target.IdModel, Name: "pd-global-scope-updated"}, nil); err != nil {
		t.Fatalf("global scope device group update: %v", err)
	}
	for _, actor := range []*model.User{auditorA, memberA, disabledOperator, operatorB, foreignOrgAdmin, nil} {
		err := AllService.GroupService.DeviceGroupUpdateInScope(scopeA, &model.DeviceGroup{IdModel: target.IdModel, Name: "pd-denied-update"}, actor)
		if !errors.Is(err, ErrOrgPermissionDenied) {
			t.Fatalf("device group update actor=%+v error = %v, want ErrOrgPermissionDenied", actor, err)
		}
	}
	var storedTarget model.DeviceGroup
	if err := env.db.First(&storedTarget, target.Id).Error; err != nil || storedTarget.Name != "pd-global-scope-updated" {
		t.Fatalf("denied update changed target: %+v err=%v", storedTarget, err)
	}

	deleteTarget := &model.DeviceGroup{Name: "pd-delete-target", OrganizationId: orgA.Id}
	if err := env.db.Create(deleteTarget).Error; err != nil {
		t.Fatal(err)
	}
	deleteAuditsBefore := len(env.auditRows(orgA.Id, model.ServerAuditActionDeviceGroupDelete))
	for _, actor := range []*model.User{auditorA, memberA, disabledOperator, operatorB, foreignOrgAdmin, nil} {
		if err := AllService.GroupService.DeviceGroupDeleteInScope(scopeA, deleteTarget.Id, actor); !errors.Is(err, ErrOrgPermissionDenied) {
			t.Fatalf("device group delete actor=%+v error = %v, want ErrOrgPermissionDenied", actor, err)
		}
	}
	if err := env.db.First(&model.DeviceGroup{}, deleteTarget.Id).Error; err != nil {
		t.Fatalf("denied delete removed target: %v", err)
	}
	if got := len(env.auditRows(orgA.Id, model.ServerAuditActionDeviceGroupDelete)); got != deleteAuditsBefore {
		t.Fatalf("denied delete wrote audit: %d -> %d", deleteAuditsBefore, got)
	}
	if err := AllService.GroupService.DeviceGroupDeleteInScope(scopeA, deleteTarget.Id, operatorA); err != nil {
		t.Fatalf("operator device group delete: %v", err)
	}
	if got := len(env.auditRows(orgA.Id, model.ServerAuditActionDeviceGroupDelete)); got != deleteAuditsBefore+1 {
		t.Fatalf("successful delete audit count = %d, want %d", got, deleteAuditsBefore+1)
	}

	peerGroup := &model.DeviceGroup{Name: "pd-peer-group", OrganizationId: orgA.Id}
	if err := env.db.Create(peerGroup).Error; err != nil {
		t.Fatal(err)
	}
	makePeer := func(id string, orgID uint) *model.Peer {
		guid := "pd-guid-" + id
		peer := &model.Peer{
			Id: id, Uuid: "pd-uuid-" + id, Guid: &guid, OrganizationId: orgID,
			MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateNone,
		}
		if err := env.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
		return peer
	}
	peer := makePeer("pd-peer-1", orgA.Id)
	if result, err := AllService.PeerService.AssignDeviceInScope(scopeA, peer.RowId, &memberA.Id, &peerGroup.Id, operatorA); err != nil ||
		result == nil || result.UserId != memberA.Id || result.GroupId != peerGroup.Id {
		t.Fatalf("operator peer assign = %+v err=%v", result, err)
	}
	deniedPeer := makePeer("pd-peer-denied", orgA.Id)
	assignAuditsBefore := len(env.auditRows(orgA.Id, model.ServerAuditActionPeerAssign))
	for _, actor := range []*model.User{auditorA, memberA, disabledOperator, operatorB, foreignOrgAdmin, nil} {
		if _, err := AllService.PeerService.AssignDeviceInScope(scopeA, deniedPeer.RowId, &memberA.Id, nil, actor); !errors.Is(err, ErrOrgPermissionDenied) {
			t.Fatalf("peer assign actor=%+v error = %v, want ErrOrgPermissionDenied", actor, err)
		}
	}
	var storedPeer model.Peer
	if err := env.db.First(&storedPeer, deniedPeer.RowId).Error; err != nil || storedPeer.UserId != 0 || storedPeer.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("denied peer assign changed row: %+v err=%v", storedPeer, err)
	}
	if got := len(env.auditRows(orgA.Id, model.ServerAuditActionPeerAssign)); got != assignAuditsBefore {
		t.Fatalf("denied peer assign wrote audit: %d -> %d", assignAuditsBefore, got)
	}
	if result, err := AllService.PeerService.AssignDeviceInScope(scopeA, deniedPeer.RowId, &memberA.Id, nil, globalAdmin); err != nil || result == nil || result.UserId != memberA.Id {
		t.Fatalf("global admin selected-org peer assign = %+v err=%v", result, err)
	}
	legacyPeer := makePeer("pd-peer-legacy", 0)
	legacyOperator := env.createUser("pd-global-staff-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	if result, err := AllService.PeerService.AssignDeviceInScope(GlobalScope(), legacyPeer.RowId, &memberA.Id, nil, legacyOperator); err != nil ||
		result == nil || result.UserId != memberA.Id {
		t.Fatalf("global scope peer assign = %+v err=%v", result, err)
	}
}

func queuedOrgRoleChange(t *testing.T, env *orgUsersServiceEnv, actor *model.User, org *model.Organization, newRole string, run func() error) error {
	t.Helper()
	lockHeld := make(chan struct{})
	release := make(chan struct{})
	released := make(chan struct{})
	go func() {
		defer close(released)
		_ = env.db.Transaction(func(tx *gorm.DB) error {
			var locked model.Organization
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, org.Id).Error; err != nil {
				t.Errorf("lock organization: %v", err)
				return err
			}
			if err := tx.Model(&model.User{}).Where("id = ?", actor.Id).Update("org_role", newRole).Error; err != nil {
				t.Errorf("change queued actor role: %v", err)
				return err
			}
			close(lockHeld)
			<-release
			return nil
		})
	}()
	<-lockHeld
	result := make(chan error, 1)
	go func() { result <- run() }()
	time.Sleep(150 * time.Millisecond)
	close(release)
	<-released
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("queued mutation did not finish")
		return nil
	}
}

func TestDeviceGroupAndPeerAssignQueuedPermissionRevocation(t *testing.T) {
	t.Run("device group create", func(t *testing.T) {
		env := newOrgUsersFileEnv(t)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("Queued Group Org", 0)
		actor := env.createUser("queued-group-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
		target := &model.DeviceGroup{Name: "queued-denied-group"}
		err := queuedOrgRoleChange(t, env, actor, org, model.OrgRoleAuditor, func() error {
			return AllService.GroupService.DeviceGroupCreateInScope(env.scope(org.Id), org.Id, target, actor)
		})
		if !errors.Is(err, ErrOrgPermissionDenied) {
			t.Fatalf("queued device group create error = %v, want ErrOrgPermissionDenied", err)
		}
		if got := orgUsersCountRows(t, env.db, &model.DeviceGroup{}, "name = ?", "queued-denied-group"); got != 0 {
			t.Fatalf("queued denied create wrote %d rows", got)
		}
	})

	t.Run("peer assign", func(t *testing.T) {
		env := newOrgUsersFileEnv(t)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("Queued Peer Org", 0)
		actor := env.createUser("queued-peer-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
		member := env.createUser("queued-peer-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		guid := "queued-peer-guid"
		peer := &model.Peer{
			Id: "queued-peer", Uuid: "queued-peer-uuid", Guid: &guid, OrganizationId: org.Id,
			MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateNone,
		}
		if err := env.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
		err := queuedOrgRoleChange(t, env, actor, org, model.OrgRoleAuditor, func() error {
			_, err := AllService.PeerService.AssignDeviceInScope(env.scope(org.Id), peer.RowId, &member.Id, nil, actor)
			return err
		})
		if !errors.Is(err, ErrOrgPermissionDenied) {
			t.Fatalf("queued peer assign error = %v, want ErrOrgPermissionDenied", err)
		}
		var stored model.Peer
		if err := env.db.First(&stored, peer.RowId).Error; err != nil || stored.UserId != 0 || stored.AssignmentState != model.PeerAssignmentStateNone {
			t.Fatalf("queued denied peer assign changed row: %+v err=%v", stored, err)
		}
		if got := len(env.auditRows(org.Id, model.ServerAuditActionPeerAssign)); got != 0 {
			t.Fatalf("queued denied peer assign wrote %d audit rows", got)
		}
	})
}
