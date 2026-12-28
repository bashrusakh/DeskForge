package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newDeviceOrgTestEnv(t *testing.T) *orgUsersServiceEnv {
	t.Helper()
	env := newOrgUsersFileEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	AllService.DeviceTokenService = &DeviceTokenService{}
	AllService.DeviceDeploymentService = &DeviceDeploymentService{}
	prevDeployNow, prevTokenNow := deviceDeployNow, deviceTokenNow
	deviceDeployNow = time.Now
	deviceTokenNow = time.Now
	t.Cleanup(func() {
		deviceDeployNow, deviceTokenNow = prevDeployNow, prevTokenNow
	})
	return env
}

func deviceTokenTestIssuer(t *testing.T, env *orgUsersServiceEnv) *model.User {
	t.Helper()
	var issuer model.User
	err := env.db.Where("username = ?", "device-token-test-issuer").First(&issuer).Error
	if err == nil {
		return &issuer
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("load device token test issuer: %v", err)
	}
	return env.createUser("device-token-test-issuer", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
}

func orgAccessToken(t *testing.T, env *orgUsersServiceEnv, orgID uint, name string) (*model.DeviceApiToken, string) {
	t.Helper()
	scope := GlobalScope()
	if orgID > 0 {
		scope = env.scope(orgID)
	}
	token, secret, err := AllService.DeviceTokenService.CreateForScope(
		scope, name, []string{model.DeviceTokenScopeDevicesWrite}, 0, deviceTokenTestIssuer(t, env),
	)
	if err != nil {
		t.Fatalf("create scope token %q: %v", name, err)
	}
	return token, secret
}

func deviceOrgMemberUser(env *orgUsersServiceEnv, name string, orgID uint) *model.User {
	return env.createUser(name, model.RoleSelfService, orgID, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
}

func mustCreateDeviceGroupInOrg(t *testing.T, db *gorm.DB, name string, orgID uint) *model.DeviceGroup {
	t.Helper()
	group := &model.DeviceGroup{Name: name, OrganizationId: orgID}
	if err := db.Create(group).Error; err != nil {
		t.Fatalf("create device group %q: %v", name, err)
	}
	return group
}

func createCliOrgPeer(t *testing.T, env *orgUsersServiceEnv, lookup *fakePeerClaimLookup, seed byte, mutate func(*model.Peer)) model.Peer {
	t.Helper()
	peer := managedPeer(seed)
	if mutate != nil {
		mutate(peer)
	}
	mustCreatePeer(t, env.db, peer)
	lookup.registrations[peer.Id] = PeerRegistration{
		Guid: *peer.Guid, Id: peer.Id, Uuid: projectionHexUuid(seed), Status: 1,
	}
	return *peer
}

func latestAudit(t *testing.T, db *gorm.DB, action string) model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := db.Where("action = ?", action).Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("load %s audits: %v", action, err)
	}
	if len(rows) == 0 {
		t.Fatalf("no %s audit rows", action)
	}
	return rows[len(rows)-1]
}

func TestDeviceTokenOrgBindingScopeAndDisableCleanup(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Token Org A", 0)
	orgB := env.createOrg("Token Org B", 0)
	opA := env.createUser("token-op-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	opGlobal := env.createUser("token-op-global", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

	tokenA, secretA := orgAccessToken(t, env, orgA.Id, "scope-a")
	if tokenA.OrganizationId != orgA.Id {
		t.Fatalf("scope token organization = %d, want %d", tokenA.OrganizationId, orgA.Id)
	}
	tokenB, secretB := orgAccessToken(t, env, orgB.Id, "scope-b")
	tokenGlobal, _ := orgAccessToken(t, env, 0, "scope-global")
	if tokenGlobal.OrganizationId != 0 {
		t.Fatalf("global token organization = %d, want 0", tokenGlobal.OrganizationId)
	}
	createAudit := latestAudit(t, env.db, model.ServerAuditActionDeviceTokenCreate)
	if createAudit.OrganizationId != 0 {
		t.Fatalf("global create audit org = %d, want 0", createAudit.OrganizationId)
	}
	var auditA model.ServerAudit
	if err := env.db.Where("action = ? AND object_id = ?", model.ServerAuditActionDeviceTokenCreate,
		fmt.Sprint(tokenA.Id)).First(&auditA).Error; err != nil || auditA.OrganizationId != orgA.Id {
		t.Fatalf("scope create audit = %+v err=%v", auditA, err)
	}
	if _, _, err := AllService.DeviceTokenService.CreateForScope(env.scope(99999), "missing-org",
		[]string{model.DeviceTokenScopeDevicesRead}, 0, opA); !errors.Is(err, ErrOrgContextDenied) {
		t.Fatalf("missing org scope error = %v, want ErrOrgContextDenied", err)
	}
	disabledOrg := env.createOrg("Token Disabled Org", 0)
	if err := env.db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := AllService.DeviceTokenService.CreateForScope(env.scope(disabledOrg.Id), "disabled-org",
		[]string{model.DeviceTokenScopeDevicesRead}, 0, opA); !errors.Is(err, ErrOrgContextDenied) {
		t.Fatalf("disabled org scope error = %v, want ErrOrgContextDenied", err)
	}

	// Legacy Create derives the org from the persisted operator, not the
	// caller-supplied struct fields.
	forged := &model.User{
		IdModel: model.IdModel{Id: opA.Id}, Username: "forged",
		Role: model.RoleAdmin, OrganizationId: orgB.Id, OrgRole: model.OrgRoleAdmin,
	}
	legacyA, _, _ := AllService.DeviceTokenService.Create("legacy-org", []string{model.DeviceTokenScopeDevicesRead}, 0, forged)
	if legacyA.OrganizationId != orgA.Id {
		t.Fatalf("legacy Create token org = %d, want persisted operator org %d", legacyA.OrganizationId, orgA.Id)
	}
	legacyGlobal, _, _ := AllService.DeviceTokenService.Create("legacy-global", []string{model.DeviceTokenScopeDevicesRead}, 0, opGlobal)
	if legacyGlobal.OrganizationId != 0 {
		t.Fatalf("global legacy token org = %d, want 0", legacyGlobal.OrganizationId)
	}
	if legacy, _, err := AllService.DeviceTokenService.Create(
		"legacy-nil", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	); !errors.Is(err, ErrOrgContextDenied) || legacy != nil {
		t.Fatalf("flag-on nil operator create = %+v err=%v, want ErrOrgContextDenied", legacy, err)
	}
	env.cfg.App.OrganizationsEnabled = false
	legacyOff, _, _ := AllService.DeviceTokenService.Create("legacy-off", []string{model.DeviceTokenScopeDevicesRead}, 0, opA)
	legacyOffNil, _, err := AllService.DeviceTokenService.Create(
		"legacy-off-nil", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("flag-off nil operator create: %v", err)
	}
	env.cfg.App.OrganizationsEnabled = true
	if legacyOff.OrganizationId != 0 || legacyOffNil.OrganizationId != 0 {
		t.Fatalf("flag-off token orgs = %d/%d, want 0", legacyOff.OrganizationId, legacyOffNil.OrganizationId)
	}

	listA, err := AllService.DeviceTokenService.ListInScope(env.scope(orgA.Id), 0, 0)
	if err != nil {
		t.Fatalf("list scope A: %v", err)
	}
	if listA.Total != 2 || len(listA.DeviceApiTokens) != 2 {
		t.Fatalf("scope A tokens total=%d rows=%d, want 2", listA.Total, len(listA.DeviceApiTokens))
	}
	for _, row := range listA.DeviceApiTokens {
		if row.OrganizationId != orgA.Id {
			t.Fatalf("scope A list leaked org %d token", row.OrganizationId)
		}
	}
	raw, err := json.Marshal(listA.Safe())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secretA) || strings.Contains(string(raw), tokenA.TokenHash) {
		t.Fatalf("safe list leaked token secret or hash: %s", raw)
	}
	if err := AllService.DeviceTokenService.RevokeInScope(env.scope(orgA.Id), tokenB.Id, opA); !errors.Is(err, ErrDeviceTokenNotFound) {
		t.Fatalf("foreign revoke error = %v, want ErrDeviceTokenNotFound", err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secretB); err != nil {
		t.Fatalf("foreign token was affected by scoped revoke: %v", err)
	}
	if err := AllService.DeviceTokenService.RevokeInScope(env.scope(orgA.Id), tokenA.Id, opA); err != nil {
		t.Fatalf("scoped revoke: %v", err)
	}
	if revokeAudit := latestAudit(t, env.db, model.ServerAuditActionDeviceTokenRevoke); revokeAudit.OrganizationId != orgA.Id {
		t.Fatalf("revoke audit org = %d, want %d", revokeAudit.OrganizationId, orgA.Id)
	}
	if err := AllService.DeviceTokenService.RevokeInScope(env.scope(orgA.Id), tokenA.Id, opA); err != nil {
		t.Fatalf("idempotent scoped revoke: %v", err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secretA); !errors.Is(err, ErrDeviceTokenRevoked) {
		t.Fatalf("revoked token authenticate = %v, want ErrDeviceTokenRevoked", err)
	}

	// Disabled and missing organizations invalidate an otherwise live token.
	tokenAuth, secretAuth := orgAccessToken(t, env, orgB.Id, "auth-org")
	if err := env.db.Model(&model.Organization{}).Where("id = ?", orgB.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secretAuth); !errors.Is(err, ErrDeviceTokenInvalid) {
		t.Fatalf("disabled org authenticate = %v, want ErrDeviceTokenInvalid", err)
	}
	if err := env.db.Model(&model.Organization{}).Where("id = ?", orgB.Id).
		Update("status", model.OrganizationStatusEnabled).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secretAuth); err != nil {
		t.Fatalf("re-enabled org authenticate: %v", err)
	}
	if err := env.db.Delete(&model.Organization{}, orgB.Id).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secretAuth); !errors.Is(err, ErrDeviceTokenInvalid) {
		t.Fatalf("missing org authenticate = %v, want ErrDeviceTokenInvalid", err)
	}
	_ = tokenAuth
}

func TestOrganizationDisableRevokesDeviceCredentials(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Disable Org A", 0)
	orgB := env.createOrg("Disable Org B", 0)
	admin := env.createUser("disable-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	tokenA, secretA := orgAccessToken(t, env, orgA.Id, "disable-a")
	tokenB, _ := orgAccessToken(t, env, orgB.Id, "disable-b")
	now := time.Now().Unix()
	if err := env.db.Create(&model.DeviceDeployment{
		Id: "dep-a-unconsumed", OrganizationId: orgA.Id, TokenId: tokenA.Id, ExpiresAt: now + 3600,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.DeviceDeployment{
		Id: "dep-a-consumed", OrganizationId: orgA.Id, TokenId: tokenA.Id,
		ExpiresAt: now - 1, ConsumedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&model.DeviceDeployment{
		Id: "dep-b-unconsumed", OrganizationId: orgB.Id, TokenId: tokenB.Id, ExpiresAt: now + 3600,
	}).Error; err != nil {
		t.Fatal(err)
	}

	if _, _, err := DisableOrganizationAudited(env.db, admin, orgA.Id); err != nil {
		t.Fatalf("disable organization: %v", err)
	}
	var storedA, storedB model.DeviceApiToken
	if err := env.db.First(&storedA, tokenA.Id).Error; err != nil || storedA.RevokedAt == 0 {
		t.Fatalf("disabled org token = %+v err=%v, want revoked", storedA, err)
	}
	if err := env.db.First(&storedB, tokenB.Id).Error; err != nil || storedB.RevokedAt != 0 {
		t.Fatalf("other org token = %+v err=%v, want live", storedB, err)
	}
	var deployments []model.DeviceDeployment
	if err := env.db.Order("id asc").Find(&deployments).Error; err != nil {
		t.Fatal(err)
	}
	if len(deployments) != 2 || deployments[0].Id != "dep-a-consumed" || deployments[1].Id != "dep-b-unconsumed" {
		t.Fatalf("remaining deployments = %+v, want consumed A and live B", deployments)
	}
	disableAudit := latestAudit(t, env.db, model.ServerAuditActionOrganizationDisable)
	if !strings.Contains(disableAudit.Context, "revoked_device_tokens=1") ||
		!strings.Contains(disableAudit.Context, "deleted_device_deployments=1") {
		t.Fatalf("disable audit context = %q, want bounded device counts", disableAudit.Context)
	}

	if _, err := UpdateOrganizationAudited(env.db, admin, OrganizationUpdateInput{
		Id: orgA.Id, Status: intPtr(model.OrganizationStatusEnabled),
	}); err != nil {
		t.Fatalf("re-enable organization: %v", err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secretA); !errors.Is(err, ErrDeviceTokenRevoked) {
		t.Fatalf("re-enabled token authenticate = %v, want still revoked", err)
	}
	var restoredCount int64
	if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", "dep-a-unconsumed").
		Count(&restoredCount).Error; err != nil || restoredCount != 0 {
		t.Fatalf("unconsumed deployment resurrected after re-enable: count=%d err=%v", restoredCount, err)
	}
	if _, _, err := AllService.DeviceTokenService.CreateForScope(
		env.scope(orgA.Id), "fresh-after-enable", []string{model.DeviceTokenScopeDevicesRead}, 0, admin,
	); err != nil {
		t.Fatalf("new token after re-enable: %v", err)
	}

	if _, err := UpdateOrganizationAudited(env.db, admin, OrganizationUpdateInput{
		Id: orgB.Id, Status: intPtr(model.OrganizationStatusDisabled),
	}); err != nil {
		t.Fatalf("update-disable organization: %v", err)
	}
	if err := env.db.First(&storedB, tokenB.Id).Error; err != nil || storedB.RevokedAt == 0 {
		t.Fatalf("update-disabled org token = %+v err=%v, want revoked", storedB, err)
	}
	var countB int64
	if err := env.db.Model(&model.DeviceDeployment{}).Where("organization_id = ? AND consumed_at = 0", orgB.Id).
		Count(&countB).Error; err != nil || countB != 0 {
		t.Fatalf("update-disabled org unconsumed deployments = %d err=%v", countB, err)
	}
	updateAudit := latestAudit(t, env.db, model.ServerAuditActionOrganizationUpdate)
	if !strings.Contains(updateAudit.Context, "revoked_device_tokens=1") ||
		!strings.Contains(updateAudit.Context, "deleted_device_deployments=1") {
		t.Fatalf("update-disable audit context = %q, want bounded device counts", updateAudit.Context)
	}
}

func TestDeviceDeployOrgBoundaryAndPolicy(t *testing.T) {
	t.Run("upsert stores org and rejects cross-org rows", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Deploy Org A", 0)
		orgB := env.createOrg("Deploy Org B", 0)
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "deploy-a")
		tokenB, _ := orgAccessToken(t, env, orgB.Id, "deploy-b")
		token0, _ := orgAccessToken(t, env, 0, "deploy-zero")
		seedDeployPolicy(t, env.db, true)
		lookup := &fakeDeployLookup{}

		if got := AllService.DeviceDeploymentService.Deploy(
			"peer-a", deployUuidBase64(0x11), deployPkBase64(0x11), tokenA, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("org A deploy = %q, want OK", got)
		}
		row := loadDeployment(t, env.db, "peer-a")
		if row.OrganizationId != orgA.Id || row.TokenId != tokenA.Id {
			t.Fatalf("stored deployment = %+v, want org %d token %d", row, orgA.Id, tokenA.Id)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionDeviceDeploy)
		if audit.OrganizationId != orgA.Id {
			t.Fatalf("deploy audit org = %d, want %d", audit.OrganizationId, orgA.Id)
		}
		if got := AllService.DeviceDeploymentService.Deploy(
			"peer-a", deployUuidBase64(0x11), deployPkBase64(0x11), tokenB, lookup,
		); got != DeviceDeployResultIDTaken {
			t.Fatalf("cross-org live deploy = %q, want ID_TAKEN", got)
		}
		before := loadDeployment(t, env.db, "peer-a")
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", "peer-a").
			Update("consumed_at", time.Now().Unix()).Error; err != nil {
			t.Fatal(err)
		}
		before = loadDeployment(t, env.db, "peer-a")
		if got := AllService.DeviceDeploymentService.Deploy(
			"peer-a", deployUuidBase64(0x12), deployPkBase64(0x12), tokenB, lookup,
		); got != DeviceDeployResultIDTaken {
			t.Fatalf("cross-org consumed replace = %q, want ID_TAKEN", got)
		}
		if after := loadDeployment(t, env.db, "peer-a"); after.OrganizationId != orgA.Id || after.UuidHex != before.UuidHex ||
			after.ConsumedAt != before.ConsumedAt {
			t.Fatalf("cross-org deploy replaced the row: %+v, before %+v", after, before)
		}
		if got := AllService.DeviceDeploymentService.Deploy(
			"peer-a", deployUuidBase64(0x13), deployPkBase64(0x13), tokenA, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("same-org consumed replace = %q, want OK", got)
		}
		row = loadDeployment(t, env.db, "peer-a")
		if row.OrganizationId != orgA.Id || row.UuidHex != deployUuidHex(0x13) || row.ConsumedAt != 0 {
			t.Fatalf("same-org replacement row = %+v", row)
		}
		if got := AllService.DeviceDeploymentService.Deploy(
			"peer-zero", deployUuidBase64(0x14), deployPkBase64(0x14), token0, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("server org0 deploy = %q, want OK", got)
		}
		if got := AllService.DeviceDeploymentService.Deploy(
			"peer-zero", deployUuidBase64(0x15), deployPkBase64(0x15), tokenA, lookup,
		); got != DeviceDeployResultIDTaken {
			t.Fatalf("org token replacing org0 row = %q, want ID_TAKEN", got)
		}
	})

	t.Run("registration branch enforces attribution", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Reg Org A", 0)
		orgB := env.createOrg("Reg Org B", 0)
		userA := deviceOrgMemberUser(env, "reg-user-a", orgA.Id)
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "reg-a")
		tokenB, _ := orgAccessToken(t, env, orgB.Id, "reg-b")
		token0, _ := orgAccessToken(t, env, 0, "reg-zero")
		lookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{}}
		addRegisteredPeer := func(id string, seed byte, owner *model.User) {
			guid := projectionGuid(seed)
			peer := &model.Peer{Id: id, Uuid: projectionBase64Uuid(seed), Guid: &guid, MatchState: model.PeerMatchStateMatched}
			if owner != nil {
				peer.UserId = owner.Id
				peer.AssignmentState = model.PeerAssignmentStateVerified
			}
			mustCreatePeer(t, env.db, peer)
			lookup.registrations[id] = PeerRegistration{Guid: guid, Id: id, Uuid: projectionHexUuid(seed), Pk: deployPkHex(0x21)}
		}
		addRegisteredPeer("reg-owned-a", 0x21, userA)
		addRegisteredPeer("reg-unowned", 0x22, nil)
		// A registration with no projection row still has an HBBS identity.
		lookup.registrations["reg-missing-projection"] = PeerRegistration{
			Guid: projectionGuid(0x23), Id: "reg-missing-projection",
			Uuid: projectionHexUuid(0x23), Pk: deployPkHex(0x21),
		}
		deploy := func(id string, seed byte, token *model.DeviceApiToken) DeviceDeployResult {
			return AllService.DeviceDeploymentService.Deploy(
				id, deployUuidBase64(seed), deployPkBase64(0x21), token, lookup,
			)
		}
		if got := deploy("reg-owned-a", 0x21, tokenA); got != DeviceDeployResultOK {
			t.Fatalf("same-org registration = %q, want OK", got)
		}
		if got := deploy("reg-owned-a", 0x21, tokenB); got != DeviceDeployResultIDTaken {
			t.Fatalf("foreign-org registration = %q, want ID_TAKEN", got)
		}
		if got := deploy("reg-owned-a", 0x21, token0); got != DeviceDeployResultIDTaken {
			t.Fatalf("server token on org peer registration = %q, want ID_TAKEN", got)
		}
		if got := deploy("reg-unowned", 0x22, tokenA); got != DeviceDeployResultIDTaken {
			t.Fatalf("unowned registration without receipt = %q, want ID_TAKEN", got)
		}
		if got := deploy("reg-unowned", 0x22, token0); got != DeviceDeployResultOK {
			t.Fatalf("legacy org0 registration on unowned peer = %q, want OK", got)
		}
		// An old consumed deployment row without a receipt grants no org right.
		if err := env.db.Create(&model.DeviceDeployment{
			Id: "reg-unowned", OrganizationId: orgA.Id, ConsumedAt: time.Now().Unix(),
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		if got := deploy("reg-unowned", 0x22, tokenA); got != DeviceDeployResultIDTaken {
			t.Fatalf("consumed deployment without receipt = %q, want ID_TAKEN", got)
		}
		unownedGuid := lookup.registrations["reg-unowned"].Guid
		lookup.grantDeployReceipt(t, unownedGuid, orgB.Id)
		if got := deploy("reg-unowned", 0x22, tokenA); got != DeviceDeployResultIDTaken {
			t.Fatalf("wrong-org receipt = %q, want ID_TAKEN", got)
		}
		lookup.grantDeployReceipt(t, unownedGuid, orgA.Id)
		if got := deploy("reg-unowned", 0x22, tokenA); got != DeviceDeployResultOK {
			t.Fatalf("matching-org receipt = %q, want OK", got)
		}
		if got := deploy("reg-missing-projection", 0x23, tokenA); got != DeviceDeployResultIDTaken {
			t.Fatalf("unprojected registration without projection = %q, want ID_TAKEN", got)
		}
		if err := env.db.Create(&model.DeviceDeployment{
			Id: "reg-missing-projection", OrganizationId: orgA.Id, ConsumedAt: time.Now().Unix(),
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		lookup.grantDeployReceipt(t, lookup.registrations["reg-missing-projection"].Guid, orgA.Id)
		if got := deploy("reg-missing-projection", 0x23, tokenA); got != DeviceDeployResultIDTaken {
			t.Fatalf("unprojected registration with receipt = %q, want ID_TAKEN", got)
		}
	})

	t.Run("existing projection peer foreign attribution rejects deploy", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Deploy Peer Org A", 0)
		orgB := env.createOrg("Deploy Peer Org B", 0)
		userB := deviceOrgMemberUser(env, "deploy-peer-user-b", orgB.Id)
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "deploy-peer-a")
		tokenB, _ := orgAccessToken(t, env, orgB.Id, "deploy-peer-b")
		seedDeployPolicy(t, env.db, true)
		lookup := &fakeDeployLookup{}
		foreignGuid := projectionGuid(0x2a)
		mustCreatePeer(t, env.db, &model.Peer{
			Id: "foreign-gone", Guid: &foreignGuid, MatchState: model.PeerMatchStateRegistrationGone,
			UserId: userB.Id, AssignmentState: model.PeerAssignmentStateVerified,
		})
		if got := AllService.DeviceDeploymentService.Deploy(
			"foreign-gone", deployUuidBase64(0x2b), deployPkBase64(0x2b), tokenA, lookup,
		); got != DeviceDeployResultIDTaken {
			t.Fatalf("foreign-attributed projection deploy = %q, want ID_TAKEN", got)
		}
		var count int64
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", "foreign-gone").
			Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("foreign-attributed deploy wrote %d rows err=%v, want 0", count, err)
		}
		if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceDeploy); audit.OrganizationId != orgA.Id ||
			!strings.Contains(audit.Context, "deploy_result=ID_TAKEN") {
			t.Fatalf("foreign-attributed deploy audit = %+v", audit)
		}
		if got := AllService.DeviceDeploymentService.Deploy(
			"foreign-gone", deployUuidBase64(0x2c), deployPkBase64(0x2c), tokenB, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("own-org projection deploy = %q, want OK", got)
		}
		if row := loadDeployment(t, env.db, "foreign-gone"); row.OrganizationId != orgB.Id {
			t.Fatalf("own-org projection deployment = %+v, want org %d", row, orgB.Id)
		}
		mustCreatePeer(t, env.db, &model.Peer{Id: "unowned-gone", MatchState: model.PeerMatchStateRegistrationGone})
		if got := AllService.DeviceDeploymentService.Deploy(
			"unowned-gone", deployUuidBase64(0x2d), deployPkBase64(0x2d), tokenA, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("unowned projection deploy = %q, want OK", got)
		}
		if row := loadDeployment(t, env.db, "unowned-gone"); row.OrganizationId != orgA.Id {
			t.Fatalf("unowned projection deployment = %+v, want org %d", row, orgA.Id)
		}
		if got := AllService.DeviceDeploymentService.Deploy(
			"truly-new", deployUuidBase64(0x2e), deployPkBase64(0x2e), tokenA, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("new id deploy = %q, want OK", got)
		}
	})

	t.Run("persisted token organization is authoritative", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Token Authority Org A", 0)
		orgB := env.createOrg("Token Authority Org B", 0)
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "token-authority-a")
		tokenZero, _ := orgAccessToken(t, env, 0, "token-authority-zero")
		seedDeployPolicy(t, env.db, true)
		lookup := &fakeDeployLookup{}

		mismatched := *tokenA
		mismatched.OrganizationId = orgB.Id
		if got := AllService.DeviceDeploymentService.Deploy(
			"mismatch-peer", deployUuidBase64(0x2f), deployPkBase64(0x2f), &mismatched, lookup,
		); got != DeviceDeployResultServerError {
			t.Fatalf("mismatched token pointer deploy = %q, want SERVER_ERROR", got)
		}
		var count int64
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", "mismatch-peer").
			Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("mismatched token deploy wrote %d rows err=%v, want 0", count, err)
		}
		if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceDeploy); audit.OrganizationId != orgA.Id ||
			audit.Result != model.ServerAuditResultFailure ||
			!strings.Contains(audit.Context, "deploy_result=SERVER_ERROR") {
			t.Fatalf("mismatched token deploy audit = %+v", audit)
		}

		zeroOrgPointer := *tokenA
		zeroOrgPointer.OrganizationId = 0
		if got := AllService.DeviceDeploymentService.Deploy(
			"adopt-peer", deployUuidBase64(0x30), deployPkBase64(0x30), &zeroOrgPointer, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("zero pointer org deploy = %q, want OK", got)
		}
		if row := loadDeployment(t, env.db, "adopt-peer"); row.OrganizationId != orgA.Id || row.TokenId != tokenA.Id {
			t.Fatalf("adopted persisted organization row = %+v, want org %d token %d", row, orgA.Id, tokenA.Id)
		}

		missingToken := &model.DeviceApiToken{IdModel: model.IdModel{Id: 999999}}
		if got := AllService.DeviceDeploymentService.Deploy(
			"missing-token-peer", deployUuidBase64(0x31), deployPkBase64(0x31), missingToken, lookup,
		); got != DeviceDeployResultServerError {
			t.Fatalf("missing persisted token deploy = %q, want SERVER_ERROR", got)
		}
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", "missing-token-peer").
			Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("missing persisted token wrote %d rows err=%v, want 0", count, err)
		}
		if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceDeploy); audit.Result != model.ServerAuditResultFailure ||
			!strings.Contains(audit.Context, "deploy_result=SERVER_ERROR") {
			t.Fatalf("missing token deploy audit = %+v", audit)
		}

		for _, tc := range []struct {
			name      string
			tokenId   uint
			tokenOrg  uint
			wantError error
		}{
			{"stored org A with deployment org B", tokenA.Id, orgB.Id, ErrDeviceTokenInvalid},
			{"stored org 0 with deployment org A", tokenZero.Id, orgA.Id, ErrDeviceTokenInvalid},
			{"stored org A with deployment org 0", tokenA.Id, 0, ErrDeviceTokenInvalid},
			{"matching org A", tokenA.Id, orgA.Id, nil},
		} {
			err := env.db.Transaction(func(tx *gorm.DB) error {
				return requireDeployTokenActive(tx, tc.tokenId, tc.tokenOrg, time.Now().Unix())
			})
			if tc.wantError == nil && err != nil {
				t.Fatalf("%s: requireDeployTokenActive = %v, want nil", tc.name, err)
			}
			if tc.wantError != nil && !errors.Is(err, tc.wantError) {
				t.Fatalf("%s: requireDeployTokenActive = %v, want %v", tc.name, err, tc.wantError)
			}
		}

		synthetic := &model.DeviceApiToken{OrganizationId: orgB.Id}
		if got := AllService.DeviceDeploymentService.Deploy(
			"synthetic-token-peer", deployUuidBase64(0x33), deployPkBase64(0x33), synthetic, lookup,
		); got != DeviceDeployResultServerError {
			t.Fatalf("synthetic zero-id token deploy = %q, want SERVER_ERROR", got)
		}
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", "synthetic-token-peer").
			Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("synthetic zero-id token deploy wrote %d rows err=%v, want 0", count, err)
		}
		if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceDeploy); audit.OrganizationId != 0 ||
			audit.Result != model.ServerAuditResultFailure ||
			!strings.Contains(audit.Context, "deploy_result=SERVER_ERROR") ||
			!strings.Contains(audit.Context, "token_id=0") {
			t.Fatalf("synthetic zero-id token audit = %+v", audit)
		}
		env.cfg.App.OrganizationsEnabled = false
		if got := AllService.DeviceDeploymentService.Deploy(
			"synthetic-token-peer-off", deployUuidBase64(0x34), deployPkBase64(0x34), synthetic, lookup,
		); got != DeviceDeployResultOK {
			t.Fatalf("flag-off synthetic zero-id token deploy = %q, want OK", got)
		}
		if row := loadDeployment(t, env.db, "synthetic-token-peer-off"); row.OrganizationId != 0 || row.TokenId != 0 {
			t.Fatalf("flag-off synthetic zero-id token row = %+v, want org 0 token 0", row)
		}
		env.cfg.App.OrganizationsEnabled = true

		if err := env.db.Migrator().DropTable(&model.DeviceApiToken{}); err != nil {
			t.Fatal(err)
		}
		if got := AllService.DeviceDeploymentService.Deploy(
			"db-error-peer", deployUuidBase64(0x32), deployPkBase64(0x32), tokenA, lookup,
		); got != DeviceDeployResultServerError {
			t.Fatalf("token pre-read DB error deploy = %q, want SERVER_ERROR", got)
		}
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", "db-error-peer").
			Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("token pre-read DB error wrote %d rows err=%v, want 0", count, err)
		}
	})

	t.Run("deploy policy org boundary", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Policy Org A", 0)
		orgB := env.createOrg("Policy Org B", 0)
		userA := deviceOrgMemberUser(env, "policy-user-a", orgA.Id)
		userB := deviceOrgMemberUser(env, "policy-user-b", orgB.Id)
		seedDeployPolicy(t, env.db, true)
		now := time.Now()
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "policy-deploy-a")
		tokenZero, _ := orgAccessToken(t, env, 0, "policy-deploy-zero")
		seedRow := func(id string, orgID, tokenID uint) {
			if err := env.db.Create(&model.DeviceDeployment{
				Id: id, UuidHex: deployUuidHex(0x31), PkHex: deployPkHex(0x31),
				OrganizationId: orgID, TokenId: tokenID, ExpiresAt: now.Add(time.Hour).Unix(),
			}).Error; err != nil {
				t.Fatal(err)
			}
		}
		seedRow("policy-a", orgA.Id, tokenA.Id)
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-a", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || !allow {
			t.Fatalf("enabled org policy = %v, %v; want allow", allow, err)
		}
		if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume); audit.OrganizationId != orgA.Id {
			t.Fatalf("consume audit org = %d, want %d", audit.OrganizationId, orgA.Id)
		}
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-a", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || allow {
			t.Fatalf("consumed row allowed again = %v, %v", allow, err)
		}

		seedRow("policy-disabled", orgA.Id, tokenA.Id)
		if err := env.db.Model(&model.Organization{}).Where("id = ?", orgA.Id).
			Update("status", model.OrganizationStatusDisabled).Error; err != nil {
			t.Fatal(err)
		}
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-disabled", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || allow {
			t.Fatalf("disabled org policy = %v, %v; want deny nil", allow, err)
		}
		if row := loadDeployment(t, env.db, "policy-disabled"); row.ConsumedAt != 0 {
			t.Fatalf("denied policy consumed row: %+v", row)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", orgA.Id).
			Update("status", model.OrganizationStatusEnabled).Error; err != nil {
			t.Fatal(err)
		}

		seedRow("policy-missing-org", 99999, tokenA.Id)
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-missing-org", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || allow {
			t.Fatalf("missing org policy = %v, %v; want deny nil", allow, err)
		}
		if row := loadDeployment(t, env.db, "policy-missing-org"); row.ConsumedAt != 0 {
			t.Fatalf("missing-org denied policy consumed row: %+v", row)
		}

		seedRow("policy-conflict", orgA.Id, tokenA.Id)
		conflictGuid := projectionGuid(0x32)
		peerB := &model.Peer{
			Id: "policy-conflict", Uuid: projectionBase64Uuid(0x32), Guid: &conflictGuid,
			MatchState: model.PeerMatchStateMatched, UserId: userB.Id,
			AssignmentState: model.PeerAssignmentStateVerified,
		}
		mustCreatePeer(t, env.db, peerB)
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-conflict", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || allow {
			t.Fatalf("peer conflict policy = %v, %v; want deny nil", allow, err)
		}
		if row := loadDeployment(t, env.db, "policy-conflict"); row.ConsumedAt != 0 {
			t.Fatalf("peer-conflict denied policy consumed row: %+v", row)
		}
		if err := env.db.Model(&model.Peer{}).Where("row_id = ?", peerB.RowId).
			Updates(map[string]any{"user_id": userA.Id}).Error; err != nil {
			t.Fatal(err)
		}
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-conflict", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || !allow {
			t.Fatalf("peer matching org policy = %v, %v; want allow", allow, err)
		}

		seedRow("policy-zero", 0, tokenZero.Id)
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-zero", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || !allow {
			t.Fatalf("legacy org0 policy = %v, %v; want allow", allow, err)
		}
		seedRow("policy-zero-conflict", 0, tokenZero.Id)
		zeroGuid := projectionGuid(0x33)
		mustCreatePeer(t, env.db, &model.Peer{
			Id: "policy-zero-conflict", Uuid: projectionBase64Uuid(0x33), Guid: &zeroGuid,
			MatchState: model.PeerMatchStateMatched, UserId: userA.Id,
			AssignmentState: model.PeerAssignmentStateVerified,
		})
		if allow, err := DeployPolicyDecision(context.Background(), env.db, "policy-zero-conflict", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || allow {
			t.Fatalf("org0 deployment crossing org peer = %v, %v; want deny nil", allow, err)
		}
		if row := loadDeployment(t, env.db, "policy-zero-conflict"); row.ConsumedAt != 0 {
			t.Fatalf("org0 conflict denied policy consumed row: %+v", row)
		}
	})
}

func TestDeviceCliOrgBoundary(t *testing.T) {
	t.Run("same org assignment and scoped target lookups", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Cli Org A", 0)
		orgB := env.createOrg("Cli Org B", 0)
		userA := deviceOrgMemberUser(env, "cli-user-a", orgA.Id)
		userA2 := deviceOrgMemberUser(env, "cli-user-a2", orgA.Id)
		userB := deviceOrgMemberUser(env, "cli-user-b", orgB.Id)
		groupA := mustCreateDeviceGroupInOrg(t, env.db, "cli-group-a", orgA.Id)
		groupA2 := mustCreateDeviceGroupInOrg(t, env.db, "cli-group-a2", orgA.Id)
		groupB := mustCreateDeviceGroupInOrg(t, env.db, "cli-group-b", orgB.Id)
		sharedA := mustCreateDeviceGroupInOrg(t, env.db, "shared-name", orgA.Id)
		_ = mustCreateDeviceGroupInOrg(t, env.db, "shared-name", orgB.Id)
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "cli-a")
		lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
		AllService.PeerService.ClaimLookup = lookup
		peer := createCliOrgPeer(t, env, lookup, 0x41, func(p *model.Peer) {
			p.UserId = userA.Id
			p.GroupId = groupA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(userA2.Username),
			DeviceGroupName: cliString(groupA2.Name), Note: cliString("org note"),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{
			"user_name: assigned", "device_group_name: assigned", "note: applied",
		})
		saved := loadPeer(t, env.db, peer.RowId)
		if saved.UserId != userA2.Id || saved.GroupId != groupA2.Id ||
			saved.AssignmentState != model.PeerAssignmentStateVerified || saved.Note != "org note" {
			t.Fatalf("same-org assignment = %+v", saved)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		if audit.OrganizationId != orgA.Id || !strings.Contains(audit.Context, "cli_result=applied") {
			t.Fatalf("CLI success audit = %+v, want org %d applied", audit, orgA.Id)
		}

		// Same group name in another org is not ambiguous.
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString("shared-name"),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device_group_name: assigned"})
		if saved := loadPeer(t, env.db, peer.RowId); saved.GroupId != sharedA.Id {
			t.Fatalf("shared group resolved to %d, want org A group %d", saved.GroupId, sharedA.Id)
		}
		_ = mustCreateDeviceGroupInOrg(t, env.db, "shared-name", orgA.Id)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString("shared-name"),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device_group_name: device group name is ambiguous"})

		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(userB.Username), Note: cliString("foreign"),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"user_name: user not found", "note: aborted"})
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString(groupB.Name),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device_group_name: device group not found"})
		if saved := loadPeer(t, env.db, peer.RowId); saved.UserId != userA2.Id || saved.GroupId != sharedA.Id {
			t.Fatalf("foreign target changed peer: %+v", saved)
		}
		failureAudit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		if failureAudit.OrganizationId != orgA.Id || !strings.Contains(failureAudit.Context, "cause=org_denied") {
			t.Fatalf("foreign target failure audit = %+v", failureAudit)
		}
	})

	t.Run("peer attribution and unowned claim", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Cli Peer Org A", 0)
		orgB := env.createOrg("Cli Peer Org B", 0)
		userA := deviceOrgMemberUser(env, "cli-peer-user-a", orgA.Id)
		userB := deviceOrgMemberUser(env, "cli-peer-user-b", orgB.Id)
		user0 := env.createUser("cli-peer-user-zero", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		groupB := mustCreateDeviceGroupInOrg(t, env.db, "cli-peer-group-b", orgB.Id)
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "cli-peer-a")
		tokenB, _ := orgAccessToken(t, env, orgB.Id, "cli-peer-b")
		token0, _ := orgAccessToken(t, env, 0, "cli-peer-zero")
		lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
		AllService.PeerService.ClaimLookup = lookup

		peerForeign := createCliOrgPeer(t, env, lookup, 0x42, func(p *model.Peer) {
			p.UserId = userB.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerForeign.Id, Uuid: peerForeign.Uuid, Note: cliString("no"),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "note: aborted"})
		if saved := loadPeer(t, env.db, peerForeign.RowId); saved.Note != "" {
			t.Fatalf("foreign peer changed: %+v", saved)
		}
		failureAudit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		wantRejectedContext := fmt.Sprintf("token_id=%d cli_result=rejected cause=registration_not_found", tokenA.Id)
		if failureAudit.OrganizationId != orgA.Id ||
			failureAudit.Result != model.ServerAuditResultFailure ||
			failureAudit.ObjectGuid != nil || failureAudit.ObjectId != peerForeign.Id ||
			failureAudit.Context != wantRejectedContext ||
			strings.Contains(failureAudit.Context, *peerForeign.Guid) {
			t.Fatalf("foreign peer audit = %+v", failureAudit)
		}

		peerMixed := createCliOrgPeer(t, env, lookup, 0x43, func(p *model.Peer) {
			p.UserId = userA.Id
			p.GroupId = groupB.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerMixed.Id, Uuid: peerMixed.Uuid, Note: cliString("no"),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "note: aborted"})

		peerUnowned := createCliOrgPeer(t, env, lookup, 0x44, nil)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, UserName: cliString(userA.Username),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
		if err := env.db.Create(&model.DeviceDeployment{
			Id: peerUnowned.Id, OrganizationId: orgA.Id, ConsumedAt: 0,
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, UserName: cliString(userA.Username),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", peerUnowned.Id).
			Updates(map[string]any{"organization_id": orgB.Id, "consumed_at": time.Now().Unix()}).Error; err != nil {
			t.Fatal(err)
		}
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, UserName: cliString(userA.Username),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", peerUnowned.Id).
			Update("organization_id", orgA.Id).Error; err != nil {
			t.Fatal(err)
		}
		// The old consumed row still grants no right without a receipt.
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, UserName: cliString(userA.Username),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
		lookup.grantDeployReceipt(t, *peerUnowned.Guid, orgB.Id)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, UserName: cliString(userA.Username),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
		lookup.grantDeployReceipt(t, *peerUnowned.Guid, orgA.Id)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, UserName: cliString(userA.Username),
		}, tokenA.Id)
		assertDeviceCliLines(t, result, []string{"user_name: assigned"})
		saved := loadPeer(t, env.db, peerUnowned.RowId)
		if saved.UserId != userA.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
			t.Fatalf("claimed unowned peer = %+v", saved)
		}
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, Note: cliString("foreign"),
		}, tokenB.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "note: aborted"})

		peerZero := createCliOrgPeer(t, env, lookup, 0x45, nil)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerZero.Id, Uuid: peerZero.Uuid, UserName: cliString(user0.Username),
		}, token0.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
		if err := env.db.Create(&model.DeviceDeployment{
			Id: peerZero.Id, OrganizationId: 0, ConsumedAt: time.Now().Unix(),
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		lookup.grantDeployReceipt(t, *peerZero.Guid, orgA.Id)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerZero.Id, Uuid: peerZero.Uuid, UserName: cliString(user0.Username),
		}, token0.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
		if saved := loadPeer(t, env.db, peerZero.RowId); saved.UserId != 0 ||
			saved.AssignmentState != model.PeerAssignmentStateNone {
			t.Fatalf("server-scoped claim changed peer = %+v", saved)
		}
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, Note: cliString("zero crosses"),
		}, token0.Id)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "note: aborted"})
	})

	t.Run("inactive or cross organization token rejected", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Cli Token Org", 0)
		userA := deviceOrgMemberUser(env, "cli-token-user", orgA.Id)
		tokenA, _ := orgAccessToken(t, env, orgA.Id, "cli-token-active")
		lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
		AllService.PeerService.ClaimLookup = lookup
		peer := createCliOrgPeer(t, env, lookup, 0x46, func(p *model.Peer) {
			p.UserId = userA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		call := func(tokenId uint) DeviceCliResult {
			return AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
				Id: peer.Id, Uuid: peer.Uuid, Note: cliString("denied"),
			}, tokenId)
		}
		if err := env.db.Model(&model.DeviceApiToken{}).Where("id = ?", tokenA.Id).
			Updates(map[string]any{"expires_at": time.Now().Add(-time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
		assertDeviceCliLines(t, call(tokenA.Id), []string{"device: assignment failed", "note: aborted"})
		if saved := loadPeer(t, env.db, peer.RowId); saved.Note != "" {
			t.Fatalf("expired token changed peer: %+v", saved)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		if audit.OrganizationId != orgA.Id || !strings.Contains(audit.Context, "cause=org_denied") {
			t.Fatalf("expired token audit = %+v", audit)
		}
		if err := env.db.Model(&model.DeviceApiToken{}).Where("id = ?", tokenA.Id).
			Updates(map[string]any{"expires_at": 0, "revoked_at": time.Now().Unix()}).Error; err != nil {
			t.Fatal(err)
		}
		assertDeviceCliLines(t, call(tokenA.Id), []string{"device: assignment failed", "note: aborted"})
		if err := env.db.Model(&model.DeviceApiToken{}).Where("id = ?", tokenA.Id).
			Updates(map[string]any{"revoked_at": 0}).Error; err != nil {
			t.Fatal(err)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", orgA.Id).
			Update("status", model.OrganizationStatusDisabled).Error; err != nil {
			t.Fatal(err)
		}
		assertDeviceCliLines(t, call(tokenA.Id), []string{"device: assignment failed", "note: aborted"})
		assertDeviceCliLines(t, call(99999), []string{"device: assignment failed", "note: aborted"})
		if saved := loadPeer(t, env.db, peer.RowId); saved.Note != "" {
			t.Fatalf("inactive tokens changed peer: %+v", saved)
		}
	})
}

func TestDeviceCliMissingProjectionCauseByOrganizationFlag(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Cli Cause Org A", 0)
	token, _ := orgAccessToken(t, env, orgA.Id, "cli-cause-token")
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	const missingID = "stage4-cli-cause-missing"
	lookup.registrations[missingID] = PeerRegistration{
		Guid: projectionGuid(0xc1), Id: missingID,
		Uuid: projectionHexUuid(0xc1), Status: 1,
	}
	request := DeviceCliAssignment{Id: missingID, Uuid: projectionBase64Uuid(0xc1)}

	result := AllService.PeerService.AssignDeviceCli(request, token.Id)
	assertDeviceCliLines(t, result, []string{"device: registration not found"})
	flagOnAudit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
	wantFlagOn := fmt.Sprintf("token_id=%d cli_result=rejected cause=registration_not_found", token.Id)
	if flagOnAudit.OrganizationId != orgA.Id || flagOnAudit.Result != model.ServerAuditResultFailure ||
		flagOnAudit.ObjectGuid != nil || flagOnAudit.ObjectId != missingID || flagOnAudit.Context != wantFlagOn {
		t.Fatalf("flag-on missing projection audit = %+v, want org %d context %q", flagOnAudit, orgA.Id, wantFlagOn)
	}

	env.cfg.App.OrganizationsEnabled = false
	result = AllService.PeerService.AssignDeviceCli(request, token.Id)
	assertDeviceCliLines(t, result, []string{"device: registration not found"})
	flagOffAudit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
	wantFlagOff := fmt.Sprintf("token_id=%d cli_result=rejected cause=row_missing", token.Id)
	if flagOffAudit.OrganizationId != 0 || flagOffAudit.Result != model.ServerAuditResultFailure ||
		flagOffAudit.ObjectGuid != nil || flagOffAudit.ObjectId != missingID || flagOffAudit.Context != wantFlagOff {
		t.Fatalf("flag-off missing projection audit = %+v, want org 0 context %q", flagOffAudit, wantFlagOff)
	}
	if got := countPeers(t, env.db); got != 0 {
		t.Fatalf("missing projection requests created %d peers, want 0", got)
	}
}

func TestAssignDeviceOrgValidationAndUserDeleteAudit(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Assign Org A", 0)
	orgB := env.createOrg("Assign Org B", 0)
	userA := deviceOrgMemberUser(env, "assign-user-a", orgA.Id)
	userB := deviceOrgMemberUser(env, "assign-user-b", orgB.Id)
	admin := env.createUser("assign-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	groupA := mustCreateDeviceGroupInOrg(t, env.db, "assign-group-a", orgA.Id)
	groupB := mustCreateDeviceGroupInOrg(t, env.db, "assign-group-b", orgB.Id)
	group0 := mustCreateDeviceGroupInOrg(t, env.db, "assign-group-zero", 0)
	peer := managedPeer(0x51)
	mustCreatePeer(t, env.db, peer)
	assertAuditMatchesPeerOrg := func(rowID uint) {
		t.Helper()
		saved := loadPeer(t, env.db, rowID)
		peerOrg, err := PeerOrganizationID(env.db, &saved)
		if err != nil {
			t.Fatalf("PeerOrganizationID: %v", err)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionPeerAssign)
		if audit.OrganizationId != peerOrg {
			t.Fatalf("peer %d audit org = %d, PeerOrganizationID = %d", rowID, audit.OrganizationId, peerOrg)
		}
	}

	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(userA.Id), assignUint(groupA.Id), admin); err != nil {
		t.Fatalf("valid org assignment: %v", err)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionPeerAssign); audit.OrganizationId != orgA.Id {
		t.Fatalf("peer assign audit org = %d, want %d", audit.OrganizationId, orgA.Id)
	}
	assertAuditMatchesPeerOrg(peer.RowId)
	beforeAuditCount := int64(0)
	if err := env.db.Model(&model.ServerAudit{}).Where("action = ?", model.ServerAuditActionPeerAssign).
		Count(&beforeAuditCount).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(userA.Id), assignUint(groupB.Id), admin); !errors.Is(err, ErrPeerAssignOrgInvalid) {
		t.Fatalf("mismatched group assignment error = %v, want ErrPeerAssignOrgInvalid", err)
	}
	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(admin.Id), assignUint(groupA.Id), admin); !errors.Is(err, ErrPeerAssignOrgInvalid) {
		t.Fatalf("global owner with org group error = %v, want ErrPeerAssignOrgInvalid", err)
	}
	var afterAuditCount int64
	if err := env.db.Model(&model.ServerAudit{}).Where("action = ?", model.ServerAuditActionPeerAssign).
		Count(&afterAuditCount).Error; err != nil {
		t.Fatal(err)
	}
	if afterAuditCount != beforeAuditCount {
		t.Fatalf("rejected org assignment wrote audits: %d -> %d", beforeAuditCount, afterAuditCount)
	}
	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(userA.Id), assignUint(group0.Id), admin); err != nil {
		t.Fatalf("org owner with org0 group: %v", err)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionPeerAssign); audit.OrganizationId != orgA.Id {
		t.Fatalf("org owner org0 group audit org = %d, want %d", audit.OrganizationId, orgA.Id)
	}
	assertAuditMatchesPeerOrg(peer.RowId)
	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(0), assignUint(groupB.Id), admin); err != nil {
		t.Fatalf("no-owner org group assignment: %v", err)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionPeerAssign); audit.OrganizationId != orgB.Id {
		t.Fatalf("no-owner org group audit org = %d, want %d", audit.OrganizationId, orgB.Id)
	}
	assertAuditMatchesPeerOrg(peer.RowId)
	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(userA.Id), nil, admin); !errors.Is(err, ErrPeerAssignOrgInvalid) {
		t.Fatalf("org owner over foreign group error = %v, want ErrPeerAssignOrgInvalid", err)
	}
	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(userB.Id), assignUint(groupB.Id), admin); err != nil {
		t.Fatalf("org B owner and group assignment: %v", err)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionPeerAssign); audit.OrganizationId != orgB.Id {
		t.Fatalf("org B peer assign audit org = %d, want %d", audit.OrganizationId, orgB.Id)
	}
	assertAuditMatchesPeerOrg(peer.RowId)

	disabledOrg := env.createOrg("Assign Disabled Org", 0)
	disabledOwner := env.createUser("assign-disabled-owner", model.RoleSelfService, disabledOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setTestOrgDisabled(t, env, disabledOrg.Id)
	missingOrgOwner := env.createUser("assign-missing-org-owner", model.RoleSelfService, 999999, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	zeroOwner := env.createUser("assign-zero-owner", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	peerDisabledOwner := managedPeer(0x54)
	peerDisabledOwner.UserId = disabledOwner.Id
	peerDisabledOwner.AssignmentState = model.PeerAssignmentStateVerified
	mustCreatePeer(t, env.db, peerDisabledOwner)
	peerMissingOrgOwner := managedPeer(0x55)
	mustCreatePeer(t, env.db, peerMissingOrgOwner)
	var rejectedAuditsBefore int64
	if err := env.db.Model(&model.ServerAudit{}).Where("action = ?", model.ServerAuditActionPeerAssign).
		Count(&rejectedAuditsBefore).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := AllService.PeerService.AssignDevice(peerDisabledOwner.RowId, nil, assignUint(group0.Id), admin); !errors.Is(err, ErrPeerAssignOrgInvalid) {
		t.Fatalf("disabled-org verified owner error = %v, want ErrPeerAssignOrgInvalid", err)
	}
	if _, err := AllService.PeerService.AssignDevice(peerMissingOrgOwner.RowId, assignUint(missingOrgOwner.Id), nil, admin); !errors.Is(err, ErrPeerAssignOrgInvalid) {
		t.Fatalf("missing-org verified owner error = %v, want ErrPeerAssignOrgInvalid", err)
	}
	var rejectedAuditsAfter int64
	if err := env.db.Model(&model.ServerAudit{}).Where("action = ?", model.ServerAuditActionPeerAssign).
		Count(&rejectedAuditsAfter).Error; err != nil {
		t.Fatal(err)
	}
	if rejectedAuditsAfter != rejectedAuditsBefore {
		t.Fatalf("rejected org assignments wrote audits: %d -> %d", rejectedAuditsBefore, rejectedAuditsAfter)
	}
	if saved := loadPeer(t, env.db, peerDisabledOwner.RowId); saved.UserId != disabledOwner.Id ||
		saved.GroupId != 0 || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("rejected disabled-org assignment changed peer: %+v", saved)
	}
	if saved := loadPeer(t, env.db, peerMissingOrgOwner.RowId); saved.UserId != 0 ||
		saved.GroupId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("rejected missing-org assignment changed peer: %+v", saved)
	}
	peerZeroOwner := managedPeer(0x56)
	mustCreatePeer(t, env.db, peerZeroOwner)
	if _, err := AllService.PeerService.AssignDevice(peerZeroOwner.RowId, assignUint(zeroOwner.Id), assignUint(group0.Id), admin); err != nil {
		t.Fatalf("org-zero legacy owner assignment: %v", err)
	}
	assertAuditMatchesPeerOrg(peerZeroOwner.RowId)

	peerStaff := managedPeer(0x52)
	mustCreatePeer(t, env.db, peerStaff)
	if _, err := AllService.PeerService.AssignDevice(peerStaff.RowId, assignUint(admin.Id), assignUint(group0.Id), admin); err != nil {
		t.Fatalf("global staff owner with org0 group: %v", err)
	}
	assertAuditMatchesPeerOrg(peerStaff.RowId)

	env.cfg.App.OrganizationsEnabled = false
	peerOff := managedPeer(0x53)
	mustCreatePeer(t, env.db, peerOff)
	if _, err := AllService.PeerService.AssignDevice(peerOff.RowId, assignUint(userA.Id), assignUint(groupB.Id), admin); err != nil {
		t.Fatalf("flag-off mixed assignment must stay allowed: %v", err)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionPeerAssign); audit.OrganizationId != 0 {
		t.Fatalf("flag-off peer assign audit org = %d, want 0", audit.OrganizationId)
	}
	env.cfg.App.OrganizationsEnabled = true

	userDelete := deviceOrgMemberUser(env, "assign-delete-audit", orgA.Id)
	if err := AllService.UserService.Delete(userDelete, admin); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionUserDelete); audit.OrganizationId != orgA.Id {
		t.Fatalf("user delete audit org = %d, want %d", audit.OrganizationId, orgA.Id)
	}
}

func TestDeviceCliOrgOwnerGroupConsistency(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Cli Consistency Org A", 0)
	userA := deviceOrgMemberUser(env, "cli-consistency-user-a", orgA.Id)
	staff := env.createUser("cli-consistency-staff", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	zeroOwner := env.createUser("cli-consistency-zero", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	invalidRoleOwner := env.createUser("cli-consistency-invalid", model.RoleSelfService, orgA.Id, "", model.COMMON_STATUS_ENABLE)
	groupA := mustCreateDeviceGroupInOrg(t, env.db, "cli-consistency-group-a", orgA.Id)
	group0 := mustCreateDeviceGroupInOrg(t, env.db, "cli-consistency-group-zero", 0)
	tokenA, _ := orgAccessToken(t, env, orgA.Id, "cli-consistency-a")
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	grantReceipt := func(t *testing.T, peer model.Peer, orgID uint) {
		t.Helper()
		if peer.Guid == nil {
			t.Fatal("receipt fixture peer has no guid")
		}
		lookup.grantDeployReceipt(t, *peer.Guid, orgID)
	}
	deviceCliAuditCount := func(t *testing.T) int64 {
		t.Helper()
		var count int64
		if err := env.db.Model(&model.ServerAudit{}).
			Where("action = ?", model.ServerAuditActionDeviceCli).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		return count
	}
	assertFailureAudit := func(t *testing.T, before int64) {
		t.Helper()
		if got := deviceCliAuditCount(t); got != before+1 {
			t.Fatalf("device_cli audits = %d, want %d", got, before+1)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		if audit.OrganizationId != orgA.Id || audit.Result != model.ServerAuditResultFailure ||
			audit.ObjectGuid != nil ||
			!strings.Contains(audit.Context, "cause=org_denied") ||
			!strings.Contains(audit.Context, "cli_result=failed") {
			t.Fatalf("denial audit = %+v", audit)
		}
	}

	peerValid := createCliOrgPeer(t, env, lookup, 0x61, func(p *model.Peer) {
		p.UserId = userA.Id
		p.GroupId = groupA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerValid.Id, Uuid: peerValid.Uuid, Note: cliString("valid"),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"note: applied"})
	if saved := loadPeer(t, env.db, peerValid.RowId); saved.Note != "valid" {
		t.Fatalf("valid owner/group assignment = %+v", saved)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli); audit.OrganizationId != orgA.Id ||
		audit.Result != model.ServerAuditResultSuccess {
		t.Fatalf("valid owner/group audit = %+v", audit)
	}

	peerOwnerOrg0Group := createCliOrgPeer(t, env, lookup, 0x62, func(p *model.Peer) {
		p.UserId = userA.Id
		p.GroupId = group0.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerOwnerOrg0Group.Id, Uuid: peerOwnerOrg0Group.Uuid, Note: cliString("org0-group"),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"note: applied"})
	if saved := loadPeer(t, env.db, peerOwnerOrg0Group.RowId); saved.Note != "org0-group" {
		t.Fatalf("org owner with org0 group assignment = %+v", saved)
	}

	peerUnowned := createCliOrgPeer(t, env, lookup, 0x63, nil)
	grantReceipt(t, peerUnowned, orgA.Id)
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerUnowned.Id, Uuid: peerUnowned.Uuid, DeviceGroupName: cliString(groupA.Name),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"device_group_name: assigned"})
	if saved := loadPeer(t, env.db, peerUnowned.RowId); saved.GroupId != groupA.Id {
		t.Fatalf("unowned device org group assignment = %+v", saved)
	}

	for _, tc := range []struct {
		name    string
		ownerID uint
		seed    byte
	}{
		{"global staff owner with org group", staff.Id, 0x64},
		{"org-zero owner with org group", zeroOwner.Id, 0x65},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := createCliOrgPeer(t, env, lookup, tc.seed, func(p *model.Peer) {
				p.UserId = tc.ownerID
				p.GroupId = groupA.Id
				p.AssignmentState = model.PeerAssignmentStateVerified
			})
			grantReceipt(t, peer, orgA.Id)
			beforeAudits := deviceCliAuditCount(t)
			result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
				Id: peer.Id, Uuid: peer.Uuid, Note: cliString("rejected"),
			}, tokenA.Id)
			assertDeviceCliLines(t, result, []string{"device: assignment failed", "note: aborted"})
			if saved := loadPeer(t, env.db, peer.RowId); saved.Note != "" ||
				saved.UserId != tc.ownerID || saved.GroupId != groupA.Id {
				t.Fatalf("rejected assignment changed peer: %+v", saved)
			}
			assertFailureAudit(t, beforeAudits)
		})
	}

	peerInvalidRole := createCliOrgPeer(t, env, lookup, 0x66, func(p *model.Peer) {
		p.UserId = invalidRoleOwner.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	beforeAudits := deviceCliAuditCount(t)
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerInvalidRole.Id, Uuid: peerInvalidRole.Uuid, Note: cliString("invalid-role"),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"device: assignment failed", "note: aborted"})
	if saved := loadPeer(t, env.db, peerInvalidRole.RowId); saved.Note != "" {
		t.Fatalf("invalid-role owner assignment changed peer: %+v", saved)
	}
	assertFailureAudit(t, beforeAudits)

	env.cfg.App.OrganizationsEnabled = false
	peerOff := createCliOrgPeer(t, env, lookup, 0x67, func(p *model.Peer) {
		p.UserId = staff.Id
		p.GroupId = groupA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerOff.Id, Uuid: peerOff.Uuid, Note: cliString("flagoff"),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"note: applied"})
	if saved := loadPeer(t, env.db, peerOff.RowId); saved.Note != "flagoff" {
		t.Fatalf("flag-off legacy assignment = %+v", saved)
	}
	if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli); audit.OrganizationId != 0 ||
		audit.Result != model.ServerAuditResultSuccess {
		t.Fatalf("flag-off legacy audit = %+v", audit)
	}
	env.cfg.App.OrganizationsEnabled = true
}
