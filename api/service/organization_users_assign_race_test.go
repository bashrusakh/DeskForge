package service

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"rustdesk-server/api/model"
)

func waitRaceClosed(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func waitRaceDone(t *testing.T, ch <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
		return nil
	}
}

func assertRaceDidNotComplete(t *testing.T, ch <-chan error, label string) {
	t.Helper()
	select {
	case err := <-ch:
		t.Fatalf("%s completed while the lock was held: %v", label, err)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestOrgUserAssignDeleteRaceAcrossEngines proves the shared user-before-peer
// lock order with two real transactions: permanent delete versus AssignDevice.
func TestOrgUserAssignDeleteRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true

			t.Run("delete wins", func(t *testing.T) {
				org := env.createOrg("AssignRace Delete "+spec.name, 0)
				admin := env.createUser("assign-race-delete-admin-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("assign-race-delete-target-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				peer := managedPeer(0x71)
				peer.UserId = target.Id
				peer.AssignmentState = model.PeerAssignmentStateUnverified
				mustCreatePeer(t, db, peer)

				locked := make(chan struct{})
				release := make(chan struct{})
				var lockOnce, releaseOnce sync.Once
				unlock := func() { releaseOnce.Do(func() { close(release) }) }
				defer unlock()
				prevDelete := deleteOrgUserAfterTargetLockTestHook
				deleteOrgUserAfterTargetLockTestHook = func() {
					lockOnce.Do(func() { close(locked) })
					<-release
				}
				t.Cleanup(func() { deleteOrgUserAfterTargetLockTestHook = prevDelete })

				deleteDone := make(chan error, 1)
				go func() {
					deleteDone <- DeleteOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserDeleteInput{
						Id: target.Id, Permanent: true,
					})
				}()
				waitRaceClosed(t, locked, "delete target-user lock")

				assignDone := make(chan error, 1)
				go func() {
					_, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(target.Id), nil, admin)
					assignDone <- err
				}()
				assertRaceDidNotComplete(t, assignDone, "AssignDevice")
				unlock()
				if err := waitRaceDone(t, deleteDone, "delete"); err != nil {
					t.Fatalf("delete winner failed: %v", err)
				}
				if err := waitRaceDone(t, assignDone, "AssignDevice"); !errors.Is(err, ErrPeerAssignUserNotFound) {
					t.Fatalf("loser AssignDevice error = %v, want ErrPeerAssignUserNotFound", err)
				}
				var users int64
				if err := db.Model(&model.User{}).Where("id = ?", target.Id).Count(&users).Error; err != nil {
					t.Fatal(err)
				}
				if users != 0 {
					t.Fatalf("deleted target still exists: count=%d", users)
				}
				saved := loadPeer(t, db, peer.RowId)
				if saved.UserId != 0 || saved.AssignmentState == model.PeerAssignmentStateVerified {
					t.Fatalf("peer left a dangling assignment after delete: %+v", saved)
				}
			})

			t.Run("assign wins", func(t *testing.T) {
				org := env.createOrg("AssignRace Assign "+spec.name, 0)
				admin := env.createUser("assign-race-wins-admin-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("assign-race-wins-target-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				peer := managedPeer(0x72)
				mustCreatePeer(t, db, peer)

				locked := make(chan struct{})
				release := make(chan struct{})
				var lockOnce, releaseOnce sync.Once
				unlock := func() { releaseOnce.Do(func() { close(release) }) }
				defer unlock()
				prevAssign := assignDeviceAfterUserLockTestHook
				assignDeviceAfterUserLockTestHook = func() {
					lockOnce.Do(func() { close(locked) })
					<-release
				}
				t.Cleanup(func() { assignDeviceAfterUserLockTestHook = prevAssign })

				assignDone := make(chan error, 1)
				go func() {
					_, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(target.Id), nil, admin)
					assignDone <- err
				}()
				waitRaceClosed(t, locked, "assign target-user lock")

				deleteDone := make(chan error, 1)
				go func() {
					deleteDone <- DeleteOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserDeleteInput{
						Id: target.Id, Permanent: true,
					})
				}()
				assertRaceDidNotComplete(t, deleteDone, "delete")
				unlock()
				if err := waitRaceDone(t, assignDone, "AssignDevice"); err != nil {
					t.Fatalf("assign winner failed: %v", err)
				}
				if err := waitRaceDone(t, deleteDone, "delete"); !errors.Is(err, ErrOrgUserVerifiedAssignment) {
					t.Fatalf("loser delete error = %v, want ErrOrgUserVerifiedAssignment", err)
				}
				var user model.User
				if err := db.First(&user, target.Id).Error; err != nil {
					t.Fatalf("target was deleted after assign won: %v", err)
				}
				saved := loadPeer(t, db, peer.RowId)
				if saved.UserId != target.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
					t.Fatalf("peer assignment = %+v, want verified owner %d", saved, target.Id)
				}
			})
		})
	}
}

// TestOrgUserCliAssignDeleteRaceAcrossEngines proves the CLI transaction takes
// the token->user-primary-key->peer lock order and serializes with permanent
// delete in both winner orders.
func TestOrgUserCliAssignDeleteRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			env.svc.Now = func() time.Time { return time.Now().UTC() }

			// CLI wins: the CLI holds the target account row lock while delete
			// waits; delete then sees the verified assignment and refuses.
			org := env.createOrg("CliRace Org "+spec.name, 0)
			admin := env.createUser("cli-race-admin-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			target := env.createUser("cli-race-target-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			peer := managedPeer(0x73)
			mustCreatePeer(t, db, peer)
			lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
				peer.Id: {Guid: *peer.Guid, Id: peer.Id, Uuid: projectionHexUuid(0x73), Status: 1},
			}}
			lookup.grantDeployReceipt(t, *peer.Guid, org.Id)
			AllService.PeerService.ClaimLookup = lookup
			token := &model.DeviceApiToken{
				Name: "cli-race-token", TokenHash: strings.Repeat("7", 64),
				Scopes: model.DeviceTokenScopeDevicesWrite, OrganizationId: org.Id,
			}
			if err := db.Create(token).Error; err != nil {
				t.Fatal(err)
			}
			now := time.Now().Unix()
			if err := db.Create(&model.DeviceDeployment{
				Id: peer.Id, UuidHex: projectionHexUuid(0x73), PkHex: strings.Repeat("0", 64),
				TokenId: token.Id, OrganizationId: org.Id,
				ExpiresAt: now + 3600, ConsumedAt: now,
			}).Error; err != nil {
				t.Fatal(err)
			}

			locked := make(chan struct{})
			release := make(chan struct{})
			var lockOnce, releaseOnce sync.Once
			unlock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unlock()
			prevCli := deviceCliAfterTargetUserLockTestHook
			deviceCliAfterTargetUserLockTestHook = func() {
				lockOnce.Do(func() { close(locked) })
				<-release
			}
			t.Cleanup(func() { deviceCliAfterTargetUserLockTestHook = prevCli })

			cliDone := make(chan error, 1)
			go func() {
				result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
					Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(target.Username),
				}, token.Id)
				if joined := strings.Join(result.Lines, ","); joined != "user_name: assigned" {
					cliDone <- fmt.Errorf("unexpected CLI lines %q", joined)
					return
				}
				cliDone <- nil
			}()
			waitRaceClosed(t, locked, "CLI target-user lock")

			deleteDone := make(chan error, 1)
			go func() {
				deleteDone <- DeleteOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserDeleteInput{
					Id: target.Id, Permanent: true,
				})
			}()
			assertRaceDidNotComplete(t, deleteDone, "delete")
			unlock()
			if err := waitRaceDone(t, cliDone, "CLI assign"); err != nil {
				t.Fatalf("CLI winner failed: %v", err)
			}
			if err := waitRaceDone(t, deleteDone, "delete"); !errors.Is(err, ErrOrgUserVerifiedAssignment) {
				t.Fatalf("loser delete error = %v, want ErrOrgUserVerifiedAssignment", err)
			}
			var users int64
			if err := db.Model(&model.User{}).Where("id = ?", target.Id).Count(&users).Error; err != nil || users != 1 {
				t.Fatalf("target user count = %d, err = %v", users, err)
			}
			saved := loadPeer(t, db, peer.RowId)
			if saved.UserId != target.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
				t.Fatalf("peer assignment = %+v, want verified owner %d", saved, target.Id)
			}
			var audits []model.ServerAudit
			if err := db.Where("action = ?", model.ServerAuditActionDeviceCli).Find(&audits).Error; err != nil {
				t.Fatal(err)
			}
			if len(audits) != 1 || audits[0].OrganizationId != org.Id {
				t.Fatalf("CLI audits = %+v, want one with organization %d", audits, org.Id)
			}

			// Delete wins: delete holds the target account row lock; the CLI
			// must wait without a secondary-index deadlock and then answer as
			// user-not-found without writing a dangling assignment.
			t.Run("delete wins", func(t *testing.T) {
				org := env.createOrg("CliDeleteRace Org "+spec.name, 0)
				admin := env.createUser("cli-delete-race-admin-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("cli-delete-race-target-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				peer := managedPeer(0x74)
				mustCreatePeer(t, db, peer)
				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
					peer.Id: {Guid: *peer.Guid, Id: peer.Id, Uuid: projectionHexUuid(0x74), Status: 1},
				}}
				lookup.grantDeployReceipt(t, *peer.Guid, org.Id)
				AllService.PeerService.ClaimLookup = lookup
				token := &model.DeviceApiToken{
					Name: "cli-delete-race-token", TokenHash: strings.Repeat("9", 64),
					Scopes: model.DeviceTokenScopeDevicesWrite, OrganizationId: org.Id,
				}
				if err := db.Create(token).Error; err != nil {
					t.Fatal(err)
				}
				now := time.Now().Unix()
				if err := db.Create(&model.DeviceDeployment{
					Id: peer.Id, UuidHex: projectionHexUuid(0x74), PkHex: strings.Repeat("0", 64),
					TokenId: token.Id, OrganizationId: org.Id,
					ExpiresAt: now + 3600, ConsumedAt: now,
				}).Error; err != nil {
					t.Fatal(err)
				}

				locked := make(chan struct{})
				release := make(chan struct{})
				var lockOnce, releaseOnce sync.Once
				unlock := func() { releaseOnce.Do(func() { close(release) }) }
				defer unlock()
				prevDelete := deleteOrgUserAfterTargetLockTestHook
				deleteOrgUserAfterTargetLockTestHook = func() {
					lockOnce.Do(func() { close(locked) })
					<-release
				}
				t.Cleanup(func() { deleteOrgUserAfterTargetLockTestHook = prevDelete })

				deleteDone := make(chan error, 1)
				go func() {
					deleteDone <- DeleteOrgUserAudited(db, admin.Id, env.scope(org.Id), OrgUserDeleteInput{
						Id: target.Id, Permanent: true,
					})
				}()
				waitRaceClosed(t, locked, "delete target-user lock")

				cliDone := make(chan string, 1)
				go func() {
					result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
						Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(target.Username),
					}, token.Id)
					cliDone <- strings.Join(result.Lines, ",")
				}()
				select {
				case got := <-cliDone:
					t.Fatalf("CLI completed while delete held target lock: %s", got)
				case <-time.After(200 * time.Millisecond):
				}
				unlock()
				if err := waitRaceDone(t, deleteDone, "delete"); err != nil {
					t.Fatalf("delete winner failed: %v", err)
				}
				var lines string
				select {
				case lines = <-cliDone:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for CLI loser")
				}
				if lines != "user_name: user not found" {
					t.Fatalf("CLI loser lines = %q, want user_name: user not found", lines)
				}
				var users int64
				if err := db.Model(&model.User{}).Where("id = ?", target.Id).Count(&users).Error; err != nil || users != 0 {
					t.Fatalf("deleted target users = %d, err = %v", users, err)
				}
				saved := loadPeer(t, db, peer.RowId)
				if saved.UserId != 0 || saved.AssignmentState == model.PeerAssignmentStateVerified {
					t.Fatalf("peer left a dangling assignment after delete: %+v", saved)
				}
				var audits []model.ServerAudit
				if err := db.Where("action = ? AND organization_id = ?",
					model.ServerAuditActionDeviceCli, org.Id).Find(&audits).Error; err != nil {
					t.Fatal(err)
				}
				if len(audits) != 1 || audits[0].OrganizationId != org.Id ||
					audits[0].Result != model.ServerAuditResultFailure ||
					!strings.Contains(audits[0].Context, "cli_result=failed") ||
					!strings.Contains(audits[0].Context, "cause=org_denied") ||
					!strings.Contains(audits[0].Context, "token_id=") ||
					strings.Contains(audits[0].Context, target.Username) {
					t.Fatalf("CLI delete-wins audit = %+v", audits)
				}
			})
		})
	}
}
