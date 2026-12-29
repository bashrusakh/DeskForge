package service

import (
	"strings"
	"testing"

	"rustdesk-server/api/model"
)

func TestDeviceCliQuotaPrecheckRequiresLockedPeerScope(t *testing.T) {
	env := newQuotaTestEnv(t)
	if err := env.db.AutoMigrate(
		&model.Organization{}, &model.DeviceGroup{}, &model.DeviceApiToken{}, &model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate CLI oracle tables: %v", err)
	}
	Config.App.OrganizationsEnabled = true
	orgA := &model.Organization{Name: "Quota Oracle A", Status: model.OrganizationStatusEnabled}
	orgB := &model.Organization{Name: "Quota Oracle B", Status: model.OrganizationStatusEnabled}
	for _, org := range []*model.Organization{orgA, orgB} {
		if err := env.db.Create(org).Error; err != nil {
			t.Fatal(err)
		}
	}
	groupB := &model.DeviceGroup{Name: "quota-oracle-b", OrganizationId: orgB.Id}
	if err := env.db.Create(groupB).Error; err != nil {
		t.Fatal(err)
	}
	userA := &model.User{
		Username: "quota-oracle-a", Role: model.RoleSelfService,
		OrganizationId: orgA.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := env.db.Create(userA).Error; err != nil {
		t.Fatal(err)
	}
	token := &model.DeviceApiToken{
		Name: "quota-oracle-token", TokenHash: strings.Repeat("5", 64),
		Scopes: model.DeviceTokenScopeDevicesWrite, OrganizationId: orgA.Id,
	}
	if err := env.db.Create(token).Error; err != nil {
		t.Fatal(err)
	}
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 1,
		model.LicenseQuotaAssignments:    1,
	})
	register := func(peer *model.Peer, seed byte) {
		lookup.registrations[peer.Id] = PeerRegistration{
			Guid: *peer.Guid, Id: peer.Id, Uuid: projectionHexUuid(seed), Status: 1,
		}
	}
	filler := managedPeer(0x71)
	filler.UserId, filler.AssignmentState = userA.Id, model.PeerAssignmentStateVerified
	mustCreatePeer(t, env.db, filler)
	foreign := managedPeer(0x72)
	foreign.GroupId, foreign.AssignmentState = groupB.Id, model.PeerAssignmentStateNone
	mustCreatePeer(t, env.db, foreign)
	register(foreign, 0x72)
	unreceipted := managedPeer(0x73)
	mustCreatePeer(t, env.db, unreceipted)
	register(unreceipted, 0x73)
	lookup.grantDeployReceipt(t, *unreceipted.Guid, orgB.Id)
	allowed := managedPeer(0x74)
	mustCreatePeer(t, env.db, allowed)
	register(allowed, 0x74)
	lookup.grantDeployReceipt(t, *allowed.Guid, orgA.Id)

	for _, tc := range []struct {
		name string
		peer *model.Peer
	}{
		{"foreign group peer", foreign},
		{"unreceipted peer", unreceipted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
				Id: tc.peer.Id, Uuid: tc.peer.Uuid, UserName: cliString(userA.Username),
			}, token.Id)
			assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
			if saved := loadPeer(t, env.db, tc.peer.RowId); saved.UserId != tc.peer.UserId ||
				saved.GroupId != tc.peer.GroupId || saved.AssignmentState != tc.peer.AssignmentState {
				t.Fatalf("denied quota-precheck request changed peer: %+v", saved)
			}
			audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
			if audit.OrganizationId != orgA.Id || audit.Result != model.ServerAuditResultFailure ||
				audit.ObjectGuid != nil || !strings.Contains(audit.Context, "cause=registration_not_found") {
				t.Fatalf("denied quota-precheck audit = %+v", audit)
			}
		})
	}

	// The allowed peer still reaches the quota precheck and is rejected there.
	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: allowed.Id, Uuid: allowed.Uuid, UserName: cliString(userA.Username),
	}, token.Id)
	assertDeviceCliLines(t, result, []string{"device: quota exceeded", "user_name: aborted"})
	if saved := loadPeer(t, env.db, allowed.RowId); saved.UserId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("over-quota allowed peer changed: %+v", saved)
	}
}
