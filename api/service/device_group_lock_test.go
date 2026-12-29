package service

import (
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

func deviceGroupTestLocksUpdate(tx *gorm.DB) bool {
	locking, ok := tx.Statement.Clauses["FOR"].Expression.(clause.Locking)
	return ok && locking.Strength == clause.LockingStrengthUpdate
}

func TestDeviceGroupDeleteAndCliAssignmentLockGroupBeforePeerWrite(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	org := env.createOrg("Group Lock Org", 0)
	user := env.createUser("group-lock-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	admin := env.createUser("group-lock-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	token, _ := orgAccessToken(t, env, org.Id, "group-lock-token")
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup

	var seq, groupLockSeq, peerUpdateSeq int
	recording := false
	reset := func() {
		seq, groupLockSeq, peerUpdateSeq = 0, 0, 0
		recording = true
	}
	assertGroupLockedBeforePeerWrite := func(t *testing.T, label string) {
		t.Helper()
		if groupLockSeq == 0 || peerUpdateSeq == 0 || peerUpdateSeq <= groupLockSeq {
			t.Fatalf("%s groupLockSeq=%d peerUpdateSeq=%d, want group locked before peer write", label, groupLockSeq, peerUpdateSeq)
		}
	}
	const queryCallback = "test:device_group_lock_order_query"
	const updateCallback = "test:device_group_lock_order_update"
	if err := env.db.Callback().Query().Before("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		if !recording {
			return
		}
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "device_groups" && deviceGroupTestLocksUpdate(tx) {
			seq++
			if groupLockSeq == 0 {
				groupLockSeq = seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
		if !recording {
			return
		}
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "peers" {
			seq++
			if peerUpdateSeq == 0 {
				peerUpdateSeq = seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = env.db.Callback().Query().Remove(queryCallback)
		_ = env.db.Callback().Update().Remove(updateCallback)
	})

	t.Run("delete locks group before peer write", func(t *testing.T) {
		group := mustCreateDeviceGroupInOrg(t, env.db, "group-lock-delete", org.Id)
		peer := managedPeer(0x91)
		peer.UserId, peer.GroupId = user.Id, group.Id
		peer.AssignmentState = model.PeerAssignmentStateVerified
		mustCreatePeer(t, env.db, peer)
		reset()
		err := AllService.GroupService.DeviceGroupDelete(group, admin)
		recording = false
		if err != nil {
			t.Fatalf("device group delete: %v", err)
		}
		assertGroupLockedBeforePeerWrite(t, "delete")
		if saved := loadPeer(t, env.db, peer.RowId); saved.GroupId != 0 {
			t.Fatalf("deleted group left peer group_id = %d", saved.GroupId)
		}
	})

	t.Run("admin assignment locks group before peer write", func(t *testing.T) {
		group := mustCreateDeviceGroupInOrg(t, env.db, "group-lock-admin-assign", org.Id)
		peer := managedPeer(0x93)
		mustCreatePeer(t, env.db, peer)
		reset()
		result, err := AllService.PeerService.AssignDevice(peer.RowId, nil, assignUint(group.Id), admin)
		recording = false
		if err != nil || result.GroupId != group.Id {
			t.Fatalf("assign device = %+v, %v; want group %d", result, err, group.Id)
		}
		assertGroupLockedBeforePeerWrite(t, "admin assign")
	})

	t.Run("cli assignment locks group before peer write", func(t *testing.T) {
		group := mustCreateDeviceGroupInOrg(t, env.db, "group-lock-assign", org.Id)
		peer := managedPeer(0x92)
		mustCreatePeer(t, env.db, peer)
		lookup.registrations[peer.Id] = PeerRegistration{
			Guid: *peer.Guid, Id: peer.Id, Uuid: projectionHexUuid(0x92), Status: 1,
		}
		lookup.grantDeployReceipt(t, *peer.Guid, org.Id)
		reset()
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString(group.Name),
		}, token.Id)
		recording = false
		assertDeviceCliLines(t, result, []string{"device_group_name: assigned"})
		assertGroupLockedBeforePeerWrite(t, "cli")
		if saved := loadPeer(t, env.db, peer.RowId); saved.GroupId != group.Id {
			t.Fatalf("CLI group assignment = %d, want %d", saved.GroupId, group.Id)
		}
		if err := AllService.GroupService.DeviceGroupDelete(group, admin); err != nil {
			t.Fatalf("delete assigned group: %v", err)
		}
		if saved := loadPeer(t, env.db, peer.RowId); saved.GroupId != 0 {
			t.Fatalf("group deletion after CLI assignment left dangling group_id = %d", saved.GroupId)
		}
	})
}
