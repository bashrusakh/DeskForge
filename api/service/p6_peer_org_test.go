package service

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

func p6EnableOrgs(t *testing.T, enabled bool) {
	t.Helper()
	previousConfig, previousGlobal := Config, global.Config
	t.Cleanup(func() { Config, global.Config = previousConfig, previousGlobal })
	Config = &config.Config{App: config.App{OrganizationsEnabled: enabled}}
	global.Config = config.Config{App: config.App{OrganizationsEnabled: enabled}}
}

func p6Org(t *testing.T, db *gorm.DB, name string, status int) *model.Organization {
	t.Helper()
	org := &model.Organization{Name: name}
	if err := db.Create(org).Error; err != nil {
		t.Fatalf("create org %q: %v", name, err)
	}
	if status != model.OrganizationStatusEnabled {
		if err := db.Model(&model.Organization{}).Where("id = ?", org.Id).Update("status", status).Error; err != nil {
			t.Fatalf("set org %q status: %v", name, err)
		}
		org.Status = status
	}
	return org
}

func p6User(t *testing.T, db *gorm.DB, name string, role model.Role, orgID uint, orgRole string, status model.StatusCode) *model.User {
	t.Helper()
	user := &model.User{
		Username: name, Role: role, OrganizationId: orgID, OrgRole: orgRole,
		Status: status, GroupId: 0,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user %q: %v", name, err)
	}
	return user
}

func p6Group(t *testing.T, db *gorm.DB, name string, orgID uint) *model.DeviceGroup {
	t.Helper()
	group := &model.DeviceGroup{Name: name, OrganizationId: orgID}
	if err := db.Create(group).Error; err != nil {
		t.Fatalf("create group %q: %v", name, err)
	}
	return group
}

func p6Pk(seed byte) string {
	return strings.Repeat(fmt.Sprintf("%02x", seed), 32)
}

func p6Reservation(t *testing.T, db *gorm.DB, id, uuidHex, pkHex string, orgID uint, consumedAt int64) {
	t.Helper()
	deployment := &model.DeviceDeployment{
		Id: id, UuidHex: uuidHex, PkHex: pkHex, OrganizationId: orgID,
		ConsumedAt: consumedAt, ExpiresAt: 4102444800,
	}
	if err := db.Create(deployment).Error; err != nil {
		t.Fatalf("create deployment %q: %v", id, err)
	}
}

func p6MatchedPeer(t *testing.T, db *gorm.DB, id string, seed byte, orgID, userID, groupID uint) *model.Peer {
	t.Helper()
	guid := projectionGuid(seed)
	peer := &model.Peer{
		Id: id, Uuid: projectionBase64Uuid(seed), Guid: &guid, OrganizationId: orgID,
		UserId: userID, GroupId: groupID, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateNone,
	}
	if userID > 0 {
		peer.AssignmentState = model.PeerAssignmentStateVerified
	}
	mustCreatePeer(t, db, peer)
	return peer
}

func p6AuditRows(db *gorm.DB, t *testing.T) []model.ServerAudit {
	t.Helper()
	return loadServerAuditRows(t, db)
}

type p6SyncSource struct {
	registrations []PeerRegistration
	byID          map[string]PeerRegistration
	byIDErr       error
	byIDCalls     int
	onByID        func()
}

func (s *p6SyncSource) ListRegistrations() ([]PeerRegistration, error) {
	return s.registrations, nil
}

func (s *p6SyncSource) GetRegistration(guid string) (*PeerRegistration, error) {
	for _, registration := range s.registrations {
		if registration.Guid == guid {
			found := registration
			return &found, nil
		}
	}
	return nil, ErrPeerNotFound
}

func (s *p6SyncSource) GetRegistrationById(id string) (*PeerRegistration, error) {
	s.byIDCalls++
	if s.onByID != nil {
		s.onByID()
	}
	if s.byIDErr != nil {
		return nil, s.byIDErr
	}
	registration, ok := s.byID[id]
	if !ok {
		return nil, ErrPeerNotFound
	}
	return &registration, nil
}

type p6SyncSourceNoID struct{ registrations []PeerRegistration }

func (s p6SyncSourceNoID) ListRegistrations() ([]PeerRegistration, error) {
	return s.registrations, nil
}

func (s p6SyncSourceNoID) GetRegistration(guid string) (*PeerRegistration, error) {
	for _, registration := range s.registrations {
		if registration.Guid == guid {
			found := registration
			return &found, nil
		}
	}
	return nil, ErrPeerNotFound
}

func TestP6PeerConsumedReservationClaimAndImport(t *testing.T) {
	db := newPeerAdminTestDB(t)
	orgA := p6Org(t, db, "P6 Alpha", model.OrganizationStatusEnabled)
	orgB := p6Org(t, db, "P6 Beta", model.OrganizationStatusEnabled)
	disabled := p6Org(t, db, "P6 Disabled", model.OrganizationStatusDisabled)
	memberB := p6User(t, db, "p6-member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	// New claim row from an exact consumed reservation tuple gets the org.
	seed := byte(0x11)
	id, pk := "p6-claim-new", p6Pk(0x11)
	uuidHex := projectionHexUuid(seed)
	guid := projectionGuid(seed)
	p6Reservation(t, db, id, uuidHex, pk, orgA.Id, 100)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		id: {Guid: guid, Id: id, Uuid: uuidHex, Pk: pk},
	}}
	claim, err := ResolvePeerClaim(db, lookup, id, projectionBase64Uuid(seed))
	if err != nil {
		t.Fatalf("resolve claim: %v", err)
	}
	if claim.Peer.OrganizationId != orgA.Id || claim.Peer.UserId != 0 || claim.Peer.GroupId != 0 {
		t.Fatalf("claim projection = %+v, want org A unassigned", claim.Peer)
	}

	// FindPeerClaim claims an existing org=0 row when ownership is absent.
	seed = 0x12
	id, pk = "p6-claim-find", p6Pk(0x12)
	uuidHex, guid = projectionHexUuid(seed), projectionGuid(seed)
	p6Reservation(t, db, id, uuidHex, pk, orgA.Id, 100)
	lookup.registrations[id] = PeerRegistration{Guid: guid, Id: id, Uuid: uuidHex, Pk: pk}
	existing := &model.Peer{
		Id: id, Uuid: projectionBase64Uuid(seed), Guid: &guid, Alias: "kept",
		MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, existing)
	found, err := FindPeerClaim(db, lookup, id, projectionBase64Uuid(seed))
	if err != nil {
		t.Fatalf("find claim: %v", err)
	}
	if found.Peer.OrganizationId != orgA.Id || found.Peer.Alias != "kept" {
		t.Fatalf("claimed existing row = %+v", found.Peer)
	}

	// Mismatched tuple classes leave the new row unassigned.
	mismatchCases := []struct {
		name       string
		orgID      uint
		consumedAt int64
		uuidOffset byte
		regPk      func(string) string
	}{
		{"wrong pk", orgA.Id, 100, 0, func(string) string { return p6Pk(0x77) }},
		{"empty pk", orgA.Id, 100, 0, func(string) string { return "" }},
		{"unconsumed", orgA.Id, 0, 0, func(pk string) string { return pk }},
		{"disabled org", disabled.Id, 100, 0, func(pk string) string { return pk }},
		{"org zero", 0, 100, 0, func(pk string) string { return pk }},
		{"uuid mismatch", orgA.Id, 100, 1, func(pk string) string { return pk }},
		{"uppercase pk", orgA.Id, 100, 0, func(string) string { return strings.ToUpper(strings.Repeat("ab", 32)) }},
	}
	for index, tc := range mismatchCases {
		seed = byte(0x20 + index)
		id = fmt.Sprintf("p6-claim-mismatch-%d", index)
		pk = p6Pk(seed)
		uuidHex, guid = projectionHexUuid(seed), projectionGuid(seed)
		depUuid := projectionHexUuid(seed + tc.uuidOffset)
		p6Reservation(t, db, id, depUuid, pk, tc.orgID, tc.consumedAt)
		reg := PeerRegistration{Guid: guid, Id: id, Uuid: uuidHex, Pk: tc.regPk(pk)}
		lookup.registrations[id] = reg
		claim, err := ResolvePeerClaim(db, lookup, id, projectionBase64Uuid(seed))
		if err != nil {
			t.Fatalf("%s: resolve claim: %v", tc.name, err)
		}
		if claim.Peer.OrganizationId != 0 {
			t.Fatalf("%s: organization = %d, want 0", tc.name, claim.Peer.OrganizationId)
		}
	}

	// Import creates a new row with the reservation org and never overwrites an
	// existing row's organization.
	pk = p6Pk(0x30)
	id, uuidHex, guid = "p6-import-new", projectionHexUuid(0x30), projectionGuid(0x30)
	p6Reservation(t, db, id, uuidHex, pk, orgA.Id, 100)
	lookup.registrations[id] = PeerRegistration{Guid: guid, Id: id, Uuid: uuidHex, Pk: pk}
	usePeerImportLookup(t, lookup)
	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{{Id: id, Alias: importString("imported")}})
	if err != nil || len(results) != 1 || results[0].Result != PeerImportResultUpdated {
		t.Fatalf("import new = %+v, %v", results, err)
	}
	var imported model.Peer
	if err := db.Where("id = ?", id).First(&imported).Error; err != nil || imported.OrganizationId != orgA.Id {
		t.Fatalf("imported peer = %+v err=%v, want org A", imported, err)
	}

	pk = p6Pk(0x31)
	id, uuidHex, guid = "p6-import-existing", projectionHexUuid(0x31), projectionGuid(0x31)
	p6Reservation(t, db, id, uuidHex, pk, orgA.Id, 100)
	lookup.registrations[id] = PeerRegistration{Guid: guid, Id: id, Uuid: uuidHex, Pk: pk}
	existing = &model.Peer{Id: id, Uuid: projectionBase64Uuid(0x31), Guid: &guid, OrganizationId: 0, MatchState: model.PeerMatchStateMatched}
	mustCreatePeer(t, db, existing)
	results, err = AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{{Id: id, Hostname: importString("updated")}})
	if err != nil || len(results) != 1 || results[0].Result != PeerImportResultUpdated {
		t.Fatalf("import existing = %+v, %v", results, err)
	}
	if saved := loadPeer(t, db, existing.RowId); saved.OrganizationId != 0 || saved.Hostname != "updated" {
		t.Fatalf("import existing changed org or metadata: %+v", saved)
	}

	// Downgrade state: an org=0 peer with an owner in org B must never be
	// reattributed to org A by a reservation claim.
	pk = p6Pk(0x32)
	id, uuidHex, guid = "p6-claim-conflict", projectionHexUuid(0x32), projectionGuid(0x32)
	p6Reservation(t, db, id, uuidHex, pk, orgA.Id, 100)
	lookup.registrations[id] = PeerRegistration{Guid: guid, Id: id, Uuid: uuidHex, Pk: pk}
	conflict := &model.Peer{
		Id: id, Uuid: projectionBase64Uuid(0x32), Guid: &guid, UserId: memberB.Id,
		AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, conflict)
	if _, err := ResolvePeerClaim(db, lookup, id, projectionBase64Uuid(0x32)); !errors.Is(err, ErrPeerOrganizationMismatch) {
		t.Fatalf("conflicting claim error = %v, want ErrPeerOrganizationMismatch", err)
	}
	if saved := loadPeer(t, db, conflict.RowId); saved.OrganizationId != 0 || saved.UserId != memberB.Id {
		t.Fatalf("conflicting claim changed row: %+v", saved)
	}

	// Claiming an existing org-owned row keeps its organization even if a
	// reservation now names another organization.
	pk = p6Pk(0x33)
	id, uuidHex, guid = "p6-claim-existing-org", projectionHexUuid(0x33), projectionGuid(0x33)
	p6Reservation(t, db, id, uuidHex, pk, orgA.Id, 100)
	lookup.registrations[id] = PeerRegistration{Guid: guid, Id: id, Uuid: uuidHex, Pk: pk}
	owned := &model.Peer{
		Id: id, Uuid: projectionBase64Uuid(0x33), Guid: &guid, OrganizationId: orgB.Id,
		MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, owned)
	if claim, err := ResolvePeerClaim(db, lookup, id, projectionBase64Uuid(0x33)); err != nil || claim.Peer.OrganizationId != orgB.Id {
		t.Fatalf("existing org claim = %+v, %v; want org B kept", claim, err)
	}
}

func TestP6PeerSyncReservationInsertionAndPreservation(t *testing.T) {
	type syncCase struct {
		name         string
		reservation  bool
		orgStatus    int
		orgZero      bool
		consumedAt   int64
		uuidMismatch bool
		byIDPk       func(string) string
		byIDErr      error
		hasByID      bool
		wantOrg      bool
		wantCalls    int
	}
	cases := []syncCase{
		{"confirmed reservation", true, model.OrganizationStatusEnabled, false, 100, false, func(pk string) string { return pk }, nil, true, true, 1},
		{"point read failure", true, model.OrganizationStatusEnabled, false, 100, false, nil, errors.New("unavailable"), true, false, 1},
		{"point read pk mismatch", true, model.OrganizationStatusEnabled, false, 100, false, func(string) string { return p6Pk(0x91) }, nil, true, false, 1},
		{"point read empty pk", true, model.OrganizationStatusEnabled, false, 100, false, func(string) string { return "" }, nil, true, false, 1},
		{"uuid mismatch skips point read", true, model.OrganizationStatusEnabled, false, 100, true, func(pk string) string { return pk }, nil, true, false, 0},
		{"disabled org skips point read", true, model.OrganizationStatusDisabled, false, 100, false, func(pk string) string { return pk }, nil, true, false, 0},
		{"no reservation skips point read", false, model.OrganizationStatusEnabled, false, 100, false, func(pk string) string { return pk }, nil, true, false, 0},
		{"source without peer-get stays unassigned", true, model.OrganizationStatusEnabled, false, 100, false, func(pk string) string { return pk }, nil, false, false, 0},
		{"org zero stays unassigned", true, model.OrganizationStatusEnabled, true, 100, false, func(pk string) string { return pk }, nil, true, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newPeerProjectionDB(t)
			org := p6Org(t, db, "P6 Sync Org", model.OrganizationStatusEnabled)
			if tc.orgStatus != model.OrganizationStatusEnabled {
				if err := db.Model(&model.Organization{}).Where("id = ?", org.Id).Update("status", tc.orgStatus).Error; err != nil {
					t.Fatal(err)
				}
			}
			seed := byte(0x41)
			id, pk := "p6-sync-peer", p6Pk(0x41)
			uuidHex, guid := projectionHexUuid(seed), projectionGuid(seed)
			if tc.reservation {
				orgID := org.Id
				if tc.orgZero {
					orgID = 0
				}
				depUUID := uuidHex
				if tc.uuidMismatch {
					depUUID = projectionHexUuid(seed + 1)
				}
				p6Reservation(t, db, id, depUUID, pk, orgID, tc.consumedAt)
			}
			reg := PeerRegistration{Guid: guid, Id: id, Uuid: uuidHex, Pk: pk}
			var source RegistrationSource
			var src *p6SyncSource
			if tc.hasByID {
				byIDReg := reg
				if tc.byIDPk != nil {
					byIDReg.Pk = tc.byIDPk(pk)
				}
				src = &p6SyncSource{
					registrations: []PeerRegistration{reg},
					byID:          map[string]PeerRegistration{id: byIDReg},
					byIDErr:       tc.byIDErr,
				}
				source = src
			} else {
				source = p6SyncSourceNoID{registrations: []PeerRegistration{reg}}
			}
			if tc.name == "confirmed reservation" {
				var events []string
				var mu sync.Mutex
				if err := db.Callback().Create().After("gorm:create").Register("p6:sync_insert_order", func(tx *gorm.DB) {
					if tx.Statement.Table == "peers" {
						mu.Lock()
						events = append(events, "insert")
						mu.Unlock()
					}
				}); err != nil {
					t.Fatal(err)
				}
				src.onByID = func() {
					mu.Lock()
					events = append(events, "peer_get")
					mu.Unlock()
				}
				runPeerSync(t, db, source)
				mu.Lock()
				order := append([]string(nil), events...)
				mu.Unlock()
				if len(order) < 2 || order[0] != "peer_get" || order[1] != "insert" {
					t.Fatalf("peer-get/insert order = %v, want peer_get before insert", order)
				}
			} else {
				runPeerSync(t, db, source)
			}
			if src != nil && src.byIDCalls != tc.wantCalls {
				t.Fatalf("peer-get calls = %d, want %d", src.byIDCalls, tc.wantCalls)
			}
			var row model.Peer
			if err := db.Where("id = ?", id).First(&row).Error; err != nil {
				t.Fatalf("load synced peer: %v", err)
			}
			wantOrg := uint(0)
			if tc.wantOrg {
				wantOrg = org.Id
			}
			if row.OrganizationId != wantOrg {
				t.Fatalf("synced organization = %d, want %d", row.OrganizationId, wantOrg)
			}
		})
	}

	// Sync updates and absence marks never overwrite organization, owner,
	// group, assignment or metadata.
	t.Run("existing row keeps organization and management fields", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		seed := byte(0x51)
		guid := projectionGuid(seed)
		peer := &model.Peer{
			Id: "p6-sync-keep", Uuid: projectionBase64Uuid(seed), Guid: &guid,
			OrganizationId: 77, UserId: 5, GroupId: 3, AssignmentState: model.PeerAssignmentStateVerified,
			Alias: "keep alias", Note: "keep note", MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		runPeerSync(t, db, fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(seed), Online: true, LastSeen: 999, Status: 1},
		}})
		saved := loadPeer(t, db, peer.RowId)
		if saved.OrganizationId != 77 || saved.UserId != 5 || saved.GroupId != 3 ||
			saved.AssignmentState != model.PeerAssignmentStateVerified ||
			saved.Alias != "keep alias" || saved.Note != "keep note" || !saved.HbbsOnline || saved.LastHbbsSeen != 999 {
			t.Fatalf("sync update changed managed fields: %+v", saved)
		}
		runPeerSync(t, db, fakeRegistrationSource{})
		gone := loadPeer(t, db, peer.RowId)
		if gone.OrganizationId != 77 || gone.UserId != 5 || gone.GroupId != 3 ||
			gone.AssignmentState != model.PeerAssignmentStateVerified ||
			gone.Alias != "keep alias" || gone.Note != "keep note" ||
			gone.MatchState != model.PeerMatchStateRegistrationGone {
			t.Fatalf("sync gone changed managed fields: %+v", gone)
		}
	})
}

func TestP6PeerAssignmentOrganizationStateMachine(t *testing.T) {
	db := newPeerAdminTestDB(t)
	p6EnableOrgs(t, true)
	orgA := p6Org(t, db, "P6 Assign A", model.OrganizationStatusEnabled)
	orgB := p6Org(t, db, "P6 Assign B", model.OrganizationStatusEnabled)
	scopeA, _ := OrgScope(orgA.Id)
	scopeGlobal := GlobalScope()
	memberA := p6User(t, db, "p6-assign-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	memberB := p6User(t, db, "p6-assign-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	disabledA := p6User(t, db, "p6-disabled-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	badRoleA := p6User(t, db, "p6-bad-role-a", model.RoleSelfService, orgA.Id, "owner", model.COMMON_STATUS_ENABLE)
	staffA := p6User(t, db, "p6-staff-a", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	groupA := p6Group(t, db, "P6 Group A", orgA.Id)
	groupB := p6Group(t, db, "P6 Group B", orgB.Id)
	group0 := p6Group(t, db, "P6 Group 0", 0)
	operator := p6User(t, db, "p6-assign-operator", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	zero := uint(0)

	cases := []struct {
		name          string
		peerOrg       uint
		peerUser      uint
		peerGroup     uint
		scope         Scope
		targetUser    *uint
		targetGroup   *uint
		wantErr       error
		wantOrg       uint
		wantUser      uint
		wantGroup     uint
		wantAuditOrg  *uint
		wantOrgChange bool
	}{
		{"own user", orgA.Id, 0, 0, scopeA, &memberA.Id, nil, nil, orgA.Id, memberA.Id, 0, &orgA.Id, false},
		{"own user and group", orgA.Id, 0, 0, scopeA, &memberA.Id, &groupA.Id, nil, orgA.Id, memberA.Id, groupA.Id, &orgA.Id, false},
		{"foreign user", orgA.Id, 0, 0, scopeA, &memberB.Id, nil, ErrPeerAssignUserNotFound, orgA.Id, 0, 0, nil, false},
		{"global staff user", orgA.Id, 0, 0, scopeA, &staffA.Id, nil, ErrPeerAssignUserNotFound, orgA.Id, 0, 0, nil, false},
		{"disabled user", orgA.Id, 0, 0, scopeA, &disabledA.Id, nil, ErrPeerAssignUserNotFound, orgA.Id, 0, 0, nil, false},
		{"invalid org role user", orgA.Id, 0, 0, scopeA, &badRoleA.Id, nil, ErrPeerAssignUserNotFound, orgA.Id, 0, 0, nil, false},
		{"foreign group", orgA.Id, 0, 0, scopeA, &memberA.Id, &groupB.Id, ErrPeerAssignGroupNotFound, orgA.Id, 0, 0, nil, false},
		{"org zero group", orgA.Id, 0, 0, scopeA, &memberA.Id, &group0.Id, ErrPeerAssignGroupNotFound, orgA.Id, 0, 0, nil, false},
		{"foreign peer scope", orgB.Id, 0, 0, scopeA, &memberA.Id, nil, gorm.ErrRecordNotFound, orgB.Id, 0, 0, nil, false},
		{"claim org zero peer", 0, 0, 0, scopeGlobal, &memberA.Id, nil, nil, orgA.Id, memberA.Id, 0, &orgA.Id, true},
		{"claim org zero owner conflict", 0, memberB.Id, 0, scopeGlobal, &memberA.Id, nil, ErrPeerOrganizationMismatch, 0, memberB.Id, 0, nil, false},
		{"claim org zero group conflict", 0, 0, groupB.Id, scopeGlobal, &groupA.Id, nil, ErrPeerOrganizationMismatch, 0, 0, groupB.Id, nil, false},
		{"target org mismatch", 0, 0, 0, scopeGlobal, &memberA.Id, &groupB.Id, ErrPeerOrganizationMismatch, 0, 0, 0, nil, false},
		{"clear org zero owner", 0, memberB.Id, 0, scopeGlobal, &zero, &zero, nil, 0, 0, 0, nil, false},
	}
	for index, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			peer := p6MatchedPeer(t, db, fmt.Sprintf("p6-assign-peer-%d", index), byte(0x60+index), tc.peerOrg, tc.peerUser, tc.peerGroup)
			beforeAudits := len(p6AuditRows(db, t))
			result, err := AllService.PeerService.AssignDeviceInScope(tc.scope, peer.RowId, tc.targetUser, tc.targetGroup, operator)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				if result != nil {
					t.Fatalf("result = %+v on rejection", result)
				}
			} else {
				if err != nil {
					t.Fatalf("assign: %v", err)
				}
				if result == nil {
					t.Fatal("nil result")
				}
			}
			saved := loadPeer(t, db, peer.RowId)
			if saved.OrganizationId != tc.wantOrg || saved.UserId != tc.wantUser ||
				saved.GroupId != tc.wantGroup {
				t.Fatalf("saved peer = %+v, want org=%d user=%d group=%d", saved, tc.wantOrg, tc.wantUser, tc.wantGroup)
			}
			rows := p6AuditRows(db, t)
			if tc.wantErr != nil {
				if len(rows) != beforeAudits {
					t.Fatalf("rejected assign wrote %d audit rows", len(rows)-beforeAudits)
				}
				return
			}
			if len(rows) != beforeAudits+1 {
				t.Fatalf("assign wrote %d audit rows, want 1", len(rows)-beforeAudits)
			}
			row := rows[len(rows)-1]
			if tc.wantAuditOrg != nil && row.OrganizationId != *tc.wantAuditOrg {
				t.Fatalf("audit organization = %d, want %d", row.OrganizationId, *tc.wantAuditOrg)
			}
			if tc.wantOrgChange && !strings.Contains(row.Context, fmt.Sprintf("organization_id=0->%d", tc.wantOrg)) {
				t.Fatalf("audit context = %q, want organization transition", row.Context)
			}
			if tc.wantErr == nil {
				// Repeat of the reached state is an idempotent success with no
				// new success audit.
				again, err := AllService.PeerService.AssignDeviceInScope(tc.scope, peer.RowId, tc.targetUser, tc.targetGroup, operator)
				if err != nil || again == nil {
					t.Fatalf("repeat assign = %+v, %v", again, err)
				}
				if len(p6AuditRows(db, t)) != len(rows) {
					t.Fatal("repeat assign wrote a duplicate success audit")
				}
			}
		})
	}

	// Clearing owner/group preserves an established organization.
	peer := p6MatchedPeer(t, db, "p6-assign-clear", 0x75, orgA.Id, memberA.Id, groupA.Id)
	if _, err := AllService.PeerService.AssignDeviceInScope(scopeA, peer.RowId, &zero, &zero, operator); err != nil {
		t.Fatalf("clear assignment: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.OrganizationId != orgA.Id || saved.UserId != 0 || saved.GroupId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("clear assignment changed org or fields: %+v", saved)
	}
}

func TestP6PeerAssignExpiredLicense(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	env.now = base
	org := env.createOrg("P6 Expired Org", 0)
	actor := env.createUser("p6-exp-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	member := env.createUser("p6-exp-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	group := &model.DeviceGroup{Name: "P6 Expired Group", OrganizationId: org.Id}
	if err := env.db.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	guid := "p6-expired-guid"
	peer := &model.Peer{
		Id: "p6-expired-peer", Uuid: "p6-expired-uuid", Guid: &guid,
		OrganizationId: org.Id, MatchState: model.PeerMatchStateMatched,
	}
	if err := env.db.Create(peer).Error; err != nil {
		t.Fatal(err)
	}
	expires := base.Add(24 * time.Hour)
	env.configureLicense(model.LicenseFeatureIDs(), nil, base.Add(-48*time.Hour), expires)
	env.now = expires.Add(LicenseGracePeriod + time.Hour)
	auditsBefore := p2CountAudits(t, env.db)
	if _, err := AllService.PeerService.AssignDeviceInScope(env.scope(org.Id), peer.RowId, &member.Id, &group.Id, actor); !errors.Is(err, ErrOrgLicenseExpired) {
		t.Fatalf("assign error = %v, want ErrOrgLicenseExpired", err)
	} else if orgUserErrorCode(err) != EntitlementCodeLicenseExpired {
		t.Fatalf("entitlement code = %q", orgUserErrorCode(err))
	}
	after := loadPeer(t, env.db, peer.RowId)
	if after.OrganizationId != org.Id || after.UserId != 0 || after.GroupId != 0 ||
		after.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("expired assign changed peer: %+v", after)
	}
	if p2CountAudits(t, env.db) != auditsBefore {
		t.Fatal("expired assign wrote audit rows")
	}
}

type p6HookLifecycle struct {
	*fakePeerLifecycle
	onGet    func(string)
	onStatus func(string)
	onDelete func(string)
}

func (f *p6HookLifecycle) PeerGetByGuid(guid string) (*PeerRegistration, error) {
	if f.onGet != nil {
		f.onGet(guid)
		f.onGet = nil
	}
	return f.fakePeerLifecycle.PeerGetByGuid(guid)
}

func (f *p6HookLifecycle) PeerStatus(guid string, disabled bool) (PeerMutationResult, error) {
	if f.onStatus != nil {
		f.onStatus(guid)
	}
	return f.fakePeerLifecycle.PeerStatus(guid, disabled)
}

func (f *p6HookLifecycle) PeerDelete(guid string) (PeerMutationResult, error) {
	if f.onDelete != nil {
		f.onDelete(guid)
	}
	return f.fakePeerLifecycle.PeerDelete(guid)
}

func TestP6PeerLifecycleScopeFencingAuditAndBatch(t *testing.T) {
	db := newPeerAdminTestDB(t)
	orgA := p6Org(t, db, "P6 Life A", model.OrganizationStatusEnabled)
	orgB := p6Org(t, db, "P6 Life B", model.OrganizationStatusEnabled)
	scopeA, _ := OrgScope(orgA.Id)
	scopeB, _ := OrgScope(orgB.Id)
	memberA := p6User(t, db, "p6-life-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	groupA := p6Group(t, db, "P6 Life Group A", orgA.Id)
	operator := testOperator()

	// Status read-back is fenced by GUID: a row whose GUID changed before the
	// short transaction is left unchanged and gets no success audit.
	t.Run("status guid fence", func(t *testing.T) {
		guid, newGuid := projectionGuid(0x61), projectionGuid(0x62)
		peer := &model.Peer{
			Id: "p6-fence-status", Uuid: projectionBase64Uuid(0x61), Guid: &guid,
			OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		fake := &fakePeerLifecycle{
			statusResult: PeerMutationApplied,
			getResults: map[string]*PeerRegistration{
				guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0x61), Status: 1},
			},
		}
		usePeerLifecycle(t, &p6HookLifecycle{
			fakePeerLifecycle: fake,
			onStatus: func(string) {
				if saved := loadPeer(t, db, peer.RowId); saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
					t.Errorf("HBBS status called after projection update: %+v", saved)
				}
			},
			onGet: func(string) {
				if err := db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).UpdateColumn("guid", newGuid).Error; err != nil {
					t.Errorf("change guid: %v", err)
				}
			},
		})
		if err := AllService.PeerService.SetHbbsStatusInScope(scopeA, peer.RowId, 1, operator); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("status fence error = %v, want record not found", err)
		}
		saved := loadPeer(t, db, peer.RowId)
		if saved.Guid == nil || *saved.Guid != newGuid || saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
			t.Fatalf("status fence changed projection: %+v", saved)
		}
		rows := p6AuditRows(db, t)
		last := rows[len(rows)-1]
		if last.Action != model.ServerAuditActionPeerStatus || last.Result == model.ServerAuditResultSuccess ||
			last.OrganizationId != orgA.Id {
			t.Fatalf("status fence audit = %+v, want non-success attributed to org A", last)
		}
	})

	// Network failure keeps the projection unchanged and records an unknown
	// best-effort entry with the peer's organization context.
	t.Run("status network failure", func(t *testing.T) {
		guid := projectionGuid(0x63)
		peer := &model.Peer{
			Id: "p6-net-status", Uuid: projectionBase64Uuid(0x63), Guid: &guid,
			OrganizationId: orgB.Id, MatchState: model.PeerMatchStateMatched,
		}
		mustCreatePeer(t, db, peer)
		fake := &fakePeerLifecycle{statusErr: errors.New("timeout")}
		usePeerLifecycle(t, fake)
		if err := AllService.PeerService.SetHbbsStatusInScope(scopeB, peer.RowId, 1, operator); err == nil {
			t.Fatal("network failure returned success")
		}
		saved := loadPeer(t, db, peer.RowId)
		if saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
			t.Fatalf("network failure changed projection: %+v", saved)
		}
		if len(fake.statusCalls) != 1 || len(fake.getCalls) != 0 {
			t.Fatalf("HBBS calls = status %d get %d", len(fake.statusCalls), len(fake.getCalls))
		}
		rows := p6AuditRows(db, t)
		last := rows[len(rows)-1]
		if last.Action != model.ServerAuditActionPeerStatus || last.Result != model.ServerAuditResultUnknown ||
			last.OrganizationId != orgB.Id {
			t.Fatalf("network failure audit = %+v, want unknown org B", last)
		}
	})

	// Delete reconcile clears owner/group/assignment, preserves org/history and
	// audits in the same transaction; an already reconciled retry is idempotent
	// with no HBBS command and no new audit.
	t.Run("delete reconcile idempotent", func(t *testing.T) {
		guid := projectionGuid(0x64)
		peer := &model.Peer{
			Id: "p6-delete-peer", Uuid: projectionBase64Uuid(0x64), Guid: &guid,
			OrganizationId: orgA.Id, UserId: memberA.Id, GroupId: groupA.Id,
			AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched,
			HbbsOnline: true, LastHbbsSeen: 500, HbbsStatus: statusPtr(1), HbbsStatusAt: 400,
			Alias: "keep alias", Note: "keep note",
		}
		mustCreatePeer(t, db, peer)
		fake := &fakePeerLifecycle{}
		usePeerLifecycle(t, &p6HookLifecycle{
			fakePeerLifecycle: fake,
			onDelete: func(string) {
				if saved := loadPeer(t, db, peer.RowId); saved.MatchState != model.PeerMatchStateMatched ||
					saved.UserId != memberA.Id || saved.GroupId != groupA.Id {
					t.Errorf("HBBS delete called after projection reconcile: %+v", saved)
				}
			},
		})
		beforeAudits := len(p6AuditRows(db, t))
		outcome, err := AllService.PeerService.DeleteDeviceInScope(scopeA, peer.RowId, operator)
		if err != nil || outcome.Result != PeerDeleteResultDeleted {
			t.Fatalf("delete = %+v, %v", outcome, err)
		}
		saved := loadPeer(t, db, peer.RowId)
		if saved.OrganizationId != orgA.Id || saved.UserId != 0 || saved.GroupId != 0 ||
			saved.AssignmentState != model.PeerAssignmentStateNone ||
			saved.MatchState != model.PeerMatchStateRegistrationGone ||
			saved.HbbsOnline || saved.LastHbbsSeen != 0 || saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 ||
			saved.Alias != "keep alias" || saved.Note != "keep note" {
			t.Fatalf("delete reconcile = %+v", saved)
		}
		rows := p6AuditRows(db, t)
		if len(rows) != beforeAudits+1 || rows[len(rows)-1].Action != model.ServerAuditActionPeerDelete ||
			rows[len(rows)-1].Result != model.ServerAuditResultSuccess ||
			rows[len(rows)-1].OrganizationId != orgA.Id {
			t.Fatalf("delete audit = %+v", rows[len(rows)-1])
		}
		calls := len(fake.deleteCalls)
		outcome, err = AllService.PeerService.DeleteDeviceInScope(scopeA, peer.RowId, operator)
		if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
			t.Fatalf("repeat delete = %+v, %v", outcome, err)
		}
		if len(fake.deleteCalls) != calls || len(p6AuditRows(db, t)) != beforeAudits+1 {
			t.Fatal("repeat delete sent a command or wrote a duplicate audit")
		}
	})

	// Scoped operations treat foreign and missing rows alike with no HBBS call
	// and no row change.
	t.Run("scope foreign and missing", func(t *testing.T) {
		peerB := p6MatchedPeer(t, db, "p6-life-foreign", 0x65, orgB.Id, 0, 0)
		fake := &fakePeerLifecycle{}
		usePeerLifecycle(t, fake)
		if err := AllService.PeerService.SetHbbsStatusInScope(scopeA, peerB.RowId, 1, operator); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign status error = %v", err)
		}
		if _, err := AllService.PeerService.DeleteDeviceInScope(scopeA, peerB.RowId, operator); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("foreign delete error = %v", err)
		}
		if len(fake.statusCalls) != 0 || len(fake.deleteCalls) != 0 || len(fake.getCalls) != 0 {
			t.Fatalf("foreign scope reached HBBS: %+v", fake)
		}
		saved := loadPeer(t, db, peerB.RowId)
		if saved.MatchState != model.PeerMatchStateMatched || saved.OrganizationId != orgB.Id {
			t.Fatalf("foreign scope changed peer: %+v", saved)
		}
	})

	// Flag-on batch pre-validation rejects a mixed/foreign/missing batch before
	// any HBBS call; a valid batch keeps the per-row outcome shape.
	t.Run("batch prevalidation", func(t *testing.T) {
		first := p6MatchedPeer(t, db, "p6-batch-a1", 0x66, orgA.Id, 0, 0)
		second := p6MatchedPeer(t, db, "p6-batch-a2", 0x67, orgA.Id, 0, 0)
		foreign := p6MatchedPeer(t, db, "p6-batch-b", 0x68, orgB.Id, 0, 0)
		fake := &fakePeerLifecycle{}
		usePeerLifecycle(t, fake)
		beforeAudits := len(p6AuditRows(db, t))
		if _, err := AllService.PeerService.BatchDeleteDevicesInScope(scopeA,
			[]uint{first.RowId, foreign.RowId, 999999}, operator); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("invalid batch error = %v, want record not found", err)
		}
		if len(fake.deleteCalls) != 0 || len(fake.getCalls) != 0 || len(p6AuditRows(db, t)) != beforeAudits {
			t.Fatalf("invalid batch reached HBBS or wrote audit: calls=%d audits=%d", len(fake.deleteCalls), len(p6AuditRows(db, t))-beforeAudits)
		}
		for _, row := range []*model.Peer{first, second, foreign} {
			if saved := loadPeer(t, db, row.RowId); saved.MatchState != model.PeerMatchStateMatched {
				t.Fatalf("invalid batch changed row %d: %+v", row.RowId, saved)
			}
		}
		outcomes, err := AllService.PeerService.BatchDeleteDevicesInScope(scopeA, []uint{first.RowId, second.RowId}, operator)
		if err != nil || len(outcomes) != 2 {
			t.Fatalf("valid batch = %+v, %v", outcomes, err)
		}
		for _, outcome := range outcomes {
			if outcome.Result != PeerDeleteResultDeleted {
				t.Fatalf("valid batch outcome = %+v", outcome)
			}
		}
		if len(fake.deleteCalls) != 2 {
			t.Fatalf("valid batch HBBS deletes = %d, want 2", len(fake.deleteCalls))
		}
		rows := p6AuditRows(db, t)
		if len(rows) != beforeAudits+2 || rows[len(rows)-1].OrganizationId != orgA.Id {
			t.Fatalf("valid batch audits = %+v", rows[beforeAudits:])
		}
	})
}

func TestP6PeerUpdateAllowlistsAndAudit(t *testing.T) {
	db := newPeerAdminTestDB(t)
	orgA := p6Org(t, db, "P6 Update A", model.OrganizationStatusEnabled)
	orgB := p6Org(t, db, "P6 Update B", model.OrganizationStatusEnabled)
	scopeA, _ := OrgScope(orgA.Id)
	scopeB, _ := OrgScope(orgB.Id)
	p6EnableOrgs(t, true)
	userA := p6User(t, db, "p6-update-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	groupA := p6Group(t, db, "P6 Update Group A", orgA.Id)
	guid, forgedGuid := projectionGuid(0x71), projectionGuid(0x72)
	peer := &model.Peer{
		Id: "p6-update-peer", Uuid: projectionBase64Uuid(0x71), Guid: &guid,
		OrganizationId: orgA.Id, UserId: userA.Id, GroupId: groupA.Id,
		AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched,
		Hostname: "old-host", Cpu: "old-cpu", Alias: "old-alias", Note: "old-note",
	}
	mustCreatePeer(t, db, peer)
	if err := AllService.PeerService.Update(&model.Peer{
		RowId: peer.RowId, Hostname: "new-host", OrganizationId: orgB.Id, UserId: 99, GroupId: 99,
		AssignmentState: model.PeerAssignmentStateNone, MatchState: model.PeerMatchStateQuarantined,
		Guid: &forgedGuid, Alias: "forged", Note: "forged", Id: "forged", Uuid: "forged",
	}); err != nil {
		t.Fatalf("generic update: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Hostname != "new-host" || saved.OrganizationId != orgA.Id || saved.UserId != userA.Id ||
		saved.GroupId != groupA.Id || saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.MatchState != model.PeerMatchStateMatched || saved.Guid == nil || *saved.Guid != guid ||
		saved.Alias != "old-alias" || saved.Note != "old-note" || saved.Id != peer.Id || saved.Uuid != peer.Uuid {
		t.Fatalf("generic update wrote protected columns: %+v", saved)
	}
	hostname := "admin-host"
	if err := AllService.PeerService.UpdateAdminInScope(scopeA, &model.Peer{RowId: peer.RowId, Cpu: "new-cpu", OrganizationId: orgB.Id},
		&hostname, nil, nil, nil, testOperator()); err != nil {
		t.Fatalf("scoped admin update: %v", err)
	}
	saved = loadPeer(t, db, peer.RowId)
	if saved.OrganizationId != orgA.Id || saved.Cpu != "new-cpu" || saved.Hostname != "admin-host" {
		t.Fatalf("scoped admin update = %+v", saved)
	}
	rows := p6AuditRows(db, t)
	last := rows[len(rows)-1]
	if last.Action != model.ServerAuditActionPeerMetadataUpdate || last.Result != model.ServerAuditResultSuccess ||
		last.OrganizationId != orgA.Id {
		t.Fatalf("metadata audit = %+v, want success org A", last)
	}
	if err := AllService.PeerService.UpdateAdminInScope(scopeB, &model.Peer{RowId: peer.RowId},
		&hostname, nil, nil, nil, testOperator()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign admin update error = %v", err)
	}
	saved = loadPeer(t, db, peer.RowId)
	if saved.Hostname != "admin-host" {
		t.Fatalf("foreign admin update changed row: %+v", saved)
	}
}
