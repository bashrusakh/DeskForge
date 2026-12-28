package service

import (
	"testing"

	"rustdesk-server/api/model"
)

func orgScopePeer(f *orgScopeFixture, id string, seed byte, mutate func(*model.Peer)) *model.Peer {
	f.t.Helper()
	guid := projectionGuid(seed)
	return f.createPeer(id, func(p *model.Peer) {
		p.Guid = &guid
		p.Uuid = projectionBase64Uuid(seed)
		if mutate != nil {
			mutate(p)
		}
	})
}

type hookPeerLifecycle struct {
	*fakePeerLifecycle
	onStatus func()
	onDelete func()
	onGet    func()
}

func (h *hookPeerLifecycle) PeerStatus(guid string, disabled bool) (PeerMutationResult, error) {
	if h.onStatus != nil {
		h.onStatus()
	}
	return h.fakePeerLifecycle.PeerStatus(guid, disabled)
}

func (h *hookPeerLifecycle) PeerDelete(guid string) (PeerMutationResult, error) {
	if h.onDelete != nil {
		h.onDelete()
	}
	return h.fakePeerLifecycle.PeerDelete(guid)
}

func (h *hookPeerLifecycle) PeerGetByGuid(guid string) (*PeerRegistration, error) {
	if h.onGet != nil {
		h.onGet()
	}
	return h.fakePeerLifecycle.PeerGetByGuid(guid)
}

func TestDeleteDeviceFlagOnTombstoneKeepsOrganizationAttribution(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("tombstone-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	peer := orgScopePeer(f, "device-a", 0x21, func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.HbbsOnline = true
		p.LastHbbsSeen = 500
		p.HbbsStatus = statusPtr(1)
		p.HbbsStatusAt = 400
	})
	commands := &fakePeerLifecycle{}
	usePeerLifecycle(t, commands)
	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err != nil || outcome.Result != PeerDeleteResultDeleted {
		t.Fatalf("delete device = %+v, %v", outcome, err)
	}
	saved := loadPeer(t, f.db, peer.RowId)
	if saved.MatchState != model.PeerMatchStateRegistrationGone || saved.UserId != ownerA.Id ||
		saved.GroupId != f.dgA.Id || saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.HbbsOnline || saved.LastHbbsSeen != 0 || saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
		t.Fatalf("flag-on tombstone = %+v", saved)
	}
	deletedA, err := AllService.PeerService.DeletedPeerIdsInScope(scopeA(f), []string{peer.Id})
	if err != nil || !deletedA[peer.Id] {
		t.Fatalf("scope A deleted = %v err=%v, want true", deletedA, err)
	}
	deletedB, err := AllService.PeerService.DeletedPeerIdsInScope(scopeB(f), []string{peer.Id})
	if err != nil || deletedB[peer.Id] {
		t.Fatalf("scope B deleted = %v err=%v, want false", deletedB, err)
	}
	entriesA := []*model.AddressBook{{Id: peer.Id}}
	if err := AllService.AddressBookService.MarkDeletedPeerDevicesInScope(entriesA, scopeA(f)); err != nil || !entriesA[0].Deleted {
		t.Fatalf("scope A address book deleted=%v err=%v, want true", entriesA[0].Deleted, err)
	}
	entriesB := []*model.AddressBook{{Id: peer.Id}}
	if err := AllService.AddressBookService.MarkDeletedPeerDevicesInScope(entriesB, scopeB(f)); err != nil || entriesB[0].Deleted {
		t.Fatalf("scope B address book deleted=%v err=%v, want false", entriesB[0].Deleted, err)
	}
	rows := loadServerAuditRows(t, f.db)
	if len(rows) != 1 || rows[0].OrganizationId != f.orgA.Id {
		t.Fatalf("audit rows = %+v, want one org A entry", rows)
	}
	deletesBefore := len(commands.deleteCalls)
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
		t.Fatalf("retry = %+v, %v; want already_gone success", outcome, err)
	}
	if len(commands.deleteCalls) != deletesBefore || len(loadServerAuditRows(t, f.db)) != 1 {
		t.Fatalf("retry sent command or duplicated audit: calls=%d audits=%d", len(commands.deleteCalls), len(loadServerAuditRows(t, f.db)))
	}
}

func TestDeleteDeviceFlagOnTombstoneAttributionCases(t *testing.T) {
	cases := []struct {
		name         string
		mutate       func(f *orgScopeFixture, ownerA *model.User) func(*model.Peer)
		wantA, wantB bool
	}{
		{
			name: "group only",
			mutate: func(f *orgScopeFixture, _ *model.User) func(*model.Peer) {
				return func(p *model.Peer) { p.GroupId = f.dgA.Id }
			},
			wantA: true,
		},
		{
			name: "global staff owner with org group stays zero",
			mutate: func(f *orgScopeFixture, _ *model.User) func(*model.Peer) {
				return func(p *model.Peer) {
					p.UserId = f.admin.Id
					p.GroupId = f.dgA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				}
			},
		},
		{
			name: "verified owner wins over foreign group",
			mutate: func(f *orgScopeFixture, ownerA *model.User) func(*model.Peer) {
				return func(p *model.Peer) {
					p.UserId = ownerA.Id
					p.GroupId = f.dgB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				}
			},
			wantA: true,
		},
		{
			name: "unverified owner falls back to group org",
			mutate: func(f *orgScopeFixture, ownerA *model.User) func(*model.Peer) {
				return func(p *model.Peer) {
					p.UserId = ownerA.Id
					p.GroupId = f.dgB.Id
					p.AssignmentState = model.PeerAssignmentStateUnverified
				}
			},
			wantB: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, true)
			ownerA := f.createUser("case-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			peer := orgScopePeer(f, "case-device", 0x22, tc.mutate(f, ownerA))
			usePeerLifecycle(t, &fakePeerLifecycle{})
			if _, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin); err != nil {
				t.Fatalf("delete device: %v", err)
			}
			deletedA, err := AllService.PeerService.DeletedPeerIdsInScope(scopeA(f), []string{peer.Id})
			if err != nil || deletedA[peer.Id] != tc.wantA {
				t.Fatalf("scope A deleted = %v err=%v, want %v", deletedA, err, tc.wantA)
			}
			deletedB, err := AllService.PeerService.DeletedPeerIdsInScope(scopeB(f), []string{peer.Id})
			if err != nil || deletedB[peer.Id] != tc.wantB {
				t.Fatalf("scope B deleted = %v err=%v, want %v", deletedB, err, tc.wantB)
			}
			global, err := AllService.PeerService.DeletedPeerIds([]string{peer.Id})
			if err != nil || !global[peer.Id] {
				t.Fatalf("global deleted = %v err=%v, want true", global, err)
			}
		})
	}
}

func TestDeleteDeviceFlagOnMixedDuplicateDeviceIDs(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("dup-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("dup-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	gone := orgScopePeer(f, "dup-device", 0x23, func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	live := orgScopePeer(f, "dup-device", 0x24, func(p *model.Peer) {
		p.UserId = ownerB.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	usePeerLifecycle(t, &fakePeerLifecycle{})
	if _, err := AllService.PeerService.DeleteDevice(gone.RowId, f.admin); err != nil {
		t.Fatalf("delete device: %v", err)
	}
	if saved := loadPeer(t, f.db, live.RowId); saved.MatchState != model.PeerMatchStateMatched || saved.UserId != ownerB.Id {
		t.Fatalf("foreign duplicate row changed: %+v", saved)
	}
	deletedA, err := AllService.PeerService.DeletedPeerIdsInScope(scopeA(f), []string{"dup-device"})
	if err != nil || !deletedA["dup-device"] {
		t.Fatalf("scope A deleted = %v err=%v, want true", deletedA, err)
	}
	deletedB, err := AllService.PeerService.DeletedPeerIdsInScope(scopeB(f), []string{"dup-device"})
	if err != nil || deletedB["dup-device"] {
		t.Fatalf("scope B deleted = %v err=%v, want false", deletedB, err)
	}
	entriesA := []*model.AddressBook{{Id: "dup-device"}}
	if err := AllService.AddressBookService.MarkDeletedPeerDevicesInScope(entriesA, scopeA(f)); err != nil || !entriesA[0].Deleted {
		t.Fatalf("scope A address book deleted=%v err=%v, want true", entriesA[0].Deleted, err)
	}
	entriesB := []*model.AddressBook{{Id: "dup-device"}}
	if err := AllService.AddressBookService.MarkDeletedPeerDevicesInScope(entriesB, scopeB(f)); err != nil || entriesB[0].Deleted {
		t.Fatalf("scope B address book deleted=%v err=%v, want false", entriesB[0].Deleted, err)
	}
}

func TestDeleteDeviceFlagOnSyncDrivenTombstoneAlreadyReconciled(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("sync-tombstone-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	peer := orgScopePeer(f, "sync-gone", 0x25, func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.MatchState = model.PeerMatchStateRegistrationGone
		p.HbbsOnline = false
		p.LastHbbsSeen = 0
		p.HbbsStatus = nil
		p.HbbsStatusAt = 0
	})
	commands := &fakePeerLifecycle{}
	usePeerLifecycle(t, commands)
	deleted, err := AllService.PeerService.DeletedPeerIdsInScope(scopeA(f), []string{peer.Id})
	if err != nil || !deleted[peer.Id] {
		t.Fatalf("sync tombstone scope A deleted = %v err=%v, want true", deleted, err)
	}
	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
		t.Fatalf("sync tombstone delete = %+v, %v; want already_gone success", outcome, err)
	}
	if len(commands.deleteCalls) != 0 {
		t.Fatalf("sync tombstone retry sent commands: %+v", commands.deleteCalls)
	}
	if rows := loadServerAuditRows(t, f.db); len(rows) != 0 {
		t.Fatalf("sync tombstone retry wrote audits: %+v", rows)
	}
	if saved := loadPeer(t, f.db, peer.RowId); saved.UserId != ownerA.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("sync tombstone attribution changed: %+v", saved)
	}
}

func TestSetHbbsStatusUsesLockedCurrentOrganization(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("status-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("status-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	peer := orgScopePeer(f, "status-device", 0x31, func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	guid := *peer.Guid
	reassigned := false
	commands := &hookPeerLifecycle{
		fakePeerLifecycle: &fakePeerLifecycle{
			statusResult: PeerMutationApplied,
			getResults: map[string]*PeerRegistration{
				guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0x31), Status: 1},
			},
		},
		onStatus: func() {
			if reassigned {
				return
			}
			reassigned = true
			if err := f.db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).UpdateColumns(map[string]any{
				"user_id": ownerB.Id, "group_id": f.dgB.Id,
				"assignment_state": model.PeerAssignmentStateVerified,
			}).Error; err != nil {
				t.Errorf("concurrent reassignment: %v", err)
			}
		},
	}
	usePeerLifecycle(t, commands)
	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, f.admin); err != nil {
		t.Fatalf("set status: %v", err)
	}
	saved := loadPeer(t, f.db, peer.RowId)
	if saved.UserId != ownerB.Id || saved.GroupId != f.dgB.Id ||
		saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt == 0 {
		t.Fatalf("status projection = %+v", saved)
	}
	rows := loadServerAuditRows(t, f.db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus || rows[0].OrganizationId != f.orgB.Id {
		t.Fatalf("audit rows = %+v, want one peer_status org B entry", rows)
	}
}

func TestDeleteDeviceUsesLockedCurrentOrganizationAndAttribution(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("delete-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("delete-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	peer := orgScopePeer(f, "delete-device", 0x32, func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	reassigned := false
	commands := &hookPeerLifecycle{
		fakePeerLifecycle: &fakePeerLifecycle{},
		onGet: func() {
			if reassigned {
				return
			}
			reassigned = true
			if err := f.db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).UpdateColumns(map[string]any{
				"user_id": ownerB.Id, "group_id": f.dgB.Id,
				"assignment_state": model.PeerAssignmentStateVerified,
			}).Error; err != nil {
				t.Errorf("concurrent reassignment: %v", err)
			}
		},
	}
	usePeerLifecycle(t, commands)
	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err != nil || outcome.Result != PeerDeleteResultDeleted {
		t.Fatalf("delete device = %+v, %v", outcome, err)
	}
	saved := loadPeer(t, f.db, peer.RowId)
	if saved.MatchState != model.PeerMatchStateRegistrationGone || saved.UserId != ownerB.Id ||
		saved.GroupId != f.dgB.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("delete projection = %+v, want org B attribution", saved)
	}
	rows := loadServerAuditRows(t, f.db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete || rows[0].OrganizationId != f.orgB.Id {
		t.Fatalf("audit rows = %+v, want one peer_delete org B entry", rows)
	}
	deletedB, err := AllService.PeerService.DeletedPeerIdsInScope(scopeB(f), []string{peer.Id})
	if err != nil || !deletedB[peer.Id] {
		t.Fatalf("scope B deleted = %v err=%v, want true", deletedB, err)
	}
	deletedA, err := AllService.PeerService.DeletedPeerIdsInScope(scopeA(f), []string{peer.Id})
	if err != nil || deletedA[peer.Id] {
		t.Fatalf("scope A deleted = %v err=%v, want false", deletedA, err)
	}
}
