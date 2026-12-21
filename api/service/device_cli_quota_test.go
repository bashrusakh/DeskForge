package service

import (
	"strings"
	"testing"

	"rustdesk-server/api/model"
)

// TestDeviceCliAssignmentRespectsQuotas proves the stock-client CLI assignment
// path charges the same managed_devices/assignments quotas as the admin
// assignment, and that a rejection writes nothing to the device.
func TestDeviceCliAssignmentRespectsQuotas(t *testing.T) {
	env := newQuotaTestEnv(t)
	if err := env.db.AutoMigrate(&model.DeviceGroup{}, &model.ServerAudit{}); err != nil {
		t.Fatalf("migrate CLI tables: %v", err)
	}
	db := env.db
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	peer := seedDeviceCliPeer(t, db, lookup, 0x51)
	owner := mustCreateUser(t, db, "quota-owner")

	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 1,
		model.LicenseQuotaAssignments:    5,
	})
	// One managed device already occupies the single managed_devices slot.
	if err := db.Create(&model.Peer{
		Id: "managed", Uuid: "uuid-managed", UserId: owner.Id,
		AssignmentState: model.PeerAssignmentStateVerified,
	}).Error; err != nil {
		t.Fatal(err)
	}

	assign := func() DeviceCliResult {
		return AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id:       peer.Id,
			Uuid:     peer.Uuid,
			UserName: cliString(owner.Username),
		}, 1)
	}

	result := assign()
	assertDeviceCliLines(t, result, []string{"device: quota exceeded", "user_name: aborted"})
	if after := loadPeer(t, db, peer.RowId); after.UserId != 0 || after.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("over-quota CLI request changed the device: %+v", after)
	}
	rows := deviceCliAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1 rejection entry", len(rows))
	}
	if !strings.Contains(rows[0].Context, "quota") {
		t.Fatalf("rejection audit context = %q, want the quota cause", rows[0].Context)
	}

	// One more managed slot makes the same request succeed.
	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 2,
		model.LicenseQuotaAssignments:    5,
	})
	result = assign()
	assertDeviceCliLines(t, result, []string{"user_name: assigned"})
	if after := loadPeer(t, db, peer.RowId); after.UserId != owner.Id ||
		after.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("in-quota CLI request was not stored: %+v", after)
	}
}

// TestDeviceCliClearNeedsNoQuota: releasing an owner consumes no new quota, so
// it must succeed even when every managed slot is taken.
func TestDeviceCliClearNeedsNoQuota(t *testing.T) {
	env := newQuotaTestEnv(t)
	if err := env.db.AutoMigrate(&model.ServerAudit{}); err != nil {
		t.Fatalf("migrate audit table: %v", err)
	}
	db := env.db
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	peer := seedDeviceCliPeer(t, db, lookup, 0x52)
	owner := mustCreateUser(t, db, "quota-owner")
	if err := db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).
		UpdateColumns(map[string]any{"user_id": owner.Id, "assignment_state": model.PeerAssignmentStateVerified}).Error; err != nil {
		t.Fatal(err)
	}

	env.proLicense(t, nil, map[string]uint64{
		model.LicenseQuotaManagedDevices: 1,
		model.LicenseQuotaAssignments:    1,
	})

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:       peer.Id,
		Uuid:     peer.Uuid,
		UserName: cliString(""),
	}, 1)
	assertDeviceCliLines(t, result, []string{"user_name: cleared"})
	if after := loadPeer(t, db, peer.RowId); after.UserId != 0 {
		t.Fatalf("cleared CLI request kept the owner: %+v", after)
	}
}
