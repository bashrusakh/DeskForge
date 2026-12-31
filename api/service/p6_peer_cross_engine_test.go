package service

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"rustdesk-server/api/model"
)

func p6RunBoth(first, second func()) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(2)
	for _, fn := range []func(){first, second} {
		go func(run func()) {
			defer wg.Done()
			<-start
			run()
		}(fn)
	}
	close(start)
	wg.Wait()
}

func TestP6PeerOrganizationAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("P6 Cross Org", 0)
			actor := env.createUser("p6-cross-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

			t.Run("claim race has one winner and one refusal", func(t *testing.T) {
				seed := byte(0x81)
				guid := fmt.Sprintf("%032x", seed)
				peer := &model.Peer{
					Id: "p6-cross-claim", Uuid: projectionBase64Uuid(seed), Guid: &guid,
					OrganizationId: 0, MatchState: model.PeerMatchStateMatched,
				}
				if err := db.Create(peer).Error; err != nil {
					t.Fatal(err)
				}
				var mu sync.Mutex
				var outcomes []bool
				var errs []error
				p6RunBoth(
					func() {
						_, claimed, err := claimPeerOrganizationByRowID(db, peer.RowId, org.Id)
						mu.Lock()
						outcomes = append(outcomes, claimed)
						errs = append(errs, err)
						mu.Unlock()
					},
					func() {
						_, claimed, err := claimPeerOrganizationByRowID(db, peer.RowId, org.Id)
						mu.Lock()
						outcomes = append(outcomes, claimed)
						errs = append(errs, err)
						mu.Unlock()
					},
				)
				winners, losers := 0, 0
				for i := range outcomes {
					if outcomes[i] && errs[i] == nil {
						winners++
					} else if !outcomes[i] && errors.Is(errs[i], ErrPeerOrganizationMismatch) {
						losers++
					} else {
						t.Fatalf("claim outcome = %v err=%v", outcomes[i], errs[i])
					}
				}
				if winners != 1 || losers != 1 {
					t.Fatalf("claim race winners=%d losers=%d, want 1/1", winners, losers)
				}
				saved := loadPeer(t, db, peer.RowId)
				if saved.OrganizationId != org.Id {
					t.Fatalf("claimed peer organization = %d, want %d", saved.OrganizationId, org.Id)
				}
			})

			t.Run("sync gone and delete reconcile converge", func(t *testing.T) {
				seed := byte(0x82)
				guid := fmt.Sprintf("%032x", seed)
				peer := &model.Peer{
					Id: "p6-cross-delete", Uuid: projectionBase64Uuid(seed), Guid: &guid,
					OrganizationId: org.Id, UserId: 7, GroupId: 3,
					AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched,
					HbbsOnline: true, LastHbbsSeen: 500, HbbsStatus: statusPtr(1), HbbsStatusAt: 400,
				}
				if err := db.Create(peer).Error; err != nil {
					t.Fatal(err)
				}
				AllService.PeerService.Lifecycle = &fakePeerLifecycle{}
				var deleteErr, syncErr error
				p6RunBoth(
					func() {
						_, deleteErr = AllService.PeerService.DeleteDeviceInScope(env.scope(org.Id), peer.RowId, actor)
					},
					func() {
						_, syncErr = syncPeerProjectionAt(db, fakeRegistrationSource{}, testPeerSnapshot)
					},
				)
				if deleteErr != nil || syncErr != nil {
					t.Fatalf("delete err=%v sync err=%v", deleteErr, syncErr)
				}
				saved := loadPeer(t, db, peer.RowId)
				if saved.OrganizationId != org.Id || saved.UserId != 0 || saved.GroupId != 0 ||
					saved.AssignmentState != model.PeerAssignmentStateNone ||
					saved.MatchState != model.PeerMatchStateRegistrationGone ||
					saved.HbbsOnline || saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
					t.Fatalf("converged row = %+v", saved)
				}
			})

			t.Run("assign with MaxOpenConns=1 does not self-block", func(t *testing.T) {
				sqlDB, err := db.DB()
				if err != nil {
					t.Fatal(err)
				}
				sqlDB.SetMaxOpenConns(1)
				defer sqlDB.SetMaxOpenConns(4)
				member := env.createUser("p6-cross-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				group := &model.DeviceGroup{Name: "P6 Cross Group", OrganizationId: org.Id}
				if err := db.Create(group).Error; err != nil {
					t.Fatal(err)
				}
				seed := byte(0x83)
				guid := fmt.Sprintf("%032x", seed)
				peer := &model.Peer{
					Id: "p6-cross-assign", Uuid: projectionBase64Uuid(seed), Guid: &guid,
					OrganizationId: org.Id, MatchState: model.PeerMatchStateMatched,
				}
				if err := db.Create(peer).Error; err != nil {
					t.Fatal(err)
				}
				result, err := AllService.PeerService.AssignDeviceInScope(env.scope(org.Id), peer.RowId, &member.Id, &group.Id, actor)
				if err != nil || result == nil || result.UserId != member.Id || result.GroupId != group.Id {
					t.Fatalf("MaxOpenConns=1 assign = %+v, %v", result, err)
				}
				rows := env.auditRows(org.Id, model.ServerAuditActionPeerAssign)
				if len(rows) != 1 || rows[0].OrganizationId != org.Id {
					t.Fatalf("MaxOpenConns=1 assign audit = %+v", rows)
				}
			})
		})
	}
}

func TestP6PeerConcurrencyAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("P6 Race Org", 0)
			actor := env.createUser("p6-race-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			for iteration := 0; iteration < 3; iteration++ {
				t.Run(fmt.Sprintf("permanent delete vs assign %d", iteration), func(t *testing.T) {
					target := env.createUser(fmt.Sprintf("p6-race-target-%d", iteration), model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
					seed := byte(0x90 + iteration)
					guid := fmt.Sprintf("%032x", seed)
					peer := &model.Peer{
						Id: fmt.Sprintf("p6-race-peer-%d", iteration), Uuid: projectionBase64Uuid(seed), Guid: &guid,
						OrganizationId: org.Id, MatchState: model.PeerMatchStateMatched,
					}
					if err := db.Create(peer).Error; err != nil {
						t.Fatal(err)
					}
					var deleteErr, assignErr error
					p6RunBoth(
						func() {
							deleteErr = DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
								Id: target.Id, Permanent: true,
							})
						},
						func() {
							_, assignErr = AllService.PeerService.AssignDeviceInScope(env.scope(org.Id), peer.RowId, &target.Id, nil, actor)
						},
					)
					saved := loadPeer(t, db, peer.RowId)
					switch {
					case deleteErr == nil && assignErr != nil:
						if !errors.Is(assignErr, ErrPeerAssignUserNotFound) {
							t.Fatalf("delete won but assign error = %v", assignErr)
						}
						if saved.UserId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone ||
							saved.OrganizationId != org.Id {
							t.Fatalf("delete won but peer changed: %+v", saved)
						}
					case deleteErr != nil && assignErr == nil:
						if !errors.Is(deleteErr, ErrOrgUserVerifiedAssignment) {
							t.Fatalf("assign won but delete error = %v", deleteErr)
						}
						if saved.UserId != target.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
							t.Fatalf("assign won but peer = %+v", saved)
						}
					default:
						t.Fatalf("race outcomes delete=%v assign=%v, want exactly one winner", deleteErr, assignErr)
					}
				})
			}
		})
	}
}
