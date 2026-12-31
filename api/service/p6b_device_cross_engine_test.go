package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newP6bCrossEnv(t *testing.T, db *gorm.DB) *orgUsersServiceEnv {
	t.Helper()
	env := newOrgUsersServiceEnv(t, db)
	env.cfg.App.OrganizationsEnabled = true
	if err := db.AutoMigrate(&model.AccessPolicy{}); err != nil {
		t.Fatalf("migrate access policies: %v", err)
	}
	AllService.DeviceTokenService = &DeviceTokenService{}
	AllService.DeviceDeploymentService = &DeviceDeploymentService{}
	return env
}

func p6bSetRequireDeployment(t *testing.T, db *gorm.DB, require bool) {
	t.Helper()
	var policy model.AccessPolicy
	err := db.Where("id = ?", model.AccessPolicyID).Limit(1).Find(&policy).Error
	if err != nil {
		t.Fatal(err)
	}
	if policy.Id == 0 {
		policy = model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: require}
		if err := db.Create(&policy).Error; err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := db.Model(&model.AccessPolicy{}).Where("id = ?", model.AccessPolicyID).
		Update("require_deployment", require).Error; err != nil {
		t.Fatal(err)
	}
}

func p6bAuditCount(t *testing.T, db *gorm.DB, action string, objectID string) int64 {
	t.Helper()
	var count int64
	query := db.Model(&model.ServerAudit{}).Where("action = ?", action)
	if objectID != "" {
		query = query.Where("object_id = ?", objectID)
	}
	if err := query.Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func TestP6bDeviceOrganizationAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newP6bCrossEnv(t, db)

			t.Run("deploy policy consume exactly once", func(t *testing.T) {
				org := env.createOrg("P6b Cross Policy", 0)
				token := p6bSeedToken(t, db, org.Id, "cross-policy", 4102444800)
				p6bSetRequireDeployment(t, db, true)
				id, uuidHex, pkHex := "p6b-cross-policy-peer", deployUuidHex(0x61), deployPkHex(0x61)
				if err := db.Create(&model.DeviceDeployment{
					Id: id, OrganizationId: org.Id, UuidHex: uuidHex, PkHex: pkHex,
					TokenId: token.Id, ExpiresAt: 4102444800,
				}).Error; err != nil {
					t.Fatal(err)
				}
				const checks = 8
				var wg sync.WaitGroup
				var mu sync.Mutex
				var allows, errCount int
				start := make(chan struct{})
				for i := 0; i < checks; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						allow, err := DeployPolicyDecision(context.Background(), db, id, uuidHex, pkHex)
						mu.Lock()
						defer mu.Unlock()
						if err != nil {
							errCount++
						} else if allow {
							allows++
						}
					}()
				}
				close(start)
				wg.Wait()
				if errCount != 0 || allows != 1 {
					t.Fatalf("policy race allows=%d errs=%d, want 1/0", allows, errCount)
				}
				if saved := loadDeployment(t, db, id); saved.ConsumedAt == 0 {
					t.Fatalf("row not consumed: %+v", saved)
				}
				var rows []model.ServerAudit
				if err := db.Where("action = ? AND object_id = ?", model.ServerAuditActionDeviceDeployConsume, id).Find(&rows).Error; err != nil {
					t.Fatal(err)
				}
				if len(rows) != 1 || rows[0].OrganizationId != org.Id ||
					!strings.Contains(rows[0].Context, "token_id=") {
					t.Fatalf("consume audits = %+v", rows)
				}
			})

			t.Run("two org tokens claim one peer", func(t *testing.T) {
				orgA := env.createOrg("P6b Cross Claim A", 0)
				orgB := env.createOrg("P6b Cross Claim B", 0)
				userA := p6bUserWithKey(t, db, "cross-claim-a", orgA.Id)
				userB := p6bUserWithKey(t, db, "cross-claim-b", orgB.Id)
				tokenA := p6bSeedToken(t, db, orgA.Id, "cross-claim-a", 4102444800)
				tokenB := p6bSeedToken(t, db, orgB.Id, "cross-claim-b", 4102444800)
				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
				AllService.PeerService.ClaimLookup = lookup
				peer := p6bCliPeer(t, db, lookup, "p6b-cross-claim-peer", 0x62, 0)
				var results [2]DeviceCliResult
				p6RunBoth(
					func() {
						results[0] = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
							Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(userA.Username),
						}, tokenA)
					},
					func() {
						results[1] = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
							Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(userB.Username),
						}, tokenB)
					},
				)
				saved := loadPeer(t, db, peer.RowId)
				var winnerOrg, winnerUser, winnerToken uint
				winnerIndex := -1
				switch saved.OrganizationId {
				case orgA.Id:
					winnerOrg, winnerUser, winnerToken = orgA.Id, userA.Id, tokenA.Id
					winnerIndex = 0
				case orgB.Id:
					winnerOrg, winnerUser, winnerToken = orgB.Id, userB.Id, tokenB.Id
					winnerIndex = 1
				default:
					t.Fatalf("peer organization = %d, want A or B", saved.OrganizationId)
				}
				if saved.UserId != winnerUser {
					t.Fatalf("peer user = %d, want winner %d", saved.UserId, winnerUser)
				}
				if !strings.Contains(strings.Join(results[winnerIndex].Lines, "\n"), "user_name: assigned") {
					t.Fatalf("winner result = %v", results[winnerIndex].Lines)
				}
				loserIndex := 1 - winnerIndex
				if !strings.Contains(strings.Join(results[loserIndex].Lines, "\n"), "device: assignment failed") {
					t.Fatalf("loser result = %v", results[loserIndex].Lines)
				}
				var rows []model.ServerAudit
				if err := db.Where("action = ? AND object_id = ?", model.ServerAuditActionDeviceCli, peer.Id).
					Order("id asc").Find(&rows).Error; err != nil {
					t.Fatal(err)
				}
				if len(rows) != 2 {
					t.Fatalf("claim audits = %+v", rows)
				}
				successCount, failureCount := 0, 0
				for _, row := range rows {
					if row.Result == model.ServerAuditResultSuccess {
						successCount++
						if row.OrganizationId != winnerOrg ||
							!strings.Contains(row.Context, "token_id="+fmtUint(winnerToken)) {
							t.Fatalf("winner audit = %+v", row)
						}
					} else {
						failureCount++
						loserOrg := orgB.Id
						if winnerIndex == 0 {
							loserOrg = orgB.Id
						} else {
							loserOrg = orgA.Id
						}
						if row.OrganizationId != loserOrg || !strings.Contains(row.Context, "cause=organization_mismatch") {
							t.Fatalf("loser audit = %+v", row)
						}
					}
				}
				if successCount != 1 || failureCount != 1 {
					t.Fatalf("claim audit outcomes success=%d failure=%d rows=%+v", successCount, failureCount, rows)
				}
			})
		})
	}
}

func fmtUint(value uint) string {
	return strconv.FormatUint(uint64(value), 10)
}

func TestP6bDeviceConcurrencyAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newP6bCrossEnv(t, db)
			actor := env.createUser("p6b-cross-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			p6bSetRequireDeployment(t, db, true)

			t.Run("revoke vs deploy", func(t *testing.T) {
				org := env.createOrg("P6b Cross RevokeDeploy", 0)
				token := p6bSeedToken(t, db, org.Id, "cross-rd", 4102444800)
				id := "p6b-cross-rd-peer"
				var revokeErr error
				var result DeviceDeployResult
				p6RunBoth(
					func() {
						revokeErr = AllService.DeviceTokenService.RevokeInScope(env.scope(org.Id), token.Id, actor)
					},
					func() {
						result = AllService.DeviceDeploymentService.Deploy(
							id, deployUuidBase64(0x71), deployPkBase64(0x71), token, &fakeDeployLookup{},
						)
					},
				)
				if revokeErr != nil {
					t.Fatalf("revoke error: %v", revokeErr)
				}
				if result != DeviceDeployResultOK && result != DeviceDeployResultServerError {
					t.Fatalf("deploy result = %q", result)
				}
				if stored := loadDeviceToken(t, db, token.Id); stored.RevokedAt == 0 {
					t.Fatal("token not revoked")
				}
				if err := db.Where("id = ?", id).First(&model.DeviceDeployment{}).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("deployment row left after revoke: err=%v", err)
				}
				if p6bAuditCount(t, db, model.ServerAuditActionDeviceTokenRevoke, fmtUint(token.Id)) != 1 {
					t.Fatal("revoke did not write exactly one audit")
				}
				if result == DeviceDeployResultOK {
					if p6bAuditCount(t, db, model.ServerAuditActionDeviceDeploy, id) == 0 {
						t.Fatal("successful deploy wrote no audit")
					}
				}
			})

			t.Run("disable vs deploy", func(t *testing.T) {
				org := env.createOrg("P6b Cross DisableDeploy", 0)
				token := p6bSeedToken(t, db, org.Id, "cross-dd", 4102444800)
				var disableErr error
				var result DeviceDeployResult
				p6RunBoth(
					func() {
						_, _, disableErr = DisableOrganizationAudited(db, actor, org.Id)
					},
					func() {
						result = AllService.DeviceDeploymentService.Deploy(
							"p6b-cross-dd-peer", deployUuidBase64(0x72), deployPkBase64(0x72), token, &fakeDeployLookup{},
						)
					},
				)
				if disableErr != nil {
					t.Fatalf("disable error: %v", disableErr)
				}
				var orgRow model.Organization
				if err := db.First(&orgRow, org.Id).Error; err != nil || orgRow.Status != model.OrganizationStatusDisabled {
					t.Fatalf("org = %+v err=%v", orgRow, err)
				}
				if stored := loadDeviceToken(t, db, token.Id); stored.RevokedAt == 0 {
					t.Fatal("disable did not revoke token")
				}
				if err := db.Where("id = ?", "p6b-cross-dd-peer").First(&model.DeviceDeployment{}).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("deployment row left after disable: err=%v", err)
				}
				audits := env.auditRows(org.Id, model.ServerAuditActionOrganizationDisable)
				if len(audits) != 1 {
					t.Fatalf("disable audit = %+v", audits)
				}
				if result == DeviceDeployResultOK {
					if !strings.Contains(audits[0].Context, "deleted_deployments=1") {
						t.Fatalf("disable after deploy did not delete deployment: %q", audits[0].Context)
					}
				} else if result == DeviceDeployResultServerError {
					if strings.Contains(audits[0].Context, "deleted_deployments=") {
						t.Fatalf("failed deploy reported deleted deployment: %q", audits[0].Context)
					}
				} else {
					t.Fatalf("unexpected deploy result %q", result)
				}
			})

			t.Run("disable vs cli", func(t *testing.T) {
				org := env.createOrg("P6b Cross DisableCLI", 0)
				token := p6bSeedToken(t, db, org.Id, "cross-dc", 4102444800)
				user := p6bUserWithKey(t, db, "cross-dc-user", org.Id)
				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
				AllService.PeerService.ClaimLookup = lookup
				peer := p6bCliPeer(t, db, lookup, "p6b-cross-dc-peer", 0x73, 0)
				var disableErr error
				var result DeviceCliResult
				p6RunBoth(
					func() {
						_, _, disableErr = DisableOrganizationAudited(db, actor, org.Id)
					},
					func() {
						result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
							Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(user.Username),
						}, token)
					},
				)
				if disableErr != nil {
					t.Fatalf("disable error: %v", disableErr)
				}
				var orgRow model.Organization
				if err := db.First(&orgRow, org.Id).Error; err != nil || orgRow.Status != model.OrganizationStatusDisabled {
					t.Fatalf("org = %+v err=%v", orgRow, err)
				}
				if stored := loadDeviceToken(t, db, token.Id); stored.RevokedAt == 0 {
					t.Fatal("disable did not revoke token")
				}
				saved := loadPeer(t, db, peer.RowId)
				applied := strings.Contains(strings.Join(result.Lines, "\n"), "user_name: assigned")
				if applied {
					if saved.OrganizationId != org.Id || saved.UserId != user.Id {
						t.Fatalf("applied CLI peer = %+v", saved)
					}
				} else if saved.OrganizationId != 0 || saved.UserId != 0 {
					t.Fatalf("rejected CLI changed peer = %+v", saved)
				}
				rows := env.auditRows(org.Id, model.ServerAuditActionDeviceCli)
				if len(rows) != 1 {
					t.Fatalf("CLI audits = %+v", rows)
				}
				if applied != (rows[0].Result == model.ServerAuditResultSuccess) {
					t.Fatalf("CLI outcome applied=%v audit=%+v", applied, rows[0])
				}
			})

			t.Run("revoke vs cli", func(t *testing.T) {
				org := env.createOrg("P6b Cross RevokeCLI", 0)
				token := p6bSeedToken(t, db, org.Id, "cross-rc", 4102444800)
				user := p6bUserWithKey(t, db, "cross-rc-user", org.Id)
				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
				AllService.PeerService.ClaimLookup = lookup
				peer := p6bCliPeer(t, db, lookup, "p6b-cross-rc-peer", 0x74, 0)
				var revokeErr error
				var result DeviceCliResult
				p6RunBoth(
					func() {
						revokeErr = AllService.DeviceTokenService.RevokeInScope(env.scope(org.Id), token.Id, actor)
					},
					func() {
						result = AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
							Id: peer.Id, Uuid: peer.Uuid, UserName: cliString(user.Username),
						}, token)
					},
				)
				if revokeErr != nil {
					t.Fatalf("revoke error: %v", revokeErr)
				}
				if stored := loadDeviceToken(t, db, token.Id); stored.RevokedAt == 0 {
					t.Fatal("token not revoked")
				}
				saved := loadPeer(t, db, peer.RowId)
				applied := strings.Contains(strings.Join(result.Lines, "\n"), "user_name: assigned")
				if applied {
					if saved.OrganizationId != org.Id || saved.UserId != user.Id {
						t.Fatalf("applied CLI peer = %+v", saved)
					}
				} else if saved.OrganizationId != 0 || saved.UserId != 0 {
					t.Fatalf("rejected CLI changed peer = %+v", saved)
				}
				if p6bAuditCount(t, db, model.ServerAuditActionDeviceTokenRevoke, fmtUint(token.Id)) != 1 {
					t.Fatal("revoke audit count != 1")
				}
				rows := env.auditRows(org.Id, model.ServerAuditActionDeviceCli)
				if len(rows) != 1 || applied != (rows[0].Result == model.ServerAuditResultSuccess) {
					t.Fatalf("CLI audit applied=%v rows=%+v", applied, rows)
				}
			})

			t.Run("MaxOpenConns=1 deploy does not self-block", func(t *testing.T) {
				sqlDB, err := db.DB()
				if err != nil {
					t.Fatal(err)
				}
				sqlDB.SetMaxOpenConns(1)
				defer sqlDB.SetMaxOpenConns(4)
				org := env.createOrg("P6b Cross SingleConn", 0)
				token := p6bSeedToken(t, db, org.Id, "cross-single", 4102444800)
				got := AllService.DeviceDeploymentService.Deploy(
					"p6b-cross-single-peer", deployUuidBase64(0x75), deployPkBase64(0x75), token, &fakeDeployLookup{},
				)
				if got != DeviceDeployResultOK {
					t.Fatalf("single-connection deploy = %q, want OK", got)
				}
				row := loadDeployment(t, db, "p6b-cross-single-peer")
				if row.OrganizationId != org.Id {
					t.Fatalf("single-connection deployment org = %d", row.OrganizationId)
				}
			})
		})
	}
}
