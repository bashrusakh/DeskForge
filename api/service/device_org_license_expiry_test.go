package service

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newExpiryEnv(t *testing.T, base time.Time, memory bool) (*orgUsersServiceEnv, *model.Organization, *model.DeviceApiToken, time.Time) {
	t.Helper()
	var env *orgUsersServiceEnv
	if memory {
		env = newOrgUsersMemoryEnv(t)
		env.cfg.App.OrganizationsEnabled = true
		AllService.DeviceTokenService = &DeviceTokenService{}
		AllService.DeviceDeploymentService = &DeviceDeploymentService{}
		prevDeploy, prevToken := deviceDeployNow, deviceTokenNow
		t.Cleanup(func() { deviceDeployNow, deviceTokenNow = prevDeploy, prevToken })
	} else {
		env = newDeviceOrgTestEnv(t)
	}
	env.now = base
	deviceDeployNow = func() time.Time { return env.now }
	deviceTokenNow = func() time.Time { return env.now }
	org := env.createOrg("License expiry org", 0)
	token, _ := orgAccessToken(t, env, org.Id, "license-expiry-token")
	quotas := map[string]uint64{
		model.LicenseQuotaUsers:          50,
		model.LicenseQuotaManagedDevices: 50,
		model.LicenseQuotaAssignments:    50,
	}
	env.cfg.License.FreeQuotas = quotas
	expires := base.Add(24 * time.Hour)
	env.configureLicense(model.LicenseFeatureIDs(), quotas, base.Add(-48*time.Hour), expires)
	return env, org, token, expires
}

func expiryAfterGrace(expires time.Time) time.Time {
	return expires.Add(LicenseGracePeriod + time.Hour)
}

func applyLicenseState(t *testing.T, env *orgUsersServiceEnv, org *model.Organization, token *model.DeviceApiToken, base, expires time.Time, state string) (*model.DeviceApiToken, uint) {
	t.Helper()
	env.now = base
	switch state {
	case "grace":
		env.now = expires.Add(time.Hour)
	case "profile-off":
		env.now = expiryAfterGrace(expires)
		if err := env.svc.SetProfile(model.LicenseProfileOff, true); err != nil {
			t.Fatal(err)
		}
	case "flag-off":
		env.now = expiryAfterGrace(expires)
		env.cfg.App.OrganizationsEnabled = false
	case "org-zero":
		env.now = expiryAfterGrace(expires)
		zero, _ := orgAccessToken(t, env, 0, "zero-token")
		return zero, 0
	}
	return token, org.Id
}

func countAudit(t *testing.T, db *gorm.DB, action, result string) int64 {
	t.Helper()
	var count int64
	query := db.Model(&model.ServerAudit{}).Where("action = ?", action)
	if result != "" {
		query = query.Where("result = ?", result)
	}
	if err := query.Count(&count).Error; err != nil {
		t.Fatalf("count %s audits: %v", action, err)
	}
	return count
}

func countDeployRows(t *testing.T, db *gorm.DB, id string) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", id).Count(&count).Error; err != nil {
		t.Fatalf("count deployment %q: %v", id, err)
	}
	return count
}

func seedCliConsumedDeployment(t *testing.T, db *gorm.DB, peerID string, orgID uint, at time.Time) {
	t.Helper()
	if err := db.Create(&model.DeviceDeployment{
		Id: peerID, OrganizationId: orgID, ConsumedAt: at.Add(-time.Hour).Unix(),
		ExpiresAt: at.Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed consumed deployment for %q: %v", peerID, err)
	}
}

func TestDeviceOrgLicenseExpiryDeploy(t *testing.T) {
	base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	t.Run("expired blocks create and replace, allows repeat, registration and Auto mode", func(t *testing.T) {
		env, org, token, expires := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, true)
		lookup := &fakeDeployLookup{}
		env.now = expiryAfterGrace(expires)
		now := env.now.Unix()
		successBefore := countAudit(t, env.db, model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess)
		if got := AllService.DeviceDeploymentService.Deploy(
			"expired-new", deployUuidBase64(0x11), deployPkBase64(0x11), token, lookup,
		); got != DeviceDeployResultServerError {
			t.Fatalf("expired new deployment = %q, want SERVER_ERROR", got)
		}
		if countDeployRows(t, env.db, "expired-new") != 0 ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess) != successBefore {
			t.Fatal("expired new deployment wrote a row or success audit")
		}
		for _, tc := range []struct {
			name              string
			id                string
			consumed, expires int64
		}{
			{"consumed row", "replace-consumed", now - 3600, now + 3600},
			{"expired row", "replace-expired", 0, now - 3600},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := env.db.Create(&model.DeviceDeployment{
					Id: tc.id, UuidHex: deployUuidHex(0x21), PkHex: deployPkHex(0x21),
					TokenId: token.Id, OrganizationId: org.Id,
					ExpiresAt: tc.expires, ConsumedAt: tc.consumed,
				}).Error; err != nil {
					t.Fatal(err)
				}
				before := loadDeployment(t, env.db, tc.id)
				if got := AllService.DeviceDeploymentService.Deploy(
					tc.id, deployUuidBase64(0x22), deployPkBase64(0x22), token, lookup,
				); got != DeviceDeployResultServerError {
					t.Fatalf("expired replacement = %q, want SERVER_ERROR", got)
				}
				if !reflect.DeepEqual(loadDeployment(t, env.db, tc.id), before) ||
					countAudit(t, env.db, model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess) != successBefore {
					t.Fatal("expired replacement changed the row or wrote a success audit")
				}
			})
		}
		t.Run("idempotent live repeat", func(t *testing.T) {
			if err := env.db.Create(&model.DeviceDeployment{
				Id: "live-repeat", UuidHex: deployUuidHex(0x31), PkHex: deployPkHex(0x31),
				TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: now + 3600,
			}).Error; err != nil {
				t.Fatal(err)
			}
			before := loadDeployment(t, env.db, "live-repeat")
			if got := AllService.DeviceDeploymentService.Deploy(
				"live-repeat", deployUuidBase64(0x31), deployPkBase64(0x31), token, lookup,
			); got != DeviceDeployResultOK || !reflect.DeepEqual(loadDeployment(t, env.db, "live-repeat"), before) {
				t.Fatalf("idempotent live repeat = %q", got)
			}
		})
		t.Run("existing registration answer", func(t *testing.T) {
			member := deviceOrgMemberUser(env, "existing-reg-owner", org.Id)
			guid := projectionGuid(0x41)
			mustCreatePeer(t, env.db, &model.Peer{
				Id: "existing-reg", Uuid: projectionBase64Uuid(0x41), Guid: &guid,
				MatchState: model.PeerMatchStateMatched, UserId: member.Id,
				AssignmentState: model.PeerAssignmentStateVerified,
			})
			regLookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{
				"existing-reg": {Guid: guid, Id: "existing-reg", Uuid: deployUuidHex(0x41), Pk: deployPkHex(0x41)},
			}}
			if got := AllService.DeviceDeploymentService.Deploy(
				"existing-reg", deployUuidBase64(0x41), deployPkBase64(0x41), token, regLookup,
			); got != DeviceDeployResultOK || countDeployRows(t, env.db, "existing-reg") != 0 {
				t.Fatalf("existing registration answer = %q", got)
			}
		})
		t.Run("auto mode not enabled", func(t *testing.T) {
			if err := env.db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
				Update("require_deployment", false).Error; err != nil {
				t.Fatal(err)
			}
			if got := AllService.DeviceDeploymentService.Deploy(
				"auto-peer", deployUuidBase64(0x51), deployPkBase64(0x51), token, lookup,
			); got != DeviceDeployResultNotEnabled || countDeployRows(t, env.db, "auto-peer") != 0 {
				t.Fatalf("expired auto deployment = %q", got)
			}
		})
	})
	t.Run("expiry between prevalidation and transaction rejected", func(t *testing.T) {
		env, _, token, expires := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, true)
		env.now = expires.Add(-time.Hour)
		race := &fakeDeployLookup{before: func() { env.now = expiryAfterGrace(expires) }}
		if got := AllService.DeviceDeploymentService.Deploy(
			"race-peer", deployUuidBase64(0x61), deployPkBase64(0x61), token, race,
		); got != DeviceDeployResultServerError {
			t.Fatalf("race expiry deployment = %q, want SERVER_ERROR", got)
		}
		if countDeployRows(t, env.db, "race-peer") != 0 ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess) != 0 {
			t.Fatal("race expiry deployment wrote a row or success audit")
		}
	})
	t.Run("non-expired and legacy states allowed", func(t *testing.T) {
		for _, state := range []string{"active", "grace", "profile-off", "flag-off", "org-zero"} {
			t.Run(state, func(t *testing.T) {
				env, org, token, expires := newExpiryEnv(t, base, false)
				seedDeployPolicy(t, env.db, true)
				token, wantOrg := applyLicenseState(t, env, org, token, base, expires, state)
				if state == "flag-off" || state == "org-zero" {
					wantOrg = 0
				}
				if got := AllService.DeviceDeploymentService.Deploy(
					"state-peer", deployUuidBase64(0x71), deployPkBase64(0x71), token, &fakeDeployLookup{},
				); got != DeviceDeployResultOK {
					t.Fatalf("deploy in %s = %q, want OK", state, got)
				}
				if row := loadDeployment(t, env.db, "state-peer"); row.OrganizationId != wantOrg {
					t.Fatalf("deploy in %s organization = %d, want %d", state, row.OrganizationId, wantOrg)
				}
			})
		}
	})
}

func TestDeviceOrgLicenseExpiryConsume(t *testing.T) {
	base := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	t.Run("expired denies consume without audit", func(t *testing.T) {
		env, org, token, expires := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, true)
		env.now = expiryAfterGrace(expires)
		if err := env.db.Create(&model.DeviceDeployment{
			Id: "consume-expired", UuidHex: deployUuidHex(0x11), PkHex: deployPkHex(0x11),
			TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: env.now.Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		allow, err := DeployPolicyDecision(context.Background(), env.db, "consume-expired", deployUuidHex(0x11), deployPkHex(0x11))
		if err != nil || allow || loadDeployment(t, env.db, "consume-expired").ConsumedAt != 0 ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 0 {
			t.Fatalf("expired consume = %v, %v", allow, err)
		}
	})
	t.Run("auto mode allows without writing", func(t *testing.T) {
		env, org, token, expires := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, false)
		env.now = expiryAfterGrace(expires)
		if err := env.db.Create(&model.DeviceDeployment{
			Id: "auto-consume", UuidHex: deployUuidHex(0x41), PkHex: deployPkHex(0x41),
			TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: env.now.Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		before := loadDeployment(t, env.db, "auto-consume")
		auditsBefore := len(env.auditRows(0, ""))
		allow, err := DeployPolicyDecision(context.Background(), env.db, "auto-consume", deployUuidHex(0x41), deployPkHex(0x41))
		if err != nil || !allow || !reflect.DeepEqual(loadDeployment(t, env.db, "auto-consume"), before) ||
			len(env.auditRows(0, "")) != auditsBefore {
			t.Fatalf("auto mode consume = %v, %v", allow, err)
		}
	})
	t.Run("grace deployment consumed after expiry denied", func(t *testing.T) {
		env, _, token, expires := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, true)
		env.now = expires.Add(LicenseGracePeriod - time.Hour)
		if got := AllService.DeviceDeploymentService.Deploy(
			"grace-deploy", deployUuidBase64(0x21), deployPkBase64(0x21), token, &fakeDeployLookup{},
		); got != DeviceDeployResultOK {
			t.Fatalf("grace deployment = %q, want OK", got)
		}
		env.now = expiryAfterGrace(expires)
		allow, err := DeployPolicyDecision(context.Background(), env.db, "grace-deploy", deployUuidHex(0x21), deployPkHex(0x21))
		if err != nil || allow || loadDeployment(t, env.db, "grace-deploy").ConsumedAt != 0 ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 0 {
			t.Fatalf("consume after grace = %v, %v", allow, err)
		}
	})
	t.Run("non-expired and legacy states allowed", func(t *testing.T) {
		for _, state := range []string{"active", "grace", "profile-off", "flag-off", "org-zero"} {
			t.Run(state, func(t *testing.T) {
				env, org, token, expires := newExpiryEnv(t, base, false)
				seedDeployPolicy(t, env.db, true)
				token, orgID := applyLicenseState(t, env, org, token, base, expires, state)
				if err := env.db.Create(&model.DeviceDeployment{
					Id: "state-consume", UuidHex: deployUuidHex(0x31), PkHex: deployPkHex(0x31),
					TokenId: token.Id, OrganizationId: orgID, ExpiresAt: env.now.Add(time.Hour).Unix(),
				}).Error; err != nil {
					t.Fatal(err)
				}
				allow, err := DeployPolicyDecision(context.Background(), env.db, "state-consume", deployUuidHex(0x31), deployPkHex(0x31))
				if err != nil || !allow || loadDeployment(t, env.db, "state-consume").ConsumedAt == 0 ||
					countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 1 {
					t.Fatalf("consume in %s = %v, %v", state, allow, err)
				}
			})
		}
	})
}

func TestDeviceOrgLicenseExpiryCli(t *testing.T) {
	base := time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)
	t.Run("expired blocks positive delta and allows non-delta", func(t *testing.T) {
		env, org, token, expires := newExpiryEnv(t, base, true)
		env.now = expiryAfterGrace(expires)
		lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
		AllService.PeerService.ClaimLookup = lookup
		owner := deviceOrgMemberUser(env, "owner", org.Id)
		group := mustCreateDeviceGroupInOrg(t, env.db, "group", org.Id)
		successBefore := countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess)

		unowned := createCliOrgPeer(t, env, lookup, 0x11, nil)
		seedCliConsumedDeployment(t, env.db, unowned.Id, org.Id, env.now)
		lookup.grantDeployReceipt(t, *unowned.Guid, org.Id)
		before := loadPeer(t, env.db, unowned.RowId)
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: unowned.Id, Uuid: unowned.Uuid, DeviceGroupName: cliString(group.Name),
		}, token.Id)
		assertDeviceCliLines(t, result, []string{"device: assignment failed", "device_group_name: aborted"})
		if !reflect.DeepEqual(loadPeer(t, env.db, unowned.RowId), before) ||
			countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess) != successBefore {
			t.Fatal("expired group assignment changed peer or wrote success audit")
		}
		if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli); audit.Result != model.ServerAuditResultFailure ||
			audit.OrganizationId != org.Id || !strings.Contains(audit.Context, "cause=license_expired") {
			t.Fatalf("expired CLI audit = %+v", audit)
		}

		groupManaged := createCliOrgPeer(t, env, lookup, 0x12, func(p *model.Peer) { p.GroupId = group.Id })
		before = loadPeer(t, env.db, groupManaged.RowId)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: groupManaged.Id, Uuid: groupManaged.Uuid, UserName: cliString(owner.Username),
		}, token.Id)
		assertDeviceCliLines(t, result, []string{"device: assignment failed", "user_name: aborted"})
		if !reflect.DeepEqual(loadPeer(t, env.db, groupManaged.RowId), before) ||
			countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess) != successBefore {
			t.Fatal("expired owner assignment changed peer or wrote success audit")
		}

		metaPeer := createCliOrgPeer(t, env, lookup, 0x13, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = group.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: metaPeer.Id, Uuid: metaPeer.Uuid, DeviceName: cliString("renamed"), Note: cliString("expired note"),
		}, token.Id)
		assertDeviceCliLines(t, result, []string{"device_name: applied", "note: applied"})
		if after := loadPeer(t, env.db, metaPeer.RowId); after.Alias != "renamed" || after.Note != "expired note" {
			t.Fatalf("metadata-only request = %+v", after)
		}
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: metaPeer.Id, Uuid: metaPeer.Uuid, UserName: cliString(""), DeviceGroupName: cliString(""),
		}, token.Id)
		assertDeviceCliLines(t, result, []string{"user_name: cleared", "device_group_name: cleared"})
		if after := loadPeer(t, env.db, metaPeer.RowId); after.UserId != 0 || after.GroupId != 0 ||
			after.AssignmentState != model.PeerAssignmentStateNone {
			t.Fatalf("clear request = %+v", after)
		}
		repeatPeer := createCliOrgPeer(t, env, lookup, 0x14, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = group.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		before = loadPeer(t, env.db, repeatPeer.RowId)
		result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: repeatPeer.Id, Uuid: repeatPeer.Uuid,
			UserName: cliString(owner.Username), DeviceGroupName: cliString(group.Name),
		}, token.Id)
		assertDeviceCliLines(t, result, []string{"user_name: unchanged", "device_group_name: unchanged"})
		if !reflect.DeepEqual(loadPeer(t, env.db, repeatPeer.RowId), before) {
			t.Fatal("repeat request changed peer")
		}
	})
	t.Run("expiry between quota precheck and locked write rejected", func(t *testing.T) {
		env, org, token, expires := newExpiryEnv(t, base, true)
		lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
		AllService.PeerService.ClaimLookup = lookup
		owner := deviceOrgMemberUser(env, "race-owner", org.Id)
		peer := createCliOrgPeer(t, env, lookup, 0x21, nil)
		seedCliConsumedDeployment(t, env.db, peer.Id, org.Id, expiryAfterGrace(expires))
		lookup.grantDeployReceipt(t, *peer.Guid, org.Id)
		env.now = expires.Add(-time.Hour)
		prevHook := deviceCliAfterTargetUserLockTestHook
		deviceCliAfterTargetUserLockTestHook = func() { env.now = expiryAfterGrace(expires) }
		t.Cleanup(func() { deviceCliAfterTargetUserLockTestHook = prevHook })
		before := loadPeer(t, env.db, peer.RowId)
		successBefore := countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess)
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(owner.Username),
		}, token.Id)
		assertDeviceCliLines(t, result, []string{"device: assignment failed", "user_name: aborted"})
		if !reflect.DeepEqual(loadPeer(t, env.db, peer.RowId), before) ||
			countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess) != successBefore {
			t.Fatal("race expiry CLI changed peer or wrote success audit")
		}
	})
	t.Run("non-expired and legacy states allowed", func(t *testing.T) {
		for _, state := range []string{"active", "grace", "profile-off", "flag-off", "org-zero"} {
			t.Run(state, func(t *testing.T) {
				env, org, token, expires := newExpiryEnv(t, base, true)
				token, orgID := applyLicenseState(t, env, org, token, base, expires, state)
				group := mustCreateDeviceGroupInOrg(t, env.db, "state-group", orgID)
				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
				AllService.PeerService.ClaimLookup = lookup
				peer := createCliOrgPeer(t, env, lookup, 0x31, nil)
				seedCliConsumedDeployment(t, env.db, peer.Id, orgID, env.now)
				if orgID > 0 {
					lookup.grantDeployReceipt(t, *peer.Guid, orgID)
				}
				result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
					Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString(group.Name),
				}, token.Id)
				if state == "org-zero" {
					assertDeviceCliLines(t, result, []string{"device: registration not found", "device_group_name: aborted"})
					if after := loadPeer(t, env.db, peer.RowId); after.GroupId != 0 {
						t.Fatalf("org-zero CLI claim changed group to %d", after.GroupId)
					}
					return
				}
				assertDeviceCliLines(t, result, []string{"device_group_name: assigned"})
				if after := loadPeer(t, env.db, peer.RowId); after.GroupId != group.Id {
					t.Fatalf("CLI in %s group = %d, want %d", state, after.GroupId, group.Id)
				}
			})
		}
	})
}

func TestDeviceOrgLicenseReadErrorFailsClosed(t *testing.T) {
	base := time.Date(2026, 4, 4, 0, 0, 0, 0, time.UTC)
	dropLicenseTable := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Migrator().DropTable(&model.License{}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("deploy", func(t *testing.T) {
		env, org, token, _ := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, true)
		if state := env.svc.Entitlements().State; state != model.LicenseStateValid {
			t.Fatalf("fixture license state = %q, want valid", state)
		}
		dropLicenseTable(t, env.db)
		lookup := &fakeDeployLookup{}
		successBefore := countAudit(t, env.db, model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess)
		if got := AllService.DeviceDeploymentService.Deploy(
			"license-error-new", deployUuidBase64(0x11), deployPkBase64(0x11), token, lookup,
		); got != DeviceDeployResultServerError {
			t.Fatalf("license read error new deployment = %q, want SERVER_ERROR", got)
		}
		if countDeployRows(t, env.db, "license-error-new") != 0 ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess) != successBefore ||
			latestAudit(t, env.db, model.ServerAuditActionDeviceDeploy).Result != model.ServerAuditResultUnknown {
			t.Fatal("license read error new deployment wrote a row or was refused before the transaction")
		}
		if err := env.db.Create(&model.DeviceDeployment{
			Id: "license-error-replace", UuidHex: deployUuidHex(0x12), PkHex: deployPkHex(0x12),
			TokenId: token.Id, OrganizationId: org.Id,
			ExpiresAt: base.Add(time.Hour).Unix(), ConsumedAt: base.Add(-time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		before := loadDeployment(t, env.db, "license-error-replace")
		if got := AllService.DeviceDeploymentService.Deploy(
			"license-error-replace", deployUuidBase64(0x13), deployPkBase64(0x13), token, lookup,
		); got != DeviceDeployResultServerError {
			t.Fatalf("license read error replacement = %q, want SERVER_ERROR", got)
		}
		if !reflect.DeepEqual(loadDeployment(t, env.db, "license-error-replace"), before) ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeploy, model.ServerAuditResultSuccess) != successBefore ||
			latestAudit(t, env.db, model.ServerAuditActionDeviceDeploy).Result != model.ServerAuditResultUnknown {
			t.Fatal("license read error replacement changed the row or was refused before the transaction")
		}
	})

	t.Run("consume", func(t *testing.T) {
		env, org, token, _ := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, true)
		if state := env.svc.Entitlements().State; state != model.LicenseStateValid {
			t.Fatalf("fixture license state = %q, want valid", state)
		}
		if err := env.db.Create(&model.DeviceDeployment{
			Id: "license-error-consume", UuidHex: deployUuidHex(0x21), PkHex: deployPkHex(0x21),
			TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: base.Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		before := loadDeployment(t, env.db, "license-error-consume")
		dropLicenseTable(t, env.db)
		allow, err := DeployPolicyDecision(context.Background(), env.db, "license-error-consume", deployUuidHex(0x21), deployPkHex(0x21))
		if err == nil || allow ||
			!reflect.DeepEqual(loadDeployment(t, env.db, "license-error-consume"), before) ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 0 {
			t.Fatalf("license read error consume = allow %v, err %v", allow, err)
		}
	})

	t.Run("cli", func(t *testing.T) {
		env, org, token, _ := newExpiryEnv(t, base, true)
		if state := env.svc.Entitlements().State; state != model.LicenseStateValid {
			t.Fatalf("fixture license state = %q, want valid", state)
		}
		lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
		AllService.PeerService.ClaimLookup = lookup
		group := mustCreateDeviceGroupInOrg(t, env.db, "license-error-group", org.Id)
		peer := createCliOrgPeer(t, env, lookup, 0x31, nil)
		seedCliConsumedDeployment(t, env.db, peer.Id, org.Id, env.now)
		lookup.grantDeployReceipt(t, *peer.Guid, org.Id)
		dropLicenseTable(t, env.db)
		before := loadPeer(t, env.db, peer.RowId)
		successBefore := countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess)
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString(group.Name),
		}, token.Id)
		assertDeviceCliLines(t, result, []string{"device: assignment failed", "device_group_name: aborted"})
		if !reflect.DeepEqual(loadPeer(t, env.db, peer.RowId), before) ||
			countAudit(t, env.db, model.ServerAuditActionDeviceCli, model.ServerAuditResultSuccess) != successBefore {
			t.Fatal("license read error CLI changed peer or wrote success audit")
		}
		if audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli); audit.Result != model.ServerAuditResultFailure ||
			!strings.Contains(audit.Context, "reason="+ServerAuditReasonMutationFailed) ||
			strings.Contains(audit.Context, "cause=") {
			t.Fatalf("license read error CLI audit = %+v", audit)
		}
	})
}
