package service

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// switchTestKey returns a deterministic Ed25519 key pair for one seed byte.
func switchTestKey(seed byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	private := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	return private.Public().(ed25519.PublicKey), private
}

type switchGrantFixture struct {
	id         string
	guid       string
	switchCode string
	verifier   string
	timestamp  string
	signature  string
	now        time.Time
	lookup     *fakePeerClaimLookup
}

// newSwitchGrantFixture builds one valid registration: a matched HBBS
// registration whose public key signs the pinned message.
func newSwitchGrantFixture(t *testing.T) *switchGrantFixture {
	t.Helper()
	public, private := switchTestKey(7)
	guid := projectionGuid(0x61)
	id := "123456789"
	switchCode := "c3dpdGNoLWNvZGU="
	verifier := switchCodeVerifier(switchCode)
	now := time.Unix(1_700_000_000, 0)
	timestamp := "1700000000"
	signature := ed25519.Sign(
		private,
		[]byte(switchGrantSignedPrefix+id+"\x00"+verifier+"\x00"+timestamp),
	)
	registration := PeerRegistration{
		Guid: guid, Id: id, Pk: hex.EncodeToString(public),
	}
	return &switchGrantFixture{
		id:         id,
		guid:       guid,
		switchCode: switchCode,
		verifier:   verifier,
		timestamp:  timestamp,
		signature:  base64.StdEncoding.EncodeToString(signature),
		now:        now,
		lookup: &fakePeerClaimLookup{
			registrations: map[string]PeerRegistration{id: registration},
		},
	}
}

// useSwitchGrantState installs the fixture's clock and lookup plus a fresh
// store for one test.
func useSwitchGrantState(t *testing.T, now time.Time, lookup PeerClaimLookup) *switchGrantCache {
	t.Helper()
	store := newSwitchGrantCache(switchGrantStoreCapacity, switchGrantLifetime)
	previousNow, previousLookup, previousStore := switchNow, switchLookup, switchGrants
	switchNow = func() time.Time { return now }
	switchLookup = func() PeerClaimLookup { return lookup }
	switchGrants = store
	t.Cleanup(func() { switchNow, switchLookup, switchGrants = previousNow, previousLookup, previousStore })
	return store
}

func TestRegisterSwitchGrantAcceptsAndStoresTheVerifier(t *testing.T) {
	f := newSwitchGrantFixture(t)
	store := useSwitchGrantState(t, f.now, f.lookup)

	result := RegisterSwitchGrant(f.id, f.verifier, f.timestamp, f.signature)
	if !result.Accepted || result.ServerTime != nil {
		t.Fatalf("result = %+v, want accepted without server time", result)
	}
	guid, ok := store.lookup(f.verifier, f.now)
	if !ok || guid != f.guid {
		t.Fatalf("stored grant = %q/%v, want %q", guid, ok, f.guid)
	}
	// The verifier admitted for the presented switch code is the stored key.
	if _, ok := store.lookup(switchCodeVerifier(f.switchCode), f.now); !ok {
		t.Fatal("the presented switch code does not resolve to the stored verifier")
	}
}

func TestRegisterSwitchGrantRejectsInvalidRegistrations(t *testing.T) {
	f := newSwitchGrantFixture(t)
	public, fixturePrivate := switchTestKey(7)
	_, otherPrivate := switchTestKey(9)
	otherSignature := base64.StdEncoding.EncodeToString(ed25519.Sign(
		otherPrivate,
		[]byte(switchGrantSignedPrefix+f.id+"\x00"+f.verifier+"\x00"+f.timestamp),
	))
	tamperedTimestamp := "1700000001"
	// A second registration that exists and carries the same usable key, so a
	// rejection cannot be explained by an unknown id or an unusable key.
	otherId := "123456788"
	bothIds := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		f.id:    {Guid: f.guid, Id: f.id, Pk: hex.EncodeToString(public)},
		otherId: {Guid: projectionGuid(0x67), Id: otherId, Pk: hex.EncodeToString(public)},
	}}
	// A well-formed verifier of the right size that differs from the signed one.
	tamperedVerifier := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x5a}, switchGrantVerifierBytes))
	noKey := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		f.id: {Guid: f.guid, Id: f.id, Pk: "zz"},
	}}
	badLookup := &fakePeerClaimLookup{err: errors.New("connect: connection refused")}
	shortVerifier := base64.StdEncoding.EncodeToString(make([]byte, 31))
	unpaddedVerifier := strings.TrimRight(f.verifier, "=")
	shortSignature := base64.StdEncoding.EncodeToString(make([]byte, 63))

	cases := []struct {
		name      string
		id        string
		verifier  string
		timestamp string
		signature string
		lookup    PeerClaimLookup
	}{
		{name: "wrong key", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: f.timestamp, signature: otherSignature},
		{name: "tampered timestamp", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: tamperedTimestamp, signature: f.signature},
		{name: "tampered verifier", lookup: f.lookup, id: f.id, verifier: tamperedVerifier, timestamp: f.timestamp, signature: f.signature},
		{name: "tampered id", lookup: f.lookup, id: f.id + "1", verifier: f.verifier, timestamp: f.timestamp, signature: f.signature},
		{name: "tampered id with an existing registration", lookup: bothIds, id: otherId, verifier: f.verifier, timestamp: f.timestamp, signature: f.signature},
		{name: "empty id", lookup: f.lookup, id: "", verifier: f.verifier, timestamp: f.timestamp, signature: f.signature},
		{name: "bad id characters", lookup: f.lookup, id: "a/b", verifier: f.verifier, timestamp: f.timestamp, signature: f.signature},
		{name: "unknown id", lookup: &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}, id: f.id, verifier: f.verifier, timestamp: f.timestamp, signature: f.signature},
		{name: "lookup unavailable", lookup: badLookup, id: f.id, verifier: f.verifier, timestamp: f.timestamp, signature: f.signature},
		{name: "no public key", lookup: noKey, id: f.id, verifier: f.verifier, timestamp: f.timestamp, signature: f.signature},
		{name: "empty verifier", lookup: f.lookup, id: f.id, verifier: "", timestamp: f.timestamp, signature: f.signature},
		{name: "short verifier", lookup: f.lookup, id: f.id, verifier: shortVerifier, timestamp: f.timestamp, signature: f.signature},
		{name: "unpadded verifier", lookup: f.lookup, id: f.id, verifier: unpaddedVerifier, timestamp: f.timestamp, signature: f.signature},
		{name: "non-base64 verifier", lookup: f.lookup, id: f.id, verifier: f.verifier[:4] + "!" + f.verifier[5:], timestamp: f.timestamp, signature: f.signature},
		{name: "newline verifier", lookup: f.lookup, id: f.id, verifier: f.verifier + "\n", timestamp: f.timestamp, signature: f.signature},
		{name: "short signature", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: f.timestamp, signature: shortSignature},
		{name: "bad signature characters", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: f.timestamp, signature: f.signature[:4] + "-" + f.signature[5:]},
		{name: "empty timestamp", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: "", signature: f.signature},
		{name: "signed timestamp", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: "+1700000000", signature: f.signature},
		{name: "non-decimal timestamp", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: "17e8", signature: f.signature},
		{name: "overlong timestamp", lookup: f.lookup, id: f.id, verifier: f.verifier, timestamp: strings.Repeat("9", maxSwitchGrantTimestampDigits+1), signature: f.signature},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := useSwitchGrantState(t, f.now, tc.lookup)
			result := RegisterSwitchGrant(tc.id, tc.verifier, tc.timestamp, tc.signature)
			if result.Accepted || result.ServerTime != nil {
				t.Fatalf("result = %+v, want a plain rejection", result)
			}
			if store.size() != 0 {
				t.Fatal("a rejected registration was stored")
			}
		})
	}

	// Control for the tampered-id case: the other registration is usable and
	// the same key signs, so only the id inside the signed message explains the
	// rejection above.
	useSwitchGrantState(t, f.now, bothIds)
	control := ed25519.Sign(fixturePrivate, []byte(switchGrantSignedPrefix+otherId+"\x00"+f.verifier+"\x00"+f.timestamp))
	if result := RegisterSwitchGrant(otherId, f.verifier, f.timestamp, base64.StdEncoding.EncodeToString(control)); !result.Accepted {
		t.Fatalf("control registration = %+v, want accepted", result)
	}
}

func TestRegisterSwitchGrantStaleTimestampReturnsServerTime(t *testing.T) {
	f := newSwitchGrantFixture(t)
	for _, now := range []time.Time{
		time.Unix(1_700_000_000+switchGrantClockSkewSeconds+1, 0),
		time.Unix(1_700_000_000-switchGrantClockSkewSeconds-1, 0),
	} {
		store := useSwitchGrantState(t, now, f.lookup)
		result := RegisterSwitchGrant(f.id, f.verifier, f.timestamp, f.signature)
		if result.Accepted {
			t.Fatal("a stale registration was accepted")
		}
		if result.ServerTime == nil || *result.ServerTime != now.Unix() {
			t.Fatalf("server time = %v, want %d", result.ServerTime, now.Unix())
		}
		if store.size() != 0 {
			t.Fatal("a stale registration was stored")
		}
	}
	// Exactly on the boundary is still accepted.
	useSwitchGrantState(t, time.Unix(1_700_000_000+switchGrantClockSkewSeconds, 0), f.lookup)
	if result := RegisterSwitchGrant(f.id, f.verifier, f.timestamp, f.signature); !result.Accepted {
		t.Fatalf("boundary registration = %+v, want accepted", result)
	}
}

func TestSwitchGrantStoreExpiryAndCap(t *testing.T) {
	start := time.Unix(1_000, 0)
	store := newSwitchGrantCache(2, 10*time.Minute)
	store.register("a", "ga", start)
	store.register("b", "gb", start.Add(time.Minute))
	if got, ok := store.lookup("a", start.Add(9*time.Minute)); !ok || got != "ga" {
		t.Fatalf("live grant = %q/%v", got, ok)
	}
	// Expired entries are purged on access, not only on insert.
	if _, ok := store.lookup("a", start.Add(10*time.Minute)); ok {
		t.Fatal("expired grant still matched")
	}
	if store.size() != 1 {
		t.Fatalf("store size = %d, want the expired entry purged", store.size())
	}

	// The cap holds and the entry closest to expiry is evicted.
	store = newSwitchGrantCache(2, 10*time.Minute)
	store.register("a", "ga", start)
	store.register("b", "gb", start.Add(time.Minute))
	store.register("c", "gc", start.Add(2*time.Minute))
	if store.size() != 2 {
		t.Fatalf("store size = %d, want the cap 2", store.size())
	}
	if _, ok := store.lookup("a", start.Add(3*time.Minute)); ok {
		t.Fatal("the soonest-expiring entry was not evicted")
	}
	for key, guid := range map[string]string{"b": "gb", "c": "gc"} {
		if got, ok := store.lookup(key, start.Add(3*time.Minute)); !ok || got != guid {
			t.Fatalf("%s = %q/%v, want %q", key, got, ok, guid)
		}
	}

	// Re-registering the same verifier refreshes instead of duplicating.
	store.register("b", "gb", start.Add(3*time.Minute))
	if store.size() != 2 {
		t.Fatalf("store size = %d, want 2 after refresh", store.size())
	}
	if _, ok := store.lookup("b", start.Add(12*time.Minute)); !ok {
		t.Fatal("refreshed grant expired")
	}
}

// newSwitchAdmissionDB provides the ACL tables with one enabled, matched
// device that carries a device group (so an anonymous subject is a pure
// permission denial) and no owner.
func newSwitchAdmissionDB(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	db := newAdmissionTestDB(t)
	guid := projectionGuid(0x62)
	mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
		peer.GroupId = accessDeviceGroup
	})
	return db, guid
}

func TestSwitchGrantMatchesAtAdmission(t *testing.T) {
	f := newSwitchGrantFixture(t)
	store := useSwitchGrantState(t, f.now, f.lookup)
	db, guid := newSwitchAdmissionDB(t)

	// Bypass off: a live switch grant changes nothing.
	decision, err := DecideRegistrationAccess(db, guid, 0, true, model.AccessRoutePunch, f.switchCode)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if decision.Allow || decision.Reason != model.AccessReasonNoGrant {
		t.Fatalf("decision = %+v, want no_grant with bypass off", decision)
	}

	// A matching code that was never registered is not authorized.
	store.register(switchCodeVerifier("other-code"), f.guid, f.now)
	decision, err = DecideRegistrationAccess(db, guid, 0, true, model.AccessRoutePunch, f.switchCode)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if decision.Allow || decision.Reason != model.AccessReasonNoGrant {
		t.Fatalf("decision = %+v, want no_grant for a mismatching code", decision)
	}

	// Live match with bypass enabled converts the pure permission denial.
	store.register(switchCodeVerifier(f.switchCode), f.guid, f.now)
	if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, SwitchBypass: true}).Error; err != nil {
		t.Fatalf("create policy: %v", err)
	}
	decision, err = DecideRegistrationAccess(db, guid, 0, true, model.AccessRoutePunch, f.switchCode)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if !decision.Allow || decision.Reason != model.AccessReasonSwitchBypass {
		t.Fatalf("decision = %+v, want switch_bypass", decision)
	}

	// The same grant is no longer live after its lifetime.
	switchNow = func() time.Time { return f.now.Add(switchGrantLifetime) }
	decision, err = DecideRegistrationAccess(db, guid, 0, true, model.AccessRoutePunch, f.switchCode)
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if decision.Allow || decision.Reason != model.AccessReasonNoGrant {
		t.Fatalf("decision = %+v, want no_grant after expiry", decision)
	}
}

func TestSwitchBypassConvertsOnlyPurePermissionDenials(t *testing.T) {
	assignedOwner := uint(1)
	enabledPeer := model.AccessTarget{Matched: true}
	cases := []struct {
		name    string
		subject model.AccessSubject
		target  model.AccessTarget
		rules   model.AccessRules
		want    model.AccessReason
	}{
		{
			name:    "no grant",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  model.AccessTarget{Matched: true, AssignedGroupId: 5},
			want:    model.AccessReasonSwitchBypass,
		},
		{
			name:    "anonymous assigned",
			subject: model.AccessSubject{Anonymous: true, SwitchAuthorized: true},
			target:  model.AccessTarget{Matched: true, AssignedUserId: assignedOwner, AssignmentState: model.PeerAssignmentStateVerified},
			want:    model.AccessReasonSwitchBypass,
		},
		{
			name:    "unassigned login required",
			subject: model.AccessSubject{Anonymous: true, SwitchAuthorized: true},
			target:  enabledPeer,
			rules:   model.AccessRules{Unassigned: model.AccessUnassignedLoggedIn},
			want:    model.AccessReasonSwitchBypass,
		},
		{
			name:    "unassigned admin required",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  enabledPeer,
			rules:   model.AccessRules{Unassigned: model.AccessUnassignedAdminOnly},
			want:    model.AccessReasonSwitchBypass,
		},
		{
			name:    "target invalid",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  model.AccessTarget{},
			want:    model.AccessReasonTargetInvalid,
		},
		{
			name:    "target disabled",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  model.AccessTarget{Matched: true, Disabled: true},
			want:    model.AccessReasonTargetDisabled,
		},
		{
			name:    "assigned user unverified",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  model.AccessTarget{Matched: true, AssignedUserId: assignedOwner, AssignmentState: model.PeerAssignmentStateUnverified},
			want:    model.AccessReasonAssignedUserUnverified,
		},
		{
			name:    "assignment invalid",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  model.AccessTarget{Matched: true, AssignmentState: model.PeerAssignmentStateVerified},
			want:    model.AccessReasonAssignmentInvalid,
		},
		{
			name:    "assigned user blocked",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  model.AccessTarget{Matched: true, AssignedUserId: assignedOwner, AssignmentState: model.PeerAssignmentStateVerified, AssignedUserBlocked: true},
			want:    model.AccessReasonAssignedUserBlocked,
		},
		{
			name:    "uninitialized policy is not a permission denial",
			subject: model.AccessSubject{SwitchAuthorized: true},
			target:  enabledPeer,
			want:    model.AccessReasonUnassignedPolicyUninitialized,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rules := tc.rules
			rules.SwitchBypass = true
			decision := model.EvaluateAccess(tc.subject, tc.target, rules)
			if tc.want == model.AccessReasonSwitchBypass {
				if !decision.Allow || decision.Reason != tc.want {
					t.Fatalf("decision = %+v, want switch_bypass", decision)
				}
			} else if decision.Allow || decision.Reason != tc.want {
				t.Fatalf("decision = %+v, want the preserved denial %s", decision, tc.want)
			}

			// Without the bypass flag every decision is the plain matrix result.
			rules.SwitchBypass = false
			plain := model.EvaluateAccess(tc.subject, tc.target, rules)
			if tc.want != model.AccessReasonSwitchBypass {
				if plain != decision {
					t.Fatalf("bypass off changed the decision: %+v -> %+v", plain, decision)
				}
				return
			}
			if plain.Allow {
				t.Fatalf("bypass off still allowed: %+v", plain)
			}
		})
	}
}

// TestSwitchBypassNeverOverridesServiceDenials proves the service-level
// validity reasons are returned before the evaluator, so a live grant plus
// bypass cannot convert them.
func TestSwitchBypassNeverOverridesServiceDenials(t *testing.T) {
	f := newSwitchGrantFixture(t)
	store := useSwitchGrantState(t, f.now, f.lookup)
	store.register(switchCodeVerifier(f.switchCode), f.guid, f.now)
	db := newAdmissionTestDB(t)
	if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, SwitchBypass: true, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
		t.Fatalf("create policy: %v", err)
	}

	type denialCase struct {
		name   string
		guid   string
		reason model.AccessReason
	}
	cases := []denialCase{
		{name: "registration missing", guid: projectionGuid(0x63), reason: model.AccessReasonRegistrationMissing},
	}
	// A quarantined registration keeps its own reason.
	quarantined := projectionGuid(0x64)
	mustCreateAccessPeer(t, db, quarantined, func(peer *model.Peer) {
		peer.MatchState = model.PeerMatchStateQuarantined
	})
	cases = append(cases, denialCase{name: "registration quarantined", guid: quarantined, reason: model.AccessReasonRegistrationQuarantined})
	// Unknown HBBS status is a validity denial too.
	unknown := projectionGuid(0x65)
	mustCreateAccessPeer(t, db, unknown, func(peer *model.Peer) {
		peer.HbbsStatus = nil
		peer.HbbsStatusAt = 0
	})
	cases = append(cases, denialCase{name: "target status unknown", guid: unknown, reason: model.AccessReasonTargetStatusUnknown})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision, err := DecideRegistrationAccess(db, tc.guid, 0, true, model.AccessRoutePunch, f.switchCode)
			if err != nil {
				t.Fatalf("decide: %v", err)
			}
			if decision.Allow || decision.Reason != tc.reason {
				t.Fatalf("decision = %+v, want the preserved denial %s", decision, tc.reason)
			}
		})
	}

	// session_invalid is decided before any switch lookup.
	decision, err := decideAdmission(t.Context(), db, projectionGuid(0x66), 0, model.AccessRoutePunch, "foreign-token", f.switchCode)
	if err != nil {
		t.Fatalf("decide admission: %v", err)
	}
	if decision.Allow || decision.Reason != model.AccessReasonSessionInvalid {
		t.Fatalf("decision = %+v, want session_invalid", decision)
	}
}
