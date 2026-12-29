package service

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func round4Must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func round4QueryAfter(t *testing.T, db *gorm.DB, name string, fn func(*gorm.DB)) {
	t.Helper()
	round4Must(t, db.Callback().Query().After("gorm:query").Register(name, fn))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func round4Env(t *testing.T, base time.Time, quotas map[string]uint64) (*orgUsersServiceEnv, *model.Organization, *model.DeviceApiToken, *fakePeerClaimLookup) {
	t.Helper()
	env, org, token, _ := newExpiryEnv(t, base, false)
	if quotas != nil {
		env.configureLicense(model.LicenseFeatureIDs(), quotas, base.Add(-48*time.Hour), base.Add(24*time.Hour))
		env.svc.invalidate()
	}
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	return env, org, token, lookup
}

func round4Table(tx *gorm.DB) string {
	if tx.Statement.Schema != nil {
		return tx.Statement.Schema.Table
	}
	return tx.Statement.Table
}

func round4GroupFixture(t *testing.T, base time.Time, seed byte) (*orgUsersServiceEnv, *model.Organization, *model.DeviceApiToken, *model.DeviceGroup, model.Peer) {
	t.Helper()
	env, org, token, lookup := round4Env(t, base, nil)
	owner := deviceOrgMemberUser(env, "group-owner", org.Id)
	group := mustCreateDeviceGroupInOrg(t, env.db, "group-target", org.Id)
	peer := createCliOrgPeer(t, env, lookup, seed, func(p *model.Peer) {
		p.UserId, p.AssignmentState = owner.Id, model.PeerAssignmentStateVerified
	})
	return env, org, token, group, peer
}

// TestDeployConsumeRechecksExpiryAfterPostLockReads advances the clock during
// the peer read after the token/deployment locks.
func TestDeployConsumeRechecksExpiryAfterPostLockReads(t *testing.T) {
	base := time.Date(2026, 4, 9, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                                string
		tokenExpires, rowExpires, advanceTo time.Time
	}{
		{"deployment expires", time.Time{}, base.Add(time.Minute), base.Add(time.Hour)},
		{"token expires", base.Add(time.Minute), base.Add(2 * time.Hour), base.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, org, token, _ := newExpiryEnv(t, base, false)
			seedDeployPolicy(t, env.db, true)
			if !tc.tokenExpires.IsZero() {
				round4Must(t, env.db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
					Update("expires_at", tc.tokenExpires.Unix()).Error)
			}
			row := &model.DeviceDeployment{
				Id: "clock-post-read-peer", UuidHex: deployUuidHex(0x75), PkHex: deployPkHex(0x75),
				TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: tc.rowExpires.Unix(),
			}
			round4Must(t, env.db.Create(row).Error)
			sawLock, advanced := false, false
			const name = "test:deploy_post_read_before_lock"
			round4Must(t, env.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
				if round4Table(tx) == "device_deployments" && deployLockLocksUpdate(tx) {
					sawLock = true
					return
				}
				if sawLock && !advanced && round4Table(tx) == "peers" {
					advanced = true
					env.now = tc.advanceTo
				}
			}))
			t.Cleanup(func() { _ = env.db.Callback().Query().Remove(name) })

			answer, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
			round4Must(t, err)
			if !sawLock || !advanced {
				t.Fatalf("sawLock=%v advanced=%v, want lock and post-lock peer read", sawLock, advanced)
			}
			assertNoConsumeGrant(t, answer, err, false)
			if stored := loadDeployment(t, env.db, row.Id); stored.ConsumedAt != 0 {
				t.Fatalf("expired-after-read deployment was consumed: %+v", stored)
			}
			if got := countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, ""); got != 0 {
				t.Fatalf("expired-after-read consume wrote %d audits", got)
			}
		})
	}
}

// TestDeviceCliQuotaRejectionRevalidatesScope revokes group-only attribution
// after the allowed scope precheck and before the quota result is exposed.
func TestDeviceCliQuotaRejectionRevalidatesScope(t *testing.T) {
	base := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	env, org, token, lookup := round4Env(t, base, map[string]uint64{
		model.LicenseQuotaUsers: 50, model.LicenseQuotaManagedDevices: 1, model.LicenseQuotaAssignments: 1,
	})
	owner := deviceOrgMemberUser(env, "quota-scope-owner", org.Id)
	group := mustCreateDeviceGroupInOrg(t, env.db, "quota-scope-group", org.Id)
	createCliOrgPeer(t, env, lookup, 0x61, func(p *model.Peer) {
		p.UserId, p.AssignmentState = owner.Id, model.PeerAssignmentStateVerified
	})
	peer := createCliOrgPeer(t, env, lookup, 0x62, func(p *model.Peer) {
		p.GroupId, p.AssignmentState = group.Id, model.PeerAssignmentStateNone
	})

	mutated := false
	round4QueryAfter(t, env.db, "test:cli_quota_scope_revoked", func(tx *gorm.DB) {
		if mutated || round4Table(tx) != "peers" || deviceGroupTestLocksUpdate(tx) ||
			!strings.Contains(tx.Statement.SQL.String(), "user_id") {
			return
		}
		mutated = true
		if err := env.db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).
			UpdateColumn("group_id", 0).Error; err != nil {
			t.Errorf("revoke group attribution: %v", err)
		}
	})
	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(owner.Username)}, token.Id)
	if !mutated {
		t.Fatal("group attribution revocation hook did not run")
	}
	assertDeviceCliLines(t, result, []string{"device: registration not found", "user_name: aborted"})
	if after := loadPeer(t, env.db, peer.RowId); after.UserId != 0 || after.GroupId != 0 || after.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("scope-revoked quota request changed peer: %+v", after)
	}
	audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
	if audit.OrganizationId != org.Id || audit.Result != model.ServerAuditResultFailure ||
		!strings.Contains(audit.Context, "cause=registration_not_found") || strings.Contains(audit.Context, "quota") {
		t.Fatalf("scope-revoked quota audit = %+v", audit)
	}
	allowed := createCliOrgPeer(t, env, lookup, 0x63, nil)
	lookup.grantDeployReceipt(t, *allowed.Guid, org.Id)
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{Id: allowed.Id, Uuid: allowed.Uuid, UserName: cliString(owner.Username)}, token.Id)
	assertDeviceCliLines(t, result, []string{"device: quota exceeded", "user_name: aborted"})
	if saved := loadPeer(t, env.db, allowed.RowId); saved.UserId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("over-quota allowed peer changed: %+v", saved)
	}
}

// TestDeviceCliQuotaFailsClosedOnGroupResolvedAfterCheck creates the requested
// group after the quota helper ran so its positive delta was never verified.
func TestDeviceCliQuotaFailsClosedOnGroupResolvedAfterCheck(t *testing.T) {
	base := time.Date(2026, 4, 11, 0, 0, 0, 0, time.UTC)
	env, org, token, lookup := round4Env(t, base, map[string]uint64{
		model.LicenseQuotaUsers: 50, model.LicenseQuotaManagedDevices: 1, model.LicenseQuotaAssignments: 5,
	})
	owner := deviceOrgMemberUser(env, "late-group-owner", org.Id)
	createCliOrgPeer(t, env, lookup, 0x64, func(p *model.Peer) {
		p.UserId, p.AssignmentState = owner.Id, model.PeerAssignmentStateVerified
	})
	peer := createCliOrgPeer(t, env, lookup, 0x65, nil)
	lookup.grantDeployReceipt(t, *peer.Guid, org.Id)

	const groupName = "created-after-quota-check"
	created := false
	round4QueryAfter(t, env.db, "test:cli_group_created_after_quota_check", func(tx *gorm.DB) {
		if created || round4Table(tx) != "device_groups" || deviceGroupTestLocksUpdate(tx) {
			return
		}
		if _, inTx := tx.Statement.ConnPool.(*sql.Tx); inTx {
			return
		}
		created = true
		group := &model.DeviceGroup{Name: groupName, OrganizationId: org.Id}
		if err := env.db.Create(group).Error; err != nil {
			t.Errorf("create late device group: %v", err)
		}
	})
	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString(groupName)}, token.Id)
	if !created {
		t.Fatal("late group creation hook did not run")
	}
	assertDeviceCliLines(t, result, []string{"device: assignment failed", "device_group_name: aborted"})
	if after := loadPeer(t, env.db, peer.RowId); after.UserId != peer.UserId ||
		after.GroupId != peer.GroupId || after.AssignmentState != peer.AssignmentState {
		t.Fatalf("over-quota late-group assignment changed peer: %+v", after)
	}
	audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
	if audit.OrganizationId != org.Id || audit.Result != model.ServerAuditResultFailure ||
		!strings.Contains(audit.Context, "cli_result=failed") {
		t.Fatalf("late-group failure audit = %+v", audit)
	}
	if got := countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess); got != 0 {
		t.Fatalf("late-group request wrote %d success audits", got)
	}
}

// TestDeviceCliFlagOffQuotaFailsClosedOnLateResolvedTargets covers the
// flag-off path where the quota helper cannot resolve a requested target and
// the locked transaction then resolves it to a positive quota delta.
func TestDeviceCliFlagOffQuotaFailsClosedOnLateResolvedTargets(t *testing.T) {
	base := time.Date(2026, 4, 14, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		lateTable  string
		lateUser   bool
		assignment func(owner *model.User, lateName string) DeviceCliAssignment
		wantLines  []string
	}{
		{
			name:      "late group with owner",
			lateTable: "device_groups",
			assignment: func(owner *model.User, lateName string) DeviceCliAssignment {
				return DeviceCliAssignment{
					UserName: cliString(owner.Username), DeviceGroupName: cliString(lateName),
				}
			},
			wantLines: []string{"device: assignment failed", "user_name: aborted", "device_group_name: aborted"},
		},
		{
			name:      "late user",
			lateTable: "users",
			lateUser:  true,
			assignment: func(_ *model.User, lateName string) DeviceCliAssignment {
				return DeviceCliAssignment{UserName: cliString(lateName)}
			},
			wantLines: []string{"device: assignment failed", "user_name: aborted"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, org, token, lookup := round4Env(t, base, map[string]uint64{
				model.LicenseQuotaUsers: 50, model.LicenseQuotaManagedDevices: 1, model.LicenseQuotaAssignments: 1,
			})
			env.cfg.App.OrganizationsEnabled = false
			owner := deviceOrgMemberUser(env, "flag-off-late-owner", org.Id)
			// Occupy both enforced quota slots.
			createCliOrgPeer(t, env, lookup, 0x68, func(p *model.Peer) {
				p.UserId, p.AssignmentState = owner.Id, model.PeerAssignmentStateVerified
			})
			peer := createCliOrgPeer(t, env, lookup, 0x69, nil)
			before := loadPeer(t, env.db, peer.RowId)

			lateName := "late-" + tc.lateTable
			created := false
			round4QueryAfter(t, env.db, "test:cli_flag_off_late_target", func(tx *gorm.DB) {
				if created || round4Table(tx) != tc.lateTable || deviceGroupTestLocksUpdate(tx) {
					return
				}
				if _, inTx := tx.Statement.ConnPool.(*sql.Tx); inTx {
					return
				}
				created = true
				if tc.lateUser {
					if err := env.db.Create(&model.User{
						Username: lateName, Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
					}).Error; err != nil {
						t.Errorf("create late user: %v", err)
					}
					return
				}
				if err := env.db.Create(&model.DeviceGroup{
					Name: lateName, OrganizationId: org.Id,
				}).Error; err != nil {
					t.Errorf("create late device group: %v", err)
				}
			})
			assignment := tc.assignment(owner, lateName)
			assignment.Id = peer.Id
			assignment.Uuid = peer.Uuid
			result := AllService.PeerService.AssignDeviceCli(assignment, token.Id)
			if !created {
				t.Fatal("late target creation hook did not run")
			}
			assertDeviceCliLines(t, result, tc.wantLines)
			if after := loadPeer(t, env.db, peer.RowId); after.UserId != before.UserId ||
				after.GroupId != before.GroupId || after.AssignmentState != before.AssignmentState {
				t.Fatalf("flag-off over-quota late-target assignment changed peer: %+v", after)
			}
			audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
			if audit.Result != model.ServerAuditResultFailure ||
				!strings.Contains(audit.Context, "cli_result=failed") {
				t.Fatalf("flag-off late-target failure audit = %+v", audit)
			}
			if got := countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess); got != 0 {
				t.Fatalf("flag-off late-target request wrote %d success audits", got)
			}
		})
	}
}

// TestDeviceCliLockingGroupQueryIsPrimaryKeyAnchored pins the non-locking
// name/org resolution and primary-key-anchored locking reads.
func TestDeviceCliLockingGroupQueryIsPrimaryKeyAnchored(t *testing.T) {
	base := time.Date(2026, 4, 12, 0, 0, 0, 0, time.UTC)
	env, _, token, group, peer := round4GroupFixture(t, base, 0x66)
	var lockingQueries []string
	round4QueryAfter(t, env.db, "test:cli_group_query_structure", func(tx *gorm.DB) {
		if round4Table(tx) == "device_groups" && deviceGroupTestLocksUpdate(tx) {
			lockingQueries = append(lockingQueries, tx.Statement.SQL.String())
		}
	})
	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString(group.Name)}, token.Id)
	assertDeviceCliLines(t, result, []string{"device_group_name: assigned"})
	if len(lockingQueries) == 0 {
		t.Fatal("CLI group assignment issued no locking device_groups query")
	}
	for _, sql := range lockingQueries {
		lower := strings.ToLower(sql)
		if !strings.Contains(lower, "where id =") || strings.Contains(lower, "organization_id") {
			t.Errorf("locking device_groups query is not primary-key anchored: %s", sql)
		}
	}
}

// TestDeviceCliGroupLockFailsClosedAfterConcurrentChange mutates the resolved
// group between the non-locking resolve and the primary-key lock.
func TestDeviceCliGroupLockFailsClosedAfterConcurrentChange(t *testing.T) {
	base := time.Date(2026, 4, 13, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		query string
		args  func(groupID, otherOrgID uint) []any
	}{
		{"rename", "UPDATE device_groups SET name = ? WHERE id = ?", func(g, _ uint) []any { return []any{"renamed-away", g} }},
		{"delete", "DELETE FROM device_groups WHERE id = ?", func(g, _ uint) []any { return []any{g} }},
		{"organization move", "UPDATE device_groups SET organization_id = ? WHERE id = ?", func(g, o uint) []any { return []any{o, g} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, token, group, peer := round4GroupFixture(t, base, 0x67)
			otherOrg := env.createOrg("Group Change Other Org", 0)
			mutated := false
			round4QueryAfter(t, env.db, "test:cli_group_concurrent_change", func(tx *gorm.DB) {
				if mutated || round4Table(tx) != "device_groups" || deviceGroupTestLocksUpdate(tx) {
					return
				}
				sqlTx, ok := tx.Statement.ConnPool.(*sql.Tx)
				if !ok {
					return
				}
				mutated = true
				if _, err := sqlTx.Exec(tc.query, tc.args(group.Id, otherOrg.Id)...); err != nil {
					t.Errorf("mutate group: %v", err)
				}
			})
			result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
				Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString(group.Name),
			}, token.Id)
			if !mutated {
				t.Fatal("concurrent group change hook did not run")
			}
			assertDeviceCliLines(t, result, []string{"device_group_name: device group not found"})
			if after := loadPeer(t, env.db, peer.RowId); after.UserId != peer.UserId ||
				after.GroupId != peer.GroupId || after.AssignmentState != peer.AssignmentState {
				t.Fatalf("concurrent group change changed peer: %+v", after)
			}
		})
	}
}
