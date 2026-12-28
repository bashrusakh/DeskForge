package service

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
)

func newShareTargetFixture(t *testing.T) (*orgScopeFixture, *model.User, *model.User, *fakeMustLogin) {
	t.Helper()
	f := newOrgScopeFixture(t, true)
	reader := &fakeMustLogin{}
	AllService.AccessService.MustLogin = reader
	ownerA := f.createUser("share-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("share-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	return f, ownerA, ownerB, reader
}

func (f *orgScopeFixture) createSharePeer(id string, seed uint64, mutate func(*model.Peer)) *model.Peer {
	f.t.Helper()
	guid := fmt.Sprintf("%032x", 0x8200+seed)
	return f.createPeer(id, func(p *model.Peer) {
		p.Guid = &guid
		if mutate != nil {
			mutate(p)
		}
	})
}

func setShareAccessPolicy(t *testing.T, db *gorm.DB, mode *string) {
	t.Helper()
	if err := db.Where("id = ?", model.AccessPolicyID).Delete(&model.AccessPolicy{}).Error; err != nil {
		t.Fatal(err)
	}
	if mode == nil {
		return
	}
	if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: *mode}).Error; err != nil {
		t.Fatal(err)
	}
}

func resolveShare(t *testing.T, token string) (*model.ShareRecord, Scope, error) {
	t.Helper()
	return AllService.AddressBookService.ResolveSharedPeerForExchange(token)
}

func createShare(t *testing.T, userID uint, peerID string) (*model.ShareRecord, error) {
	t.Helper()
	record := &model.ShareRecord{UserId: userID, PeerId: peerID, Password: "pw", Expire: 0}
	return record, AllService.AddressBookService.ShareByWebClient(record)
}

func TestShareTargetManagedSameOrganizationAndOrdinaryACL(t *testing.T) {
	f, ownerA, _, _ := newShareTargetFixture(t)
	subject := f.createUser("share-subject", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerPeer := f.createSharePeer("share-managed-owner", 1, func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	groupPeer := f.createSharePeer("share-managed-group", 2, func(p *model.Peer) {
		p.GroupId = f.dgA.Id
	})
	for _, peer := range []*model.Peer{ownerPeer, groupPeer} {
		record, err := createShare(t, ownerA.Id, peer.Id)
		if err != nil || record.ShareToken == "" {
			t.Fatalf("managed share %s creation = %q err=%v", peer.Id, record.ShareToken, err)
		}
		got, scope := AllService.AddressBookService.SharedPeerScope(record.ShareToken)
		if got == nil || got.Id != record.Id || scope.Global || scope.OrgId != f.orgA.Id {
			t.Fatalf("managed share %s resolve = %+v scope=%+v", peer.Id, got, scope)
		}
	}
	mustCreateSession(t, f.db, ownerA.Id, "share-owner-session", futureUnix())
	mustCreateSession(t, f.db, subject.Id, "share-subject-session", futureUnix())
	decide := func(operatorID uint, token, guid string) model.AccessDecision {
		t.Helper()
		decision, err := AllService.AccessService.DecideAdmission(guid, operatorID, model.AccessRoutePunch, token, "")
		if err != nil {
			t.Fatalf("DecideAdmission: %v", err)
		}
		return decision
	}
	if d := decide(ownerA.Id, "share-owner-session", *ownerPeer.Guid); !d.Allow || d.Reason != model.AccessReasonOwnDevice {
		t.Fatalf("owner ACL = %+v, want own_device", d)
	}
	if d := decide(subject.Id, "share-subject-session", *ownerPeer.Guid); d.Allow || d.Reason != model.AccessReasonNoGrant {
		t.Fatalf("unauthorized guest ACL = %+v, want no_grant", d)
	}
	for _, guid := range []string{*ownerPeer.Guid, *groupPeer.Guid} {
		if d := decide(0, "", guid); d.Allow || d.Reason != model.AccessReasonOrganizationDenied {
			t.Fatalf("anonymous guest ACL = %+v, want organization_denied", d)
		}
	}
}

func TestShareTargetUnassignedPolicyAndLiveMustLogin(t *testing.T) {
	f, ownerA, _, reader := newShareTargetFixture(t)
	peer := f.createSharePeer("share-unassigned", 10, nil)
	anyMode := model.AccessUnassignedAny
	setShareAccessPolicy(t, f.db, &anyMode)
	record, err := createShare(t, ownerA.Id, peer.Id)
	if err != nil || record.ShareToken == "" {
		t.Fatalf("unassigned share creation = %q err=%v", record.ShareToken, err)
	}
	if got, scope := AllService.AddressBookService.SharedPeerScope(record.ShareToken); got == nil || scope.OrgId != f.orgA.Id {
		t.Fatalf("unassigned share resolve = %+v scope=%+v", got, scope)
	}
	if d, err := AllService.AccessService.DecideAdmission(*peer.Guid, 0, model.AccessRoutePunch, "", ""); err != nil ||
		!d.Allow || d.Reason != model.AccessReasonUnassignedAny {
		t.Fatalf("unassigned ACL = %+v err=%v, want unassigned_any", d, err)
	}
	deniedModes := []*string{strPtr(""), strPtr("unknown"), strPtr(model.AccessUnassignedLoggedIn), strPtr(model.AccessUnassignedAdminOnly), nil}
	for _, mode := range deniedModes {
		setShareAccessPolicy(t, f.db, mode)
		if got, _, err := resolveShare(t, record.ShareToken); got != nil || !errors.Is(err, ErrShareTargetUnavailable) {
			t.Fatalf("mode %v existing share resolve = %+v err=%v, want ErrShareTargetUnavailable", mode, got, err)
		}
		next, err := createShare(t, ownerA.Id, peer.Id)
		if !errors.Is(err, ErrShareTargetUnavailable) || next.ShareToken != "" {
			t.Fatalf("mode %v share creation = %q err=%v, want ErrShareTargetUnavailable", mode, next.ShareToken, err)
		}
	}
	setShareAccessPolicy(t, f.db, &anyMode)
	reader.value = true
	if got, _, err := resolveShare(t, record.ShareToken); got != nil || !errors.Is(err, ErrShareTargetUnavailable) {
		t.Fatalf("MUST_LOGIN true resolve = %+v err=%v, want ErrShareTargetUnavailable", got, err)
	}
	if next, err := createShare(t, ownerA.Id, peer.Id); !errors.Is(err, ErrShareTargetUnavailable) || next.ShareToken != "" {
		t.Fatalf("MUST_LOGIN true creation = %q err=%v, want ErrShareTargetUnavailable", next.ShareToken, err)
	}
	reader.value, reader.err = false, errors.New("hbbs unreachable")
	if got, _, err := resolveShare(t, record.ShareToken); got != nil || !errors.Is(err, ErrShareTargetLookupFailed) {
		t.Fatalf("MUST_LOGIN failure resolve = %+v err=%v, want ErrShareTargetLookupFailed", got, err)
	}
	if next, err := createShare(t, ownerA.Id, peer.Id); !errors.Is(err, ErrShareTargetLookupFailed) || next.ShareToken != "" {
		t.Fatalf("MUST_LOGIN failure creation = %q err=%v, want ErrShareTargetLookupFailed", next.ShareToken, err)
	}
}

func TestShareTargetRejectsIneligibleRegistrations(t *testing.T) {
	f, ownerA, ownerB, _ := newShareTargetFixture(t)
	anyMode := model.AccessUnassignedAny
	setShareAccessPolicy(t, f.db, &anyMode)
	orgZeroDG := f.createDeviceGroup(0, "share-zero-devices")
	orgZeroOwner := f.createUser("share-owner-zero", model.RoleSelfService, 0, model.OrgRoleMember, f.groupA.Id)
	peerSeq := 0
	peer := func(id string, mutate func(*model.Peer)) *model.Peer {
		peerSeq++
		guid := fmt.Sprintf("%032x", 0x8300+peerSeq)
		return f.createPeer(id, func(p *model.Peer) {
			p.Guid = &guid
			if mutate != nil {
				mutate(p)
			}
		})
	}
	ambiguous := func() string {
		peer("share-ambiguous", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		peer("share-ambiguous", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		return "share-ambiguous"
	}
	foreignHidden := func() string {
		peer("share-foreign-hidden", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.MatchState = model.PeerMatchStateRegistrationGone
		})
		peer("share-foreign-hidden", func(p *model.Peer) {
			p.UserId = ownerB.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		return "share-foreign-hidden"
	}
	cases := []struct {
		name string
		seed func() string
	}{
		{"unknown peer", func() string { return "share-missing" }},
		{"gone", func() string {
			return peer("share-gone", func(p *model.Peer) { p.MatchState = model.PeerMatchStateRegistrationGone }).Id
		}},
		{"quarantined", func() string {
			return peer("share-quarantined", func(p *model.Peer) { p.MatchState = model.PeerMatchStateQuarantined }).Id
		}},
		{"unreconciled", func() string {
			return peer("share-unreconciled", func(p *model.Peer) { p.MatchState = model.PeerMatchStateUnreconciled }).Id
		}},
		{"matched missing GUID", func() string {
			return f.createPeer("share-no-guid", func(p *model.Peer) {
				p.UserId = ownerA.Id
				p.AssignmentState = model.PeerAssignmentStateVerified
			}).Id
		}},
		{"verified without owner", func() string {
			return peer("share-verified-no-user", func(p *model.Peer) {
				p.AssignmentState = model.PeerAssignmentStateVerified
			}).Id
		}},
		{"unassigned state with owner", func() string {
			return peer("share-none-with-user", func(p *model.Peer) { p.UserId = ownerA.Id }).Id
		}},
		{"unverified assignment", func() string {
			return peer("share-unverified", func(p *model.Peer) {
				p.UserId = ownerA.Id
				p.AssignmentState = model.PeerAssignmentStateUnverified
			}).Id
		}},
		{"unknown assignment state", func() string {
			return peer("share-invalid-state", func(p *model.Peer) {
				p.UserId = ownerA.Id
				p.AssignmentState = 7
			}).Id
		}},
		{"foreign verified owner", func() string {
			return peer("share-foreign-owner", func(p *model.Peer) {
				p.UserId = ownerB.Id
				p.AssignmentState = model.PeerAssignmentStateVerified
			}).Id
		}},
		{"org-zero verified owner", func() string {
			return peer("share-zero-owner", func(p *model.Peer) {
				p.UserId = orgZeroOwner.Id
				p.AssignmentState = model.PeerAssignmentStateVerified
			}).Id
		}},
		{"missing verified owner", func() string {
			return peer("share-missing-owner", func(p *model.Peer) {
				p.UserId = 999999
				p.AssignmentState = model.PeerAssignmentStateVerified
			}).Id
		}},
		{"foreign device group", func() string {
			return peer("share-foreign-group", func(p *model.Peer) { p.GroupId = f.dgB.Id }).Id
		}},
		{"org-zero device group", func() string {
			return peer("share-zero-group", func(p *model.Peer) { p.GroupId = orgZeroDG.Id }).Id
		}},
		{"missing device group", func() string {
			return peer("share-missing-group", func(p *model.Peer) { p.GroupId = 999999 }).Id
		}},
		{"inconsistent owner and group", func() string {
			return peer("share-inconsistent", func(p *model.Peer) {
				p.UserId = ownerA.Id
				p.AssignmentState = model.PeerAssignmentStateVerified
				p.GroupId = f.dgB.Id
			}).Id
		}},
		{"ambiguous multiple live", ambiguous},
		{"foreign live hidden by own gone", foreignHidden},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.seed()
			if tc.name == "foreign live hidden by own gone" {
				deleted, err := AllService.PeerService.DeletedPeerIdsInScope(scopeA(f), []string{id})
				if err != nil || deleted[id] {
					t.Fatalf("scoped deleted = %v err=%v, want false", deleted, err)
				}
			}
			old := &model.ShareRecord{
				UserId: ownerA.Id, PeerId: id, ShareToken: fmt.Sprintf("share-old-%d", i),
				Password: "secret", Expire: 0,
			}
			if err := AllService.ShareRecordService.Create(old); err != nil {
				t.Fatal(err)
			}
			if got, _, err := resolveShare(t, old.ShareToken); got != nil || !errors.Is(err, ErrShareTargetUnavailable) {
				t.Fatalf("old share resolve = %+v err=%v, want ErrShareTargetUnavailable", got, err)
			}
			next := &model.ShareRecord{UserId: ownerA.Id, PeerId: id, Password: "secret"}
			if err := AllService.AddressBookService.ShareByWebClient(next); !errors.Is(err, ErrShareTargetUnavailable) || next.ShareToken != "" {
				t.Fatalf("creation err=%v token=%q, want ErrShareTargetUnavailable", err, next.ShareToken)
			}
		})
	}
}

func TestShareTargetRevalidationAndLifecycle(t *testing.T) {
	f, ownerA, ownerB, _ := newShareTargetFixture(t)
	anyMode := model.AccessUnassignedAny
	setShareAccessPolicy(t, f.db, &anyMode)
	peer := f.createSharePeer("share-revalidate", 60, func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	record, err := createShare(t, ownerA.Id, peer.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := resolveShare(t, record.ShareToken); err != nil || got == nil {
		t.Fatalf("initial repeat exchange = %+v err=%v", got, err)
	}
	updatePeer := func(column string, value any) {
		t.Helper()
		if err := f.db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).Update(column, value).Error; err != nil {
			t.Fatal(err)
		}
	}
	updatePeer("user_id", ownerB.Id)
	if got, _, err := resolveShare(t, record.ShareToken); got != nil || !errors.Is(err, ErrShareTargetUnavailable) {
		t.Fatalf("moved target old share = %+v err=%v, want ErrShareTargetUnavailable", got, err)
	}
	if next, err := createShare(t, ownerA.Id, peer.Id); !errors.Is(err, ErrShareTargetUnavailable) || next.ShareToken != "" {
		t.Fatalf("moved target creation = %q err=%v, want ErrShareTargetUnavailable", next.ShareToken, err)
	}
	updatePeer("user_id", ownerA.Id)
	updatePeer("group_id", f.dgB.Id)
	if got, _, err := resolveShare(t, record.ShareToken); got != nil || !errors.Is(err, ErrShareTargetUnavailable) {
		t.Fatalf("inconsistent target old share = %+v err=%v, want ErrShareTargetUnavailable", got, err)
	}
	updatePeer("group_id", 0)
	if got, _, err := resolveShare(t, record.ShareToken); err != nil || got == nil {
		t.Fatalf("restored target repeat exchange = %+v err=%v", got, err)
	}
	updatePeer("match_state", model.PeerMatchStateRegistrationGone)
	if got, _, err := resolveShare(t, record.ShareToken); got != nil || !errors.Is(err, ErrShareTargetUnavailable) {
		t.Fatalf("gone target old share = %+v err=%v, want ErrShareTargetUnavailable", got, err)
	}
	expired := &model.ShareRecord{
		UserId: ownerA.Id, PeerId: peer.Id, ShareToken: "share-expired", Password: "secret",
		Expire: 1, TimeModel: model.TimeModel{CreatedAt: custom_types.AutoTime(time.Now().Add(-time.Hour))},
	}
	if err := f.db.Create(expired).Error; err != nil {
		t.Fatal(err)
	}
	if got, _, err := resolveShare(t, expired.ShareToken); got != nil || !errors.Is(err, ErrShareExpired) {
		t.Fatalf("expired resolve = %+v err=%v, want ErrShareExpired", got, err)
	}
	if err := AllService.ShareRecordService.Delete(record); err != nil {
		t.Fatal(err)
	}
	if got, _, err := resolveShare(t, record.ShareToken); got != nil || err != nil {
		t.Fatalf("revoked resolve = %+v err=%v, want unavailable", got, err)
	}
}
