package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

// relayContextConfig is a complete set of protective starting values.
func relayContextConfig() config.LicenseRelay {
	return config.LicenseRelay{
		FreeChannels:      1,
		FreeBandwidthMbps: 5,
		ProBandwidthMbps:  32,
	}
}

// withRelayContextConfig installs the relay context config for one test
// without discarding the rest of the configuration (public keys, quotas).
func withRelayContextConfig(t *testing.T, relay config.LicenseRelay) {
	t.Helper()
	previous := Config
	if Config == nil {
		Config = &config.Config{}
	}
	previousRelay := Config.License.Relay
	Config.License.Relay = relay
	t.Cleanup(func() {
		if Config != nil {
			Config.License.Relay = previousRelay
		}
		Config = previous
	})
}

func TestRelayCommercialContextProfileOff(t *testing.T) {
	env := newQuotaTestEnv(t)
	withRelayContextConfig(t, relayContextConfig())
	if got := relayCommercialContext(context.Background(), env.svc, 7); got != (model.RelayCommercialContext{}) {
		t.Fatalf("profile off context = %+v, want empty", got)
	}
	if got := relayCommercialContext(context.Background(), nil, 7); got != (model.RelayCommercialContext{}) {
		t.Fatalf("nil service context = %+v, want empty", got)
	}
}

func TestRelayCommercialContextFree(t *testing.T) {
	env := newQuotaTestEnv(t)
	withRelayContextConfig(t, relayContextConfig())
	env.freeTier(t, nil)

	if got := relayCommercialContext(context.Background(), env.svc, 42); got != (model.RelayCommercialContext{
		Class:         model.RelayClassFree,
		Scope:         "user:42",
		Channels:      1,
		BandwidthKbps: 5120,
	}) {
		t.Fatalf("free user context = %+v", got)
	}
	// Anonymous: one global pool, so no scope and no channel cap from the
	// grant; only the Free per-pair bandwidth applies.
	if got := relayCommercialContext(context.Background(), env.svc, 0); got != (model.RelayCommercialContext{
		Class:         model.RelayClassFree,
		BandwidthKbps: 5120,
	}) {
		t.Fatalf("anonymous context = %+v", got)
	}
	// The explicit Free quota map wins over the relay default.
	env.freeTier(t, map[string]uint64{model.LicenseQuotaRelayChannels: 3})
	if got := relayCommercialContext(context.Background(), env.svc, 42); got.Channels != 3 {
		t.Fatalf("free-quotas relay_channels did not override the default: %+v", got)
	}
	// A zero cap is "no commercial cap", never zero allowed.
	env.freeTier(t, nil)
	withRelayContextConfig(t, config.LicenseRelay{})
	if got := relayCommercialContext(context.Background(), env.svc, 42); got != (model.RelayCommercialContext{
		Class: model.RelayClassFree,
		Scope: "user:42",
	}) {
		t.Fatalf("zero-cap free context = %+v", got)
	}
}

func TestRelayCommercialContextPro(t *testing.T) {
	env := newQuotaTestEnv(t)
	withRelayContextConfig(t, relayContextConfig())
	row := env.proLicense(
		t,
		[]string{model.LicenseFeatureConcurrentRelayLimit},
		map[string]uint64{model.LicenseQuotaRelayChannels: 10},
	)
	want := model.RelayCommercialContext{
		Class:         model.RelayClassPro,
		Scope:         "license:" + row.ArtifactHash[:16],
		Channels:      10,
		BandwidthKbps: 32768,
	}
	if got := relayCommercialContext(context.Background(), env.svc, 42); got != want {
		t.Fatalf("pro context = %+v, want %+v", got, want)
	}
	// Anonymous users are never the licensee: even with Pro active they share
	// the Free anonymous pool and get the Free per-pair bandwidth.
	if got := relayCommercialContext(context.Background(), env.svc, 0); got != (model.RelayCommercialContext{
		Class:         model.RelayClassFree,
		BandwidthKbps: 5120,
	}) {
		t.Fatalf("anonymous on a pro install = %+v", got)
	}

	// Without the concurrent-relay feature there is no channel cap.
	row = env.proLicense(t, nil, map[string]uint64{model.LicenseQuotaRelayChannels: 10})
	if got := relayCommercialContext(context.Background(), env.svc, 42); got.Channels != 0 || got.Class != model.RelayClassPro || got.Scope != "license:"+row.ArtifactHash[:16] {
		t.Fatalf("pro context without the feature = %+v", got)
	}

	// A feature with a zero/absent quota is an unset quota: no channel cap.
	lastRow := env.proLicense(t, []string{model.LicenseFeatureConcurrentRelayLimit}, map[string]uint64{model.LicenseQuotaRelayChannels: 0})
	if got := relayCommercialContext(context.Background(), env.svc, 42); got.Channels != 0 {
		t.Fatalf("zero relay_channels quota became a cap: %+v", got)
	}

	// Never Pro on doubt: a Pro entitlement without a usable license scope
	// falls back to the Free context - class free, Free caps - so the channel
	// cap stays enforced. It never keeps the Pro class or the Pro quota.
	if err := env.db.Model(&model.License{}).Where("id = ?", lastRow.Id).Update("artifact_hash", "").Error; err != nil {
		t.Fatal(err)
	}
	env.svc.invalidate()
	if got := relayCommercialContext(context.Background(), env.svc, 42); got != (model.RelayCommercialContext{
		Class:         model.RelayClassFree,
		Scope:         "user:42",
		Channels:      1,
		BandwidthKbps: 5120,
	}) {
		t.Fatalf("pro context without a scope = %+v, want the Free fallback", got)
	}
}

// TestFreeRelayChannelsPrecedence pins the Free channel cap resolution: the
// explicit Free quota map wins, the relay default applies when it is unset,
// and a Pro license's signed relay_channels quota is never read for a Free
// evaluation.
func TestFreeRelayChannelsPrecedence(t *testing.T) {
	env := newQuotaTestEnv(t)
	withRelayContextConfig(t, relayContextConfig())
	env.freeTier(t, nil)
	if got := freeRelayChannels(); got != 1 {
		t.Fatalf("free channels default = %d, want 1", got)
	}
	env.freeTier(t, map[string]uint64{model.LicenseQuotaRelayChannels: 0})
	if got := freeRelayChannels(); got != 1 {
		t.Fatalf("zero free quota = %d, want the relay default 1", got)
	}
	env.freeTier(t, map[string]uint64{model.LicenseQuotaRelayChannels: 3})
	if got := freeRelayChannels(); got != 3 {
		t.Fatalf("explicit free quota = %d, want 3", got)
	}
	// A Pro license's quota does not leak into the Free resolution.
	Config.License.FreeQuotas = nil
	env.proLicense(t, []string{model.LicenseFeatureConcurrentRelayLimit}, map[string]uint64{model.LicenseQuotaRelayChannels: 10})
	if got := freeRelayChannels(); got != 1 {
		t.Fatalf("pro quota leaked into free channels = %d, want 1", got)
	}
}

func TestRelayScopeIsBounded(t *testing.T) {
	env := newLicenseTestEnv(t)
	if got := env.svc.RelayScope(); got != "" {
		t.Fatalf("scope without a license = %q", got)
	}
	row := env.importValid(t, env.validPayload())
	scope := env.svc.RelayScope()
	if scope != "license:"+row.ArtifactHash[:16] {
		t.Fatalf("scope = %q", scope)
	}
	if !validRelayScope(scope) {
		t.Fatalf("scope %q does not fit the wire grammar", scope)
	}
}

// TestPolicyHandlerRelayContext proves the internal-channel entry point: the
// context is attached only to an allowed RELAY answer, and a profile-off or
// denied answer stays byte-compatible.
func TestPolicyHandlerRelayContext(t *testing.T) {
	db := newAdmissionTestDB(t)
	withRelayContextConfig(t, relayContextConfig())
	if err := db.AutoMigrate(&model.License{}, &model.LicenseActivation{}); err != nil {
		t.Fatalf("migrate license tables: %v", err)
	}
	svc := &LicenseService{}
	previousServices := AllService
	AllService = &Service{LicenseService: svc}
	t.Cleanup(func() { AllService = previousServices })

	unassignedGuid := projectionGuid(0x91)
	mustCreateAccessPeer(t, db, unassignedGuid, nil)
	if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
		t.Fatal(err)
	}
	owner := mustCreateAccessUser(t, db, "relay-owner", accessGroupA, model.COMMON_STATUS_ENABLE)
	ownedGuid := projectionGuid(0x92)
	mustCreateAccessPeer(t, db, ownedGuid, func(peer *model.Peer) {
		peer.UserId = owner.Id
		peer.AssignmentState = model.PeerAssignmentStateVerified
	})
	mustCreateSession(t, db, owner.Id, "relay-owner-token", futureUnix())

	// Profile off: exactly the ACL answer.
	answer, err := (&PolicyHandler{}).Admission(context.Background(), unassignedGuid, 0, model.AccessRouteRelay, "", "")
	if err != nil || !answer.Allow || answer.RelayCommercialContext != (model.RelayCommercialContext{}) {
		t.Fatalf("profile off answer = %+v, err %v", answer, err)
	}

	// Profile on without a license: anonymous Free context.
	if err := db.Create(&model.LicenseActivation{Profile: model.LicenseProfileSelfHosted}).Error; err != nil {
		t.Fatal(err)
	}
	svc.invalidate()
	answer, err = (&PolicyHandler{}).Admission(context.Background(), unassignedGuid, 0, model.AccessRouteRelay, "", "")
	if err != nil || !answer.Allow {
		t.Fatalf("free relay answer = %+v, err %v", answer, err)
	}
	if answer.RelayCommercialContext != (model.RelayCommercialContext{
		Class:         model.RelayClassFree,
		BandwidthKbps: 5120,
	}) {
		t.Fatalf("anonymous free context = %+v", answer.RelayCommercialContext)
	}

	// The non-relay route never carries commercial context.
	answer, err = (&PolicyHandler{}).Admission(context.Background(), unassignedGuid, 0, model.AccessRoutePunch, "", "")
	if err != nil || !answer.Allow || answer.RelayCommercialContext != (model.RelayCommercialContext{}) {
		t.Fatalf("punch answer = %+v, err %v", answer, err)
	}

	// A denied relay decision carries none either.
	answer, err = (&PolicyHandler{}).Admission(context.Background(), ownedGuid, 0, model.AccessRouteRelay, "", "")
	if err != nil || answer.Allow || answer.RelayCommercialContext != (model.RelayCommercialContext{}) {
		t.Fatalf("denied relay answer = %+v, err %v", answer, err)
	}

	// Pro with a valid license and an authenticated owner session.
	features, _ := json.Marshal([]string{model.LicenseFeatureConcurrentRelayLimit})
	quotas, _ := json.Marshal(map[string]uint64{model.LicenseQuotaRelayChannels: 10})
	now := time.Now().Unix()
	licenseRow := model.License{
		ScopeType:    model.LicenseScopeSelfHosted,
		Features:     string(features),
		Quotas:       string(quotas),
		State:        model.LicenseStateValid,
		IssuedAt:     now - 3600,
		NotBefore:    now - 3600,
		ExpiresAt:    now + 3600,
		ArtifactHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	if err := db.Create(&licenseRow).Error; err != nil {
		t.Fatal(err)
	}
	svc.invalidate()
	answer, err = (&PolicyHandler{}).Admission(context.Background(), ownedGuid, owner.Id, model.AccessRouteRelay, "relay-owner-token", "")
	if err != nil || !answer.Allow {
		t.Fatalf("pro relay answer = %+v, err %v", answer, err)
	}
	if answer.RelayCommercialContext != (model.RelayCommercialContext{
		Class:         model.RelayClassPro,
		Scope:         "license:0123456789abcdef",
		Channels:      10,
		BandwidthKbps: 32768,
	}) {
		t.Fatalf("pro context = %+v", answer.RelayCommercialContext)
	}

	// Anonymous stays in the Free pool even while Pro is active.
	answer, err = (&PolicyHandler{}).Admission(context.Background(), unassignedGuid, 0, model.AccessRouteRelay, "", "")
	if err != nil || !answer.Allow {
		t.Fatalf("anonymous relay answer = %+v, err %v", answer, err)
	}
	if answer.RelayCommercialContext != (model.RelayCommercialContext{
		Class:         model.RelayClassFree,
		BandwidthKbps: 5120,
	}) {
		t.Fatalf("anonymous context on a pro install = %+v", answer.RelayCommercialContext)
	}
}
