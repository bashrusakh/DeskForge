package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newP6bServiceEnv(t *testing.T, enabled bool) *orgUsersServiceEnv {
	t.Helper()
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = enabled
	AllService.DeviceTokenService = &DeviceTokenService{}
	AllService.DeviceDeploymentService = &DeviceDeploymentService{}
	if err := env.db.AutoMigrate(&model.AccessPolicy{}); err != nil {
		t.Fatalf("migrate access policies: %v", err)
	}
	return env
}

func p6bUserWithKey(t *testing.T, db *gorm.DB, name string, orgID uint) *model.User {
	t.Helper()
	user := p6User(t, db, name, model.RoleSelfService, orgID, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	key := CanonicalIdentityKey(name)
	if err := db.Model(&model.User{}).Where("id = ?", user.Id).
		Update("username_key", *key).Error; err != nil {
		t.Fatalf("set username key: %v", err)
	}
	return user
}

func p6bSeedToken(t *testing.T, db *gorm.DB, orgID uint, name string, expiresAt int64) *model.DeviceApiToken {
	t.Helper()
	token := &model.DeviceApiToken{
		OrganizationId: orgID,
		Name:           name,
		TokenHash:      HashDeviceTokenSecret("dfd_" + name + fmt.Sprintf("-%d", orgID)),
		Scopes:         model.DeviceTokenScopeDevicesWrite,
		ExpiresAt:      expiresAt,
	}
	if err := db.Create(token).Error; err != nil {
		t.Fatalf("seed device token %q: %v", name, err)
	}
	return token
}

func p6bCliPeer(t *testing.T, db *gorm.DB, lookup *fakePeerClaimLookup, id string, seed byte, orgID uint) model.Peer {
	t.Helper()
	guid := projectionGuid(seed)
	peer := &model.Peer{
		Id: id, Uuid: projectionBase64Uuid(seed), Guid: &guid,
		OrganizationId: orgID, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateNone,
	}
	mustCreatePeer(t, db, peer)
	if lookup != nil {
		lookup.registrations[id] = PeerRegistration{
			Guid: guid, Id: id, Uuid: projectionHexUuid(seed), Pk: deployPkHex(seed),
		}
	}
	return *peer
}

func p6bDeployAudits(t *testing.T, db *gorm.DB, action string) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := db.Where("action = ?", action).Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("load %s audits: %v", action, err)
	}
	return rows
}

func p6bPeerUnchanged(t *testing.T, before, after model.Peer, what string) {
	t.Helper()
	if after.OrganizationId != before.OrganizationId || after.UserId != before.UserId ||
		after.GroupId != before.GroupId || after.AssignmentState != before.AssignmentState ||
		after.Alias != before.Alias || after.Note != before.Note || after.Username != before.Username ||
		after.MatchState != before.MatchState ||
		(after.Guid == nil) != (before.Guid == nil) ||
		(after.Guid != nil && *after.Guid != *before.Guid) {
		t.Fatalf("%s changed peer: after=%+v before=%+v", what, after, before)
	}
}

func TestP6bDeviceTokenAuthOrganization(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	orgA := p6Org(t, env.db, "P6b Auth A", model.OrganizationStatusEnabled)
	orgDisabled := p6Org(t, env.db, "P6b Auth Disabled", model.OrganizationStatusDisabled)
	active := p6bSeedToken(t, env.db, orgA.Id, "active", 0)
	disabled := p6bSeedToken(t, env.db, orgDisabled.Id, "disabled-org", 0)
	orgZero := p6bSeedToken(t, env.db, 0, "org-zero", 0)
	missingOrg := p6bSeedToken(t, env.db, 999999, "missing-org", 0)

	token, _, err := AllService.DeviceTokenService.Authenticate("dfd_" + "active" + fmt.Sprintf("-%d", orgA.Id))
	if err != nil || token.Id != active.Id || token.OrganizationId != orgA.Id {
		t.Fatalf("active authenticate = %+v err=%v", token, err)
	}
	if token.LastUsedAt == 0 {
		t.Fatal("valid authentication did not refresh last_used_at")
	}
	for _, tc := range []struct {
		name   string
		token  *model.DeviceApiToken
		expect error
	}{
		{"org zero", orgZero, ErrDeviceTokenInvalid},
		{"missing org", missingOrg, ErrDeviceTokenInvalid},
		{"disabled org", disabled, ErrDeviceTokenInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := "dfd_" + tc.token.Name + fmt.Sprintf("-%d", tc.token.OrganizationId)
			if _, _, err := AllService.DeviceTokenService.Authenticate(secret); !errors.Is(err, tc.expect) {
				t.Fatalf("authenticate = %v, want %v", err, tc.expect)
			}
			stored := loadDeviceToken(t, env.db, tc.token.Id)
			if stored.LastUsedAt != 0 {
				t.Fatalf("invalid token refreshed last_used_at: %+v", stored)
			}
		})
	}

	flagOff := newP6bServiceEnv(t, false)
	offOrg := p6Org(t, flagOff.db, "P6b Off Org", model.OrganizationStatusDisabled)
	offToken := p6bSeedToken(t, flagOff.db, offOrg.Id, "off-token", 0)
	if got, _, err := AllService.DeviceTokenService.Authenticate(
		"dfd_" + "off-token" + fmt.Sprintf("-%d", offOrg.Id),
	); err != nil || got.Id != offToken.Id {
		t.Fatalf("flag-off authenticate changed: %+v err=%v", got, err)
	}
}

func TestP6bDeployOrganizationDecisionTable(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	db := env.db
	orgA := p6Org(t, db, "P6b Deploy A", model.OrganizationStatusEnabled)
	orgB := p6Org(t, db, "P6b Deploy B", model.OrganizationStatusEnabled)
	orgDisabled := p6Org(t, db, "P6b Deploy Disabled", model.OrganizationStatusDisabled)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	tokenA := p6bSeedToken(t, db, orgA.Id, "deploy-a", 0)
	lookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{}}
	deploy := func(id string, uuidSeed, pkSeed byte, token *model.DeviceApiToken) DeviceDeployResult {
		t.Helper()
		return AllService.DeviceDeploymentService.Deploy(
			id, deployUuidBase64(uuidSeed), deployPkBase64(pkSeed), token, lookup,
		)
	}
	lastDeployAudit := func() model.ServerAudit {
		t.Helper()
		rows := p6bDeployAudits(t, db, model.ServerAuditActionDeviceDeploy)
		if len(rows) == 0 {
			t.Fatal("no device_deploy audit rows")
		}
		return rows[len(rows)-1]
	}

	if got := deploy("bad id", 1, 1, tokenA); got != DeviceDeployResultInvalidInput {
		t.Fatalf("invalid tuple = %q", got)
	}
	if entry := lastDeployAudit(); entry.OrganizationId != orgA.Id || entry.Result != model.ServerAuditResultFailure {
		t.Fatalf("invalid audit = %+v", entry)
	}
	lookup.err = ErrPeerCommandFailed
	if got := deploy("peer-hbbs", 1, 1, tokenA); got != DeviceDeployResultServerError {
		t.Fatalf("HBBS unavailable = %q", got)
	}
	if entry := lastDeployAudit(); entry.OrganizationId != orgA.Id {
		t.Fatalf("HBBS failure audit org = %d", entry.OrganizationId)
	}
	lookup.err = nil

	register := func(id string, seed byte) PeerRegistration {
		reg := PeerRegistration{
			Guid: projectionGuid(seed), Id: id,
			Uuid: projectionHexUuid(seed), Pk: deployPkHex(seed),
		}
		lookup.registrations[id] = reg
		return reg
	}
	// Existing registration: absent, org 0 and own org allow OK; foreign org
	// rejects ID_TAKEN; matching never claims or changes the peer row.
	reg := register("existing-absent", 0x11)
	if got := deploy("existing-absent", 0x11, 0x11, tokenA); got != DeviceDeployResultOK {
		t.Fatalf("absent projection = %q", got)
	}
	_ = reg
	peerZero := &model.Peer{Id: "existing-zero", Uuid: projectionBase64Uuid(0x12), Guid: strPtr(projectionGuid(0x12)), MatchState: model.PeerMatchStateMatched}
	mustCreatePeer(t, db, peerZero)
	register("existing-zero", 0x12)
	if got := deploy("existing-zero", 0x12, 0x12, tokenA); got != DeviceDeployResultOK {
		t.Fatalf("org0 projection = %q", got)
	}
	if saved := loadPeer(t, db, peerZero.RowId); saved.OrganizationId != 0 {
		t.Fatalf("existing registration bound peer org: %+v", saved)
	}
	peerOwn := p6MatchedPeer(t, db, "existing-own", 0x13, orgA.Id, 0, 0)
	register("existing-own", 0x13)
	if got := deploy("existing-own", 0x13, 0x13, tokenA); got != DeviceDeployResultOK {
		t.Fatalf("own projection = %q", got)
	}
	reg = register("existing-foreign", 0x14)
	p6MatchedPeer(t, db, "existing-foreign", 0x14, orgB.Id, 0, 0)
	if got := deploy("existing-foreign", 0x14, 0x14, tokenA); got != DeviceDeployResultIDTaken {
		t.Fatalf("foreign projection = %q", got)
	}
	if entry := lastDeployAudit(); entry.OrganizationId != orgA.Id || !strings.Contains(entry.Context, "deploy_result=ID_TAKEN") {
		t.Fatalf("foreign registration audit = %+v", entry)
	}
	_ = reg
	if got := deploy("existing-own", 0x99, 0x99, tokenA); got != DeviceDeployResultIDTaken {
		t.Fatalf("registration mismatch = %q", got)
	}
	_ = peerOwn

	// RequireDeployment off: NOT_ENABLED without any row.
	if err := db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("require_deployment", false).Error; err != nil {
		t.Fatal(err)
	}
	if got := deploy("peer-off", 0x15, 0x15, tokenA); got != DeviceDeployResultNotEnabled {
		t.Fatalf("gate off = %q", got)
	}
	if got := countDeployments(t, db); got != 0 {
		t.Fatalf("gate off wrote %d deployments", got)
	}
	if err := db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("require_deployment", true).Error; err != nil {
		t.Fatal(err)
	}

	// Existing deployment rows owned by another org or org 0 are ID_TAKEN.
	foreign := &model.DeviceDeployment{
		Id: "deploy-foreign", OrganizationId: orgB.Id, UuidHex: deployUuidHex(0x21),
		PkHex: deployPkHex(0x21), TokenId: tokenA.Id, ExpiresAt: now.Add(time.Hour).Unix(),
	}
	zero := &model.DeviceDeployment{
		Id: "deploy-zero", OrganizationId: 0, UuidHex: deployUuidHex(0x22),
		PkHex: deployPkHex(0x22), TokenId: tokenA.Id, ExpiresAt: now.Add(time.Hour).Unix(),
	}
	for _, row := range []*model.DeviceDeployment{foreign, zero} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if got := deploy("deploy-foreign", 0x21, 0x21, tokenA); got != DeviceDeployResultIDTaken {
		t.Fatalf("foreign deployment = %q", got)
	}
	if got := deploy("deploy-zero", 0x22, 0x22, tokenA); got != DeviceDeployResultIDTaken {
		t.Fatalf("org0 deployment = %q", got)
	}
	if saved := loadDeployment(t, db, "deploy-foreign"); saved.OrganizationId != orgB.Id ||
		saved.UuidHex != deployUuidHex(0x21) {
		t.Fatalf("foreign deployment changed: %+v", saved)
	}

	// Own org row: same live tuple OK, different ID_TAKEN, consumed/expired
	// replacement preserves the organization; a new row gets the token org.
	if got := deploy("deploy-foreign-own", 0x23, 0x23, tokenA); got != DeviceDeployResultOK {
		t.Fatalf("new own deployment = %q", got)
	}
	created := loadDeployment(t, db, "deploy-foreign-own")
	if created.OrganizationId != orgA.Id || created.TokenId != tokenA.Id {
		t.Fatalf("created deployment = %+v", created)
	}
	if got := deploy("deploy-foreign-own", 0x23, 0x23, tokenA); got != DeviceDeployResultOK {
		t.Fatalf("same live tuple = %q", got)
	}
	if got := deploy("deploy-foreign-own", 0x24, 0x24, tokenA); got != DeviceDeployResultIDTaken {
		t.Fatalf("different live tuple = %q", got)
	}
	if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", "deploy-foreign-own").
		Update("consumed_at", now.Unix()).Error; err != nil {
		t.Fatal(err)
	}
	if got := deploy("deploy-foreign-own", 0x25, 0x25, tokenA); got != DeviceDeployResultOK {
		t.Fatalf("replace consumed = %q", got)
	}
	replaced := loadDeployment(t, db, "deploy-foreign-own")
	if replaced.OrganizationId != orgA.Id || replaced.UuidHex != deployUuidHex(0x25) ||
		replaced.ConsumedAt != 0 {
		t.Fatalf("replaced deployment = %+v", replaced)
	}
	if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", "deploy-foreign-own").
		Update("expires_at", now.Unix()-1).Error; err != nil {
		t.Fatal(err)
	}
	if got := deploy("deploy-foreign-own", 0x26, 0x26, tokenA); got != DeviceDeployResultOK {
		t.Fatalf("replace expired = %q", got)
	}

	// In-flight token failure classes: revoked, expired, org mismatch and
	// foreign token rows fail closed with no write and a failure audit in the
	// known token organization.
	revoked := p6bSeedToken(t, db, orgA.Id, "revoked", 0)
	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", revoked.Id).
		Update("revoked_at", now.Unix()).Error; err != nil {
		t.Fatal(err)
	}
	expired := p6bSeedToken(t, db, orgA.Id, "expired", now.Unix()-1)
	mismatchRow := p6bSeedToken(t, db, orgB.Id, "mismatch", 0)
	mismatch := &model.DeviceApiToken{
		IdModel: model.IdModel{Id: mismatchRow.Id}, OrganizationId: orgA.Id,
	}
	disabledToken := p6bSeedToken(t, db, orgDisabled.Id, "disabled", 0)
	for _, tc := range []struct {
		name  string
		token *model.DeviceApiToken
	}{
		{"revoked", revoked}, {"expired", expired}, {"org mismatch", mismatch},
		{"disabled org", disabledToken},
	} {
		id := "token-fail-" + strings.ReplaceAll(tc.name, " ", "-")
		if got := deploy(id, 0x30, 0x30, tc.token); got != DeviceDeployResultServerError {
			t.Fatalf("%s token = %q, want SERVER_ERROR", tc.name, got)
		}
		if got := countDeployments(t, db); got != 3 {
			t.Fatalf("%s token wrote a deployment: %d", tc.name, got)
		}
		if entry := lastDeployAudit(); entry.OrganizationId != tc.token.OrganizationId {
			t.Fatalf("%s failure audit org = %d", tc.name, entry.OrganizationId)
		}
	}

	// The created deployment audit is attributed to the token organization and
	// carries no tuple material.
	for _, entry := range p6bDeployAudits(t, db, model.ServerAuditActionDeviceDeploy) {
		if strings.Contains(entry.Context, deployUuidHex(0x23)) || strings.Contains(entry.Context, deployPkHex(0x23)) {
			t.Fatalf("deploy audit leaked tuple material: %+v", entry)
		}
	}
}

func TestP6bDeployPolicyOrganization(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	db := env.db
	orgA := p6Org(t, db, "P6b Policy A", model.OrganizationStatusEnabled)
	orgB := p6Org(t, db, "P6b Policy B", model.OrganizationStatusEnabled)
	orgDisabled := p6Org(t, db, "P6b Policy Disabled", model.OrganizationStatusDisabled)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	tokenA := p6bSeedToken(t, db, orgA.Id, "policy-a", 0)
	tokenB := p6bSeedToken(t, db, orgB.Id, "policy-b", 0)
	disabledToken := p6bSeedToken(t, db, orgDisabled.Id, "policy-disabled", 0)
	revokedToken := p6bSeedToken(t, db, orgA.Id, "policy-revoked", 0)
	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", revokedToken.Id).
		Update("revoked_at", now.Unix()).Error; err != nil {
		t.Fatal(err)
	}
	expiredToken := p6bSeedToken(t, db, orgA.Id, "policy-expired", now.Unix()-1)

	seedDeployment := func(id string, seed byte, orgID, tokenID uint, expiresAt, consumedAt int64) {
		t.Helper()
		row := &model.DeviceDeployment{
			Id: id, OrganizationId: orgID, UuidHex: deployUuidHex(seed), PkHex: deployPkHex(seed),
			TokenId: tokenID, ExpiresAt: expiresAt, ConsumedAt: consumedAt,
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	consumeAudits := func() []model.ServerAudit {
		t.Helper()
		return p6bDeployAudits(t, db, model.ServerAuditActionDeviceDeployConsume)
	}

	// RequireDeployment off allows without any deployment/token read or write.
	if err := db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("require_deployment", false).Error; err != nil {
		t.Fatal(err)
	}
	if allow, err := DeployPolicyDecision(context.Background(), db, "missing", deployUuidHex(1), deployPkHex(1)); err != nil || !allow {
		t.Fatalf("auto mode = %v, %v", allow, err)
	}
	if err := db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("require_deployment", true).Error; err != nil {
		t.Fatal(err)
	}

	seedDeployment("policy-ok", 0x31, orgA.Id, tokenA.Id, now.Add(time.Hour).Unix(), 0)
	if allow, err := DeployPolicyDecision(context.Background(), db, "policy-ok", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || !allow {
		t.Fatalf("matching consume = %v, %v", allow, err)
	}
	if saved := loadDeployment(t, db, "policy-ok"); saved.ConsumedAt != now.Unix() {
		t.Fatalf("consumed_at = %d", saved.ConsumedAt)
	}
	if allow, err := DeployPolicyDecision(context.Background(), db, "policy-ok", deployUuidHex(0x31), deployPkHex(0x31)); err != nil || allow {
		t.Fatalf("second consume = %v, %v", allow, err)
	}
	consumes := consumeAudits()
	if len(consumes) != 1 || consumes[0].OrganizationId != orgA.Id ||
		!strings.Contains(consumes[0].Context, "token_id="+fmt.Sprint(tokenA.Id)) {
		t.Fatalf("consume audits = %+v", consumes)
	}

	denyCases := []struct {
		name     string
		id       string
		seed     byte
		orgID    uint
		tokenID  uint
		expires  int64
		consumed int64
		uuidHex  string
	}{
		{"disabled org", "deny-disabled", 0x32, orgDisabled.Id, disabledToken.Id, now.Add(time.Hour).Unix(), 0, deployUuidHex(0x32)},
		{"revoked token", "deny-revoked", 0x33, orgA.Id, revokedToken.Id, now.Add(time.Hour).Unix(), 0, deployUuidHex(0x33)},
		{"expired token", "deny-expired-token", 0x34, orgA.Id, expiredToken.Id, now.Add(time.Hour).Unix(), 0, deployUuidHex(0x34)},
		{"token org mismatch", "deny-mismatch", 0x35, orgA.Id, tokenB.Id, now.Add(time.Hour).Unix(), 0, deployUuidHex(0x35)},
		{"deployment org zero", "deny-org-zero", 0x36, 0, tokenA.Id, now.Add(time.Hour).Unix(), 0, deployUuidHex(0x36)},
		{"missing token", "deny-missing-token", 0x37, orgA.Id, 999999, now.Add(time.Hour).Unix(), 0, deployUuidHex(0x37)},
		{"expired deployment", "deny-expired-row", 0x38, orgA.Id, tokenA.Id, now.Unix() - 1, 0, deployUuidHex(0x38)},
		{"already consumed", "deny-consumed", 0x39, orgA.Id, tokenA.Id, now.Add(time.Hour).Unix(), now.Unix(), deployUuidHex(0x39)},
		{"tuple mismatch", "deny-tuple", 0x3a, orgA.Id, tokenA.Id, now.Add(time.Hour).Unix(), 0, deployUuidHex(0x3b)},
	}
	for _, tc := range denyCases {
		t.Run(tc.name, func(t *testing.T) {
			seedDeployment(tc.id, tc.seed, tc.orgID, tc.tokenID, tc.expires, tc.consumed)
			allow, err := DeployPolicyDecision(context.Background(), db, tc.id, tc.uuidHex, deployPkHex(tc.seed))
			if err != nil || allow {
				t.Fatalf("deny case = %v, %v", allow, err)
			}
			if saved := loadDeployment(t, db, tc.id); saved.ConsumedAt != tc.consumed {
				t.Fatalf("deny changed consumed_at: %+v", saved)
			}
		})
	}
	if rows := consumeAudits(); len(rows) != 1 {
		t.Fatalf("deny cases wrote consume audits: %+v", rows)
	}
	// Database failure is an error so HBBS answers ERROR (fail-closed).
	closedEnv := newP6bServiceEnv(t, true)
	sqlDB, err := closedEnv.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := DeployPolicyDecision(context.Background(), closedEnv.db, "any", deployUuidHex(1), deployPkHex(1)); err == nil {
		t.Fatal("closed database returned no error")
	}
}

func TestP6bDeviceCliOrganization(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	db := env.db
	orgA := p6Org(t, db, "P6b CLI A", model.OrganizationStatusEnabled)
	orgB := p6Org(t, db, "P6b CLI B", model.OrganizationStatusEnabled)
	orgDisabled := p6Org(t, db, "P6b CLI Disabled", model.OrganizationStatusDisabled)
	ownerA := p6bUserWithKey(t, db, "OwnerA", orgA.Id)
	ownerB := p6bUserWithKey(t, db, "OwnerB", orgB.Id)
	groupA := p6Group(t, db, "office", orgA.Id)
	p6Group(t, db, "office", orgB.Id)
	groupOnlyB := p6Group(t, db, "groupb", orgB.Id)
	dupA1 := p6Group(t, db, "dup", orgA.Id)
	dupA2 := p6Group(t, db, "dup", orgA.Id)
	tokenA := p6bSeedToken(t, db, orgA.Id, "cli-a", 0)
	tokenB := p6bSeedToken(t, db, orgB.Id, "cli-b", 0)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	peer := p6bCliPeer(t, db, lookup, "cli-peer-1", 0x41, 0)
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid,
		UserName:        cliString("ownera"),
		DeviceGroupName: cliString("office"),
		DeviceName:      cliString("front desk"),
		Note:            cliString("needs review"),
		DeviceUsername:  cliString("inventory-user"),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{
		"user_name: assigned", "device_group_name: assigned", "device_name: applied",
		"note: applied", "device_username: applied",
	})
	saved := loadPeer(t, db, peer.RowId)
	if saved.OrganizationId != orgA.Id || saved.UserId != ownerA.Id || saved.GroupId != groupA.Id ||
		saved.AssignmentState != model.PeerAssignmentStateVerified || saved.Alias != "front desk" ||
		saved.Note != "needs review" || saved.Username != "inventory-user" {
		t.Fatalf("CLI assignment = %+v, before %+v", saved, before)
	}
	if saved.Guid == nil || *saved.Guid != *before.Guid || saved.MatchState != before.MatchState ||
		saved.HbbsOnline != before.HbbsOnline || saved.LastHbbsSeen != before.LastHbbsSeen {
		t.Fatalf("CLI touched identity/projection columns: %+v", saved)
	}
	cliAudits := env.auditRows(orgA.Id, model.ServerAuditActionDeviceCli)
	if len(cliAudits) != 1 || cliAudits[0].Result != model.ServerAuditResultSuccess ||
		cliAudits[0].OrganizationId != orgA.Id ||
		cliAudits[0].Context != "token_id="+fmt.Sprint(tokenA.Id)+" cli_result=applied"+
			" applied=user_name applied=device_group_name applied=device_name applied=note applied=device_username" {
		t.Fatalf("CLI success audit = %+v", cliAudits)
	}
	for _, value := range []string{"ownera", "office", "front desk", "needs review"} {
		if strings.Contains(cliAudits[0].Context, value) {
			t.Fatalf("CLI audit carries %q: %q", value, cliAudits[0].Context)
		}
	}

	// Foreign user/group lookups fail inside the org; the whole request rolls
	// back with no partial field, including on an unclaimed peer.
	peer2 := p6bCliPeer(t, db, lookup, "cli-peer-2", 0x42, 0)
	before2 := loadPeer(t, db, peer2.RowId)
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: peer2.Id, Uuid: peer2.Uuid, UserName: cliString(ownerB.Username), Note: cliString("must not write"),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{"user_name: user not found", "note: aborted"})
	p6bPeerUnchanged(t, before2, loadPeer(t, db, peer2.RowId), "foreign user")
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: peer2.Id, Uuid: peer2.Uuid, DeviceGroupName: cliString(groupOnlyB.Name),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{"device_group_name: device group not found"})
	p6bPeerUnchanged(t, before2, loadPeer(t, db, peer2.RowId), "foreign group")
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: peer2.Id, Uuid: peer2.Uuid, DeviceGroupName: cliString("dup"), Note: cliString("abort"),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{
		"device_group_name: device group name is ambiguous", "note: aborted",
	})
	p6bPeerUnchanged(t, before2, loadPeer(t, db, peer2.RowId), "ambiguous group")
	_ = dupA1
	_ = dupA2

	// Peer org=0 with an existing owner in another org cannot be claimed;
	// a foreign-org peer is rejected; both leave the row unchanged.
	conflict := &model.Peer{
		Id: "cli-peer-conflict", Uuid: projectionBase64Uuid(0x43), Guid: strPtr(projectionGuid(0x43)),
		OrganizationId: 0, UserId: ownerB.Id, AssignmentState: model.PeerAssignmentStateVerified,
		MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, conflict)
	lookup.registrations[conflict.Id] = PeerRegistration{Guid: *conflict.Guid, Id: conflict.Id, Uuid: projectionHexUuid(0x43), Pk: p6Pk(0x43)}
	conflictBefore := loadPeer(t, db, conflict.RowId)
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: conflict.Id, Uuid: conflict.Uuid, Note: cliString("must not write"),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{"device: assignment failed", "note: aborted"})
	p6bPeerUnchanged(t, conflictBefore, loadPeer(t, db, conflict.RowId), "conflicting claim")
	foreignPeer := p6bCliPeer(t, db, lookup, "cli-peer-foreign", 0x44, orgB.Id)
	foreignBefore := loadPeer(t, db, foreignPeer.RowId)
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: foreignPeer.Id, Uuid: foreignPeer.Uuid, Note: cliString("must not write"),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{"device: assignment failed", "note: aborted"})
	p6bPeerUnchanged(t, foreignBefore, loadPeer(t, db, foreignPeer.RowId), "foreign peer")

	// Two organization tokens on one org=0 peer: the first claims it, the
	// second is rejected without changing the owner or organization.
	sharedPeer := p6bCliPeer(t, db, lookup, "cli-peer-shared", 0x45, 0)
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: sharedPeer.Id, Uuid: sharedPeer.Uuid, UserName: cliString(ownerA.Username),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{"user_name: assigned"})
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: sharedPeer.Id, Uuid: sharedPeer.Uuid, UserName: cliString(ownerB.Username),
	}, tokenB)
	assertDeviceCliLines(t, result, []string{"device: assignment failed", "user_name: aborted"})
	shared := loadPeer(t, db, sharedPeer.RowId)
	if shared.OrganizationId != orgA.Id || shared.UserId != ownerA.Id {
		t.Fatalf("second token changed shared peer: %+v", shared)
	}

	// In-flight token failure classes reject before any write and audit in
	// the known token organization.
	inactivePeer := p6bCliPeer(t, db, lookup, "cli-peer-inactive", 0x46, orgA.Id)
	inactiveBefore := loadPeer(t, db, inactivePeer.RowId)
	revoked := p6bSeedToken(t, db, orgA.Id, "cli-revoked", 0)
	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", revoked.Id).
		Update("revoked_at", time.Now().Unix()).Error; err != nil {
		t.Fatal(err)
	}
	expired := p6bSeedToken(t, db, orgA.Id, "cli-expired", time.Now().Add(-time.Hour).Unix())
	disabledToken := p6bSeedToken(t, db, orgDisabled.Id, "cli-disabled", 0)
	for _, tc := range []struct {
		name  string
		token *model.DeviceApiToken
	}{
		{"revoked", revoked}, {"expired", expired}, {"disabled org", disabledToken},
	} {
		result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
			Id: inactivePeer.Id, Uuid: inactivePeer.Uuid, Note: cliString("must not write"),
		}, tc.token)
		assertDeviceCliLines(t, result, []string{"device: assignment failed", "note: aborted"})
		p6bPeerUnchanged(t, inactiveBefore, loadPeer(t, db, inactivePeer.RowId), tc.name+" token")
		rows := env.auditRows(tc.token.OrganizationId, model.ServerAuditActionDeviceCli)
		if len(rows) == 0 {
			t.Fatalf("%s token wrote no rejection audit", tc.name)
		}
		last := rows[len(rows)-1]
		if last.Result != model.ServerAuditResultFailure || !strings.Contains(last.Context, "cause=token_inactive") ||
			!strings.Contains(last.Context, "token_id="+fmt.Sprint(tc.token.Id)) {
			t.Fatalf("%s token rejection audit = %+v", tc.name, last)
		}
	}
	// Org-0 token is rejected in-service before any HBBS lookup.
	lookupCalls := lookup.calls
	orgZeroToken := &model.DeviceApiToken{IdModel: model.IdModel{Id: 9001}}
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: inactivePeer.Id, Uuid: inactivePeer.Uuid, Note: cliString("must not write"),
	}, orgZeroToken)
	assertDeviceCliLines(t, result, []string{"device: assignment failed", "note: aborted"})
	if lookup.calls != lookupCalls {
		t.Fatalf("org-0 token performed %d HBBS lookups", lookup.calls-lookupCalls)
	}
	orgZeroAudits := env.auditRows(0, model.ServerAuditActionDeviceCli)
	if len(orgZeroAudits) == 0 || orgZeroAudits[len(orgZeroAudits)-1].OrganizationId != 0 ||
		!strings.Contains(orgZeroAudits[len(orgZeroAudits)-1].Context, "cause=token_inactive") {
		t.Fatalf("org-0 rejection audit = %+v", orgZeroAudits)
	}

	// Clearing owner and group preserves the organization.
	result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(""), DeviceGroupName: cliString(""),
	}, tokenA)
	assertDeviceCliLines(t, result, []string{"user_name: cleared", "device_group_name: cleared"})
	if saved := loadPeer(t, db, peer.RowId); saved.OrganizationId != orgA.Id || saved.UserId != 0 ||
		saved.GroupId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("clear result = %+v", saved)
	}
}

func TestP6bDeviceCliOrganizationLicenseGate(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	db := env.db
	org := p6Org(t, db, "P6b CLI Expired", model.OrganizationStatusEnabled)
	owner := p6bUserWithKey(t, db, "ExpiredOwner", org.Id)
	token := p6bSeedToken(t, db, org.Id, "cli-expired-org", 0)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	peer := p6bCliPeer(t, db, lookup, "cli-expired-peer", 0x51, org.Id)
	before := loadPeer(t, db, peer.RowId)
	now := time.Now().UTC()
	expires := now.Add(-LicenseGracePeriod - time.Hour)
	env.configureLicense(model.LicenseFeatureIDs(), nil, expires.Add(-24*time.Hour), expires)
	result := AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(owner.Username),
	}, token)
	assertDeviceCliLines(t, result, []string{"device: license expired", "user_name: aborted"})
	p6bPeerUnchanged(t, before, loadPeer(t, db, peer.RowId), "expired license CLI")
	rows := env.auditRows(org.Id, model.ServerAuditActionDeviceCli)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "cause=license_expired") {
		t.Fatalf("expired CLI audit = %+v", rows)
	}
}

func TestP6bDeviceCreateExpiredLicenseGate(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	db := env.db
	org := p6Org(t, db, "P6b Create Expired", model.OrganizationStatusEnabled)
	actor := p6User(t, db, "p6b-create-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	now := time.Now().UTC()
	expires := now.Add(-LicenseGracePeriod - time.Hour)
	env.configureLicense(model.LicenseFeatureIDs(), nil, expires.Add(-24*time.Hour), expires)
	if _, _, err := AllService.DeviceTokenService.CreateInScope(env.scope(org.Id), org.Id, "token", []string{model.DeviceTokenScopeDevicesRead}, 0, actor); !errors.Is(err, ErrOrgLicenseExpired) {
		t.Fatalf("token create error = %v, want ErrOrgLicenseExpired", err)
	}
	if err := AllService.GroupService.DeviceGroupCreateInScope(env.scope(org.Id), org.Id, &model.DeviceGroup{Name: "group"}, actor); !errors.Is(err, ErrOrgLicenseExpired) {
		t.Fatalf("device group create error = %v, want ErrOrgLicenseExpired", err)
	}
	if countAuditRows(t, db, &model.DeviceApiToken{}) != 0 ||
		orgUsersCountRows(t, db, &model.DeviceGroup{}, "organization_id = ?", org.Id) != 0 ||
		len(loadServerAuditRows(t, db)) != 0 {
		t.Fatal("expired license create wrote rows or audit")
	}
}

func TestP6bDeviceGroupUpdateOrganizationLock(t *testing.T) {
	env := newP6bServiceEnv(t, true)
	db := env.db
	orgA := p6Org(t, db, "P6b Update Org A", model.OrganizationStatusEnabled)
	orgDisabled := p6Org(t, db, "P6b Update Org Disabled", model.OrganizationStatusDisabled)
	actor := p6User(t, db, "p6b-update-org-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	own := &model.DeviceGroup{Name: "before", OrganizationId: orgA.Id}
	disabled := &model.DeviceGroup{Name: "disabled-before", OrganizationId: orgDisabled.Id}
	missingOrg := &model.DeviceGroup{Name: "missing-org-before", OrganizationId: 999999}
	for _, row := range []*model.DeviceGroup{own, disabled, missingOrg} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := AllService.GroupService.DeviceGroupUpdateInScope(env.scope(orgDisabled.Id),
		&model.DeviceGroup{IdModel: disabled.IdModel, Name: "disabled-after", OrganizationId: orgA.Id}, actor); !errors.Is(err, ErrOrganizationDisabled) {
		t.Fatalf("disabled org update error = %v, want ErrOrganizationDisabled", err)
	}
	var stored model.DeviceGroup
	if err := db.First(&stored, disabled.Id).Error; err != nil ||
		stored.Name != "disabled-before" || stored.OrganizationId != orgDisabled.Id {
		t.Fatalf("disabled org update changed row: %+v err=%v", stored, err)
	}
	if err := AllService.GroupService.DeviceGroupUpdateInScope(GlobalScope(),
		&model.DeviceGroup{IdModel: missingOrg.IdModel, Name: "missing-org-after"}, nil); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing org update error = %v, want gorm.ErrRecordNotFound", err)
	}
	var missingStored model.DeviceGroup
	if err := db.First(&missingStored, missingOrg.Id).Error; err != nil || missingStored.Name != "missing-org-before" {
		t.Fatalf("missing org update changed row: %+v err=%v", missingStored, err)
	}
	if err := AllService.GroupService.DeviceGroupUpdateInScope(env.scope(orgA.Id),
		&model.DeviceGroup{IdModel: own.IdModel, Name: "after", OrganizationId: orgDisabled.Id}, actor); err != nil {
		t.Fatalf("own-org update: %v", err)
	}
	var ownStored model.DeviceGroup
	if err := db.First(&ownStored, own.Id).Error; err != nil ||
		ownStored.Name != "after" || ownStored.OrganizationId != orgA.Id {
		t.Fatalf("own-org updated row = %+v err=%v", ownStored, err)
	}
}
