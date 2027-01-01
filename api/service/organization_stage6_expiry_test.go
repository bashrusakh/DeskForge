package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
)

func stage6AssertLicenseState(t *testing.T, svc *LicenseService, state string, enforced bool) {
	t.Helper()
	ent := svc.Entitlements()
	if ent.State != state || ent.Enforced != enforced {
		t.Fatalf("entitlements state=%q enforced=%v, want state=%q enforced=%v",
			ent.State, ent.Enforced, state, enforced)
	}
}

func stage6AssertLicenseExpiredError(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrOrgLicenseExpired) {
		t.Fatalf("error = %v, want ErrOrgLicenseExpired", err)
	}
	if code := orgUserErrorCode(err); code != EntitlementCodeLicenseExpired {
		t.Fatalf("entitlement code = %q, want %q", code, EntitlementCodeLicenseExpired)
	}
	if err.Error() != "license expired" {
		t.Fatalf("bounded license_expired message = %q", err.Error())
	}
}

func TestStage6OrgExpiryMatrixAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			stage5CrossAuditTables(t, db)
			stage6EnsureUserGroupRuleTable(t, db)
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			env.cfg.App.TokenExpire = time.Hour
			previousJwt := Jwt
			Jwt = jwt.NewJwt("s6-expiry-jwt", time.Hour)
			t.Cleanup(func() { Jwt = previousJwt })
			AllService.DeviceTokenService = &DeviceTokenService{}
			enabled := model.COMMON_STATUS_ENABLE
			disabled := model.COMMON_STATUS_DISABLED
			base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
			env.now = base

			orgA := env.createOrg("S6 Expiry Alpha", 20)
			orgB := env.createOrg("S6 Expiry Beta", 5)
			disabledOrg := env.createOrg("S6 Expiry Disabled", 5)
			graceOrg := env.createOrg("S6 Expiry Grace", 5)
			if err := db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
				Update("status", model.OrganizationStatusDisabled).Error; err != nil {
				t.Fatal(err)
			}
			globalAdmin := env.createUser("s6-exp-global-admin", model.RoleAdmin, 0, "", enabled)
			orgAdminA := env.createUser("s6-exp-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, enabled)
			memberA := env.createUser("s6-exp-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, enabled)
			disabledMemberA := env.createUser("s6-exp-disabled-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, disabled)
			staffInA := env.createUser("s6-exp-staff-a", model.RoleAdmin, orgA.Id, model.OrgRoleMember, enabled)
			orgAdminB := env.createUser("s6-exp-admin-b", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, enabled)
			memberB := env.createUser("s6-exp-member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, enabled)
			disabledMember := env.createUser("s6-exp-disabled-member", model.RoleSelfService, disabledOrg.Id, model.OrgRoleMember, enabled)
			zeroMember := env.createUser("s6-exp-zero-member", model.RoleSelfService, 0, model.OrgRoleMember, enabled)
			if err := db.Model(&model.User{}).Where("id = ?", orgAdminA.Id).
				Update("password", "s6-exp-password-hash").Error; err != nil {
				t.Fatal(err)
			}
			orgAdminToken := env.addToken(orgAdminA, "s6-exp-admin-token")
			env.addToken(memberA, "s6-exp-member-token")

			dgA := &model.DeviceGroup{Name: "S6 Expiry DG A", OrganizationId: orgA.Id}
			dgB := &model.DeviceGroup{Name: "S6 Expiry DG B", OrganizationId: orgB.Id}
			dgDisabled := &model.DeviceGroup{Name: "S6 Expiry DG Disabled", OrganizationId: disabledOrg.Id}
			for _, row := range []*model.DeviceGroup{dgA, dgB, dgDisabled} {
				if err := db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			assignGuid := "s6-exp-peer-assign-guid"
			peers := []*model.Peer{
				{
					Id: "s6-exp-peer-a", Uuid: "s6-exp-peer-a", OrganizationId: orgA.Id,
					UserId: memberA.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateVerified,
				},
				{
					Id: "s6-exp-peer-b", Uuid: "s6-exp-peer-b", OrganizationId: orgB.Id,
					UserId: memberB.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateVerified,
				},
				{
					Id: "s6-exp-peer-disabled", Uuid: "s6-exp-peer-disabled", OrganizationId: disabledOrg.Id,
					UserId: disabledMember.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateVerified,
				},
				{
					Id: "s6-exp-peer-assign", Uuid: "s6-exp-peer-assign", Guid: &assignGuid,
					OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateNone,
				},
				{
					Id: "s6-exp-zero-peer", Uuid: "s6-exp-zero-peer", UserId: zeroMember.Id,
					MatchState:      model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateVerified,
				},
			}
			for _, peer := range peers {
				if err := db.Create(peer).Error; err != nil {
					t.Fatal(err)
				}
			}
			stage5SeedAuditRows(t, db, orgA, orgB, orgAdminA, orgAdminB)

			expires := base.Add(24 * time.Hour)
			env.configureLicense(model.LicenseFeatureIDs(), nil, base.Add(-48*time.Hour), expires)
			stage6AssertLicenseState(t, env.svc, model.LicenseStateValid, true)
			scopeA := env.scope(orgA.Id)
			scopeB := env.scope(orgB.Id)
			scopeDisabled := env.scope(disabledOrg.Id)
			scopeGrace := env.scope(graceOrg.Id)

			validUpdated, err := UpdateOrgUserAudited(db, globalAdmin.Id, scopeA, OrgUserUpdateInput{
				Id: memberA.Id, Nickname: strPtr("S6 Valid"),
			})
			if err != nil || validUpdated.Nickname != "S6 Valid" {
				t.Fatalf("valid mutation = %+v err=%v", validUpdated, err)
			}

			env.now = expires.Add(24 * time.Hour)
			stage6AssertLicenseState(t, env.svc, model.LicenseStateGrace, true)
			graceUser, err := CreateOrgUserAudited(db, globalAdmin.Id, scopeGrace, OrgUserCreateInput{
				Username: "s6-exp-grace-created", Email: "grace@example.com",
			})
			if err != nil || graceUser.OrganizationId != graceOrg.Id {
				t.Fatalf("grace create = %+v err=%v", graceUser, err)
			}
			graceDG := &model.DeviceGroup{Name: "S6 Expiry Grace DG"}
			if err := AllService.GroupService.DeviceGroupCreateInScope(scopeGrace, graceOrg.Id, graceDG, globalAdmin); err != nil {
				t.Fatalf("grace device group create: %v", err)
			}
			graceGuid := "s6-exp-grace-peer-guid"
			gracePeer := &model.Peer{
				Id: "s6-exp-grace-peer", Uuid: "s6-exp-grace-peer", Guid: &graceGuid,
				OrganizationId: graceOrg.Id, MatchState: model.PeerMatchStateMatched,
				AssignmentState: model.PeerAssignmentStateNone,
			}
			if err := db.Create(gracePeer).Error; err != nil {
				t.Fatal(err)
			}
			graceAssign, err := AllService.PeerService.AssignDeviceInScope(scopeGrace, gracePeer.RowId, &graceUser.Id, &graceDG.Id, globalAdmin)
			if err != nil || graceAssign == nil || graceAssign.UserId != graceUser.Id {
				t.Fatalf("grace peer assign = %+v err=%v", graceAssign, err)
			}

			env.now = expires.Add(LicenseGracePeriod + time.Hour)
			stage6AssertLicenseState(t, env.svc, model.LicenseStateExpired, true)

			t.Run("portal reads under expired", func(t *testing.T) {
				dashboardA, err := OrgDashboardForScope(db, scopeA)
				if err != nil {
					t.Fatalf("dashboard A: %v", err)
				}
				if *dashboardA != (OrgDashboardStats{
					OrganizationId: orgA.Id, TotalUsers: 3, EnabledUsers: 2, DisabledUsers: 1,
					TotalGroups: 2, TotalDeviceGroups: 1, TotalDevices: 2,
				}) {
					t.Fatalf("dashboard A = %+v", dashboardA)
				}
				dashboardB, err := OrgDashboardForScope(db, scopeB)
				if err != nil {
					t.Fatalf("dashboard B: %v", err)
				}
				if *dashboardB != (OrgDashboardStats{
					OrganizationId: orgB.Id, TotalUsers: 2, EnabledUsers: 2, DisabledUsers: 0,
					TotalGroups: 2, TotalDeviceGroups: 1, TotalDevices: 1,
				}) {
					t.Fatalf("dashboard B = %+v", dashboardB)
				}
				statusA, err := OrgLicenseStatusForScope(db, scopeA)
				if err != nil || statusA.State != model.LicenseStateExpired || !statusA.Enforced ||
					statusA.SeatsUsed != 2 || statusA.SeatLimit != 20 || statusA.Usage[model.LicenseQuotaUsers] != 3 {
					t.Fatalf("license status A = %+v err=%v", statusA, err)
				}
				statusB, err := OrgLicenseStatusForScope(db, scopeB)
				if err != nil || statusB.State != model.LicenseStateExpired || !statusB.Enforced ||
					statusB.SeatsUsed != 2 || statusB.SeatLimit != 5 || statusB.Usage[model.LicenseQuotaUsers] != 2 {
					t.Fatalf("license status B = %+v err=%v", statusB, err)
				}

				listA, err := ListOrgUsersChecked(db, scopeA, 1, 20, nil)
				if err != nil || listA.Total != 3 || len(listA.Users) != 3 {
					t.Fatalf("org A users = %+v err=%v", listA, err)
				}
				seenA := map[uint]bool{}
				for _, user := range listA.Users {
					seenA[user.Id] = true
					if user.OrganizationId != orgA.Id {
						t.Fatalf("org A users leaked %+v", user)
					}
				}
				for _, included := range []*model.User{orgAdminA, memberA, disabledMemberA} {
					if !seenA[included.Id] {
						t.Fatalf("org A users missing %q", included.Username)
					}
					if got, err := OrgUserByIdInScope(db, scopeA, included.Id); err != nil || got == nil || got.Id != included.Id {
						t.Fatalf("org A detail %q = %+v err=%v", included.Username, got, err)
					}
				}
				for _, excluded := range []*model.User{staffInA, memberB, zeroMember, disabledMember} {
					if seenA[excluded.Id] {
						t.Fatalf("org A users included %q", excluded.Username)
					}
					if got, err := OrgUserByIdInScope(db, scopeA, excluded.Id); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
						t.Fatalf("org A detail %q = %+v err=%v, want not found", excluded.Username, got, err)
					}
				}
				if got, err := OrgUserByIdInScope(db, scopeA, 999999); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
					t.Fatalf("org A missing detail = %+v err=%v", got, err)
				}
				listB, err := ListOrgUsersChecked(db, scopeB, 1, 20, nil)
				if err != nil || listB.Total != 2 || len(listB.Users) != 2 {
					t.Fatalf("org B users = %+v err=%v", listB, err)
				}
				if got, err := OrgUserByIdInScope(db, scopeB, memberA.Id); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
					t.Fatalf("org B foreign detail = %+v err=%v", got, err)
				}

				groupsA, err := (&GroupService{}).ListInScope(scopeA, 1, 20, func(tx *gorm.DB) { tx.Order("name asc") })
				if err != nil || groupsA.Total != 2 || len(groupsA.Groups) != 2 {
					t.Fatalf("org A groups = %+v err=%v", groupsA, err)
				}
				for _, group := range groupsA.Groups {
					if group.OrganizationId != orgA.Id {
						t.Fatalf("org A groups leaked %+v", group)
					}
				}
				groupsB, err := (&GroupService{}).ListInScope(scopeB, 1, 20, nil)
				if err != nil || groupsB.Total != 2 || len(groupsB.Groups) != 2 {
					t.Fatalf("org B groups = %+v err=%v", groupsB, err)
				}
				dgsA, err := (&GroupService{}).DeviceGroupListInScope(scopeA, 1, 20, nil)
				if err != nil || dgsA.Total != 1 || len(dgsA.DeviceGroups) != 1 || dgsA.DeviceGroups[0].Id != dgA.Id {
					t.Fatalf("org A device groups = %+v err=%v", dgsA, err)
				}
				if got, err := (&GroupService{}).DeviceGroupInfoByIdInScope(scopeA, dgA.Id); err != nil || got == nil || got.Id != dgA.Id {
					t.Fatalf("org A device group detail = %+v err=%v", got, err)
				}
				for _, id := range []uint{dgB.Id, dgDisabled.Id} {
					if got, err := (&GroupService{}).DeviceGroupInfoByIdInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
						t.Fatalf("org A foreign device group %d = %+v err=%v", id, got, err)
					}
				}
				peersA, err := AllService.PeerService.ListInScope(scopeA, 1, 20, nil)
				if err != nil || peersA.Total != 2 || len(peersA.Peers) != 2 {
					t.Fatalf("org A peers = %+v err=%v", peersA, err)
				}
				for _, peer := range peersA.Peers {
					if peer.OrganizationId != orgA.Id {
						t.Fatalf("org A peers leaked %+v", peer)
					}
				}
				if got, err := AllService.PeerService.FindByRowIdInScope(scopeA, peerRowID(t, peers, "s6-exp-peer-a")); err != nil || got == nil || got.Id != "s6-exp-peer-a" {
					t.Fatalf("org A peer detail = %+v err=%v", got, err)
				}
				for _, peer := range peers {
					if peer.OrganizationId == orgA.Id {
						continue
					}
					if got, err := AllService.PeerService.FindByRowIdInScope(scopeA, peer.RowId); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
						t.Fatalf("org A foreign peer %s = %+v err=%v", peer.Id, got, err)
					}
				}

				assertAuditReads := func(label string, scope Scope, orgID uint, want int64) {
					t.Helper()
					login, err := (&LoginLogService{}).ListChecked(scope, 1, 20, nil)
					if err != nil || login.Total != want || int64(len(login.LoginLogs)) != want {
						t.Fatalf("%s login logs = %+v err=%v, want %d", label, login, err, want)
					}
					for _, row := range login.LoginLogs {
						if row.OrganizationId != orgID {
							t.Fatalf("%s login log leaked %+v", label, row)
						}
					}
					conns, err := (&AuditService{}).AuditConnListChecked(scope, 1, 20, nil)
					if err != nil || conns.Total != want || int64(len(conns.AuditConns)) != want {
						t.Fatalf("%s audit conns = %+v err=%v, want %d", label, conns, err, want)
					}
					for _, row := range conns.AuditConns {
						if row.OrganizationId != orgID {
							t.Fatalf("%s audit conn leaked %+v", label, row)
						}
					}
					files, err := (&AuditService{}).AuditFileListChecked(scope, 1, 20, nil)
					if err != nil || files.Total != want || int64(len(files.AuditFiles)) != want {
						t.Fatalf("%s audit files = %+v err=%v, want %d", label, files, err, want)
					}
					for _, row := range files.AuditFiles {
						if row.OrganizationId != orgID {
							t.Fatalf("%s audit file leaked %+v", label, row)
						}
					}
					servers, err := (&ServerAuditService{}).ListChecked(scope, 1, 20, ServerAuditFilter{
						Action: model.ServerAuditActionPeerDelete,
					})
					if err != nil || servers.Total != want || int64(len(servers.ServerAudits)) != want {
						t.Fatalf("%s server audits = %+v err=%v, want %d", label, servers, err, want)
					}
					for _, row := range servers.ServerAudits {
						if row.OrganizationId != orgID {
							t.Fatalf("%s server audit leaked %+v", label, row)
						}
					}
				}
				assertAuditReads("org A", scopeA, orgA.Id, 1)
				assertAuditReads("org B", scopeB, orgB.Id, 1)

				zeroScope := env.scope(0)
				checkScopeRequired := func(label string, err error) {
					t.Helper()
					if !errors.Is(err, ErrOrgScopeRequired) {
						t.Fatalf("%s error = %v, want ErrOrgScopeRequired", label, err)
					}
				}
				_, err = OrgDashboardForScope(db, zeroScope)
				checkScopeRequired("org0 dashboard", err)
				_, err = OrgLicenseStatusForScope(db, zeroScope)
				checkScopeRequired("org0 license", err)
				_, err = ListOrgUsersChecked(db, zeroScope, 1, 20, nil)
				checkScopeRequired("org0 users", err)
				_, err = OrgUserByIdInScope(db, zeroScope, memberA.Id)
				checkScopeRequired("org0 user detail", err)
				_, err = (&GroupService{}).ListInScope(zeroScope, 1, 20, nil)
				checkScopeRequired("org0 groups", err)
				_, err = (&GroupService{}).DeviceGroupListInScope(zeroScope, 1, 20, nil)
				checkScopeRequired("org0 device groups", err)
				_, err = (&GroupService{}).DeviceGroupInfoByIdInScope(zeroScope, dgA.Id)
				checkScopeRequired("org0 device group detail", err)
				_, err = AllService.PeerService.ListInScope(zeroScope, 1, 20, nil)
				checkScopeRequired("org0 peers", err)
				_, err = AllService.PeerService.FindByRowIdInScope(zeroScope, peerRowID(t, peers, "s6-exp-peer-a"))
				checkScopeRequired("org0 peer detail", err)
				_, err = (&LoginLogService{}).ListChecked(zeroScope, 1, 20, nil)
				checkScopeRequired("org0 login logs", err)
				_, err = (&AuditService{}).AuditConnListChecked(zeroScope, 1, 20, nil)
				checkScopeRequired("org0 audit conns", err)
				_, err = (&AuditService{}).AuditFileListChecked(zeroScope, 1, 20, nil)
				checkScopeRequired("org0 audit files", err)
				_, err = (&ServerAuditService{}).ListChecked(zeroScope, 1, 20, ServerAuditFilter{})
				checkScopeRequired("org0 server audits", err)

				_, err = OrgDashboardForScope(db, scopeDisabled)
				if !errors.Is(err, ErrOrgContextDenied) {
					t.Fatalf("disabled dashboard error = %v", err)
				}
				_, err = OrgLicenseStatusForScope(db, scopeDisabled)
				if !errors.Is(err, ErrOrgContextDenied) {
					t.Fatalf("disabled license error = %v", err)
				}
				_, err = ListOrgUsersChecked(db, scopeDisabled, 1, 20, nil)
				if !errors.Is(err, ErrOrgContextDenied) {
					t.Fatalf("disabled users error = %v", err)
				}
				_, err = OrgUserByIdInScope(db, scopeDisabled, disabledMember.Id)
				if !errors.Is(err, ErrOrgContextDenied) {
					t.Fatalf("disabled user detail error = %v", err)
				}
				_, err = (&GroupService{}).ListInScope(scopeDisabled, 1, 20, nil)
				if !errors.Is(err, ErrOrgContextDenied) {
					t.Fatalf("disabled groups error = %v", err)
				}
				dgsDisabled, err := (&GroupService{}).DeviceGroupListInScope(scopeDisabled, 1, 20, nil)
				if err != nil || dgsDisabled.Total != 1 || len(dgsDisabled.DeviceGroups) != 1 || dgsDisabled.DeviceGroups[0].Id != dgDisabled.Id {
					t.Fatalf("disabled device groups = %+v err=%v", dgsDisabled, err)
				}
				if got, err := (&GroupService{}).DeviceGroupInfoByIdInScope(scopeDisabled, dgDisabled.Id); err != nil || got == nil || got.Id != dgDisabled.Id {
					t.Fatalf("disabled device group detail = %+v err=%v", got, err)
				}
				if got, err := (&GroupService{}).DeviceGroupInfoByIdInScope(scopeDisabled, dgA.Id); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
					t.Fatalf("disabled foreign device group = %+v err=%v", got, err)
				}
				peersDisabled, err := AllService.PeerService.ListInScope(scopeDisabled, 1, 20, nil)
				if err != nil || peersDisabled.Total != 1 || len(peersDisabled.Peers) != 1 || peersDisabled.Peers[0].Id != "s6-exp-peer-disabled" {
					t.Fatalf("disabled peers = %+v err=%v", peersDisabled, err)
				}
				if got, err := AllService.PeerService.FindByRowIdInScope(scopeDisabled, peerRowID(t, peers, "s6-exp-peer-a")); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
					t.Fatalf("disabled foreign peer = %+v err=%v", got, err)
				}
				assertAuditReads("disabled org", scopeDisabled, disabledOrg.Id, 0)
			})

			t.Run("sessions and relogin under expired", func(t *testing.T) {
				ctx, err := ResolveOrgContext(db, orgAdminA.Id, "", false)
				if err != nil || ctx.OrgRole != model.OrgRoleAdmin || ctx.Scope.OrgId != orgA.Id {
					t.Fatalf("resolved context = %+v err=%v", ctx, err)
				}
				principal, err := ResolvePrincipal(db, orgAdminA.Id)
				if err != nil || principal.OrgRole != model.OrgRoleAdmin || principal.Scope.OrgId != orgA.Id {
					t.Fatalf("resolved principal = %+v err=%v", principal, err)
				}
				loadedUser, loadedToken, err := AllService.UserService.InfoByAccessTokenChecked(context.Background(), orgAdminToken.Token)
				if err != nil || loadedUser.Id != orgAdminA.Id || loadedToken.Id != orgAdminToken.Id {
					t.Fatalf("existing token resolution = user %+v token %+v err=%v", loadedUser, loadedToken, err)
				}
				tokensBeforeLogin := orgUsersCountRows(t, db, &model.UserToken{}, "")
				authUser := loadUser(t, db, orgAdminA.Id)
				newToken, challenge, err := AllService.UserService.BeginAdminLogin(&authUser, &model.LoginLog{
					Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeAccount, Ip: "203.0.113.10",
				}, nil, 0)
				if err != nil || challenge != "" || newToken == nil || newToken.Token == "" {
					t.Fatalf("relogin under expired = token %+v challenge %q err=%v", newToken, challenge, err)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, ""); got != tokensBeforeLogin+1 {
					t.Fatalf("token rows after relogin = %d, want %d", got, tokensBeforeLogin+1)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "id = ?", orgAdminToken.Id); got != 1 {
					t.Fatalf("pre-expiry token rows = %d, want preserved", got)
				}
				if user, _, err := AllService.UserService.InfoByAccessTokenChecked(context.Background(), newToken.Token); err != nil || user.Id != orgAdminA.Id {
					t.Fatalf("new token resolution = user %+v err=%v", user, err)
				}
				var loginLog model.LoginLog
				if err := db.Where("user_id = ? AND organization_id = ?", orgAdminA.Id, orgA.Id).
					Order("id desc").First(&loginLog).Error; err != nil {
					t.Fatalf("relogin login log: %v", err)
				}
			})

			t.Run("expired mutation matrix", func(t *testing.T) {
				usersBefore := countAllOrgUsers(t, db)
				tokensBefore := orgUsersCountRows(t, db, &model.UserToken{}, "")
				auditsBefore := p2CountAudits(t, db)
				deviceGroupsBefore := orgUsersCountRows(t, db, &model.DeviceGroup{}, "")
				peersBefore := orgUsersCountRows(t, db, &model.Peer{}, "")
				deviceTokensBefore := orgUsersCountRows(t, db, &model.DeviceApiToken{}, "")
				addressBooksBefore := orgUsersCountRows(t, db, &model.AddressBook{}, "")
				storedMemberBefore := loadUser(t, db, memberA.Id)

				rejected := []struct {
					name string
					run  func() error
				}{
					{"org user create", func() error {
						_, err := CreateOrgUserAudited(db, orgAdminA.Id, scopeA, OrgUserCreateInput{Username: "s6-exp-rejected-create"})
						return err
					}},
					{"org user update", func() error {
						_, err := UpdateOrgUserAudited(db, orgAdminA.Id, scopeA, OrgUserUpdateInput{
							Id: memberA.Id, Email: strPtr("s6-exp-rejected@example.com"),
						})
						return err
					}},
					{"org user status", func() error {
						_, err := UpdateOrgUserStatusAudited(db, orgAdminA.Id, scopeA, OrgUserStatusInput{
							Id: memberA.Id, Status: disabled,
						})
						return err
					}},
					{"org user delete", func() error {
						return DeleteOrgUserAudited(db, orgAdminA.Id, scopeA, OrgUserDeleteInput{Id: memberA.Id})
					}},
					{"org user password reset", func() error {
						_, err := ResetOrgUserPasswordAudited(db, orgAdminA.Id, scopeA, OrgUserPasswordInput{
							Id: memberA.Id, Password: "s6-exp-rejected-pass",
						})
						return err
					}},
					{"default org provisioning", func() error {
						_, err := ProvisionDefaultOrgUser(db, DefaultOrgUserProvisionInput{Username: "s6-exp-rejected-prov"})
						return err
					}},
					{"device group create", func() error {
						return AllService.GroupService.DeviceGroupCreateInScope(scopeA, orgA.Id,
							&model.DeviceGroup{Name: "S6 Expiry Rejected DG"}, orgAdminA)
					}},
					{"peer assign", func() error {
						_, err := AllService.PeerService.AssignDeviceInScope(scopeA, peerRowID(t, peers, "s6-exp-peer-assign"), &memberA.Id, nil, orgAdminA)
						return err
					}},
					{"device token create", func() error {
						_, _, err := AllService.DeviceTokenService.CreateInScope(scopeA, orgA.Id,
							"s6-exp-rejected-token", []string{model.DeviceTokenScopeDevicesWrite}, 0, orgAdminA)
						return err
					}},
					{"peer create", func() error {
						return AllService.PeerService.Create(&model.Peer{
							Id: "s6-exp-rejected-peer", Uuid: "s6-exp-rejected-peer", UserId: memberA.Id,
							OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched,
						})
					}},
				}
				for _, tc := range rejected {
					tc := tc
					t.Run("rejects "+tc.name, func(t *testing.T) {
						stage6AssertLicenseExpiredError(t, tc.run())
					})
				}
				if got := countAllOrgUsers(t, db); got != usersBefore {
					t.Fatalf("users changed %d -> %d", usersBefore, got)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, ""); got != tokensBefore {
					t.Fatalf("tokens changed %d -> %d", tokensBefore, got)
				}
				if got := p2CountAudits(t, db); got != auditsBefore {
					t.Fatalf("audits changed %d -> %d", auditsBefore, got)
				}
				if got := orgUsersCountRows(t, db, &model.DeviceGroup{}, ""); got != deviceGroupsBefore {
					t.Fatalf("device groups changed %d -> %d", deviceGroupsBefore, got)
				}
				if got := orgUsersCountRows(t, db, &model.Peer{}, ""); got != peersBefore {
					t.Fatalf("peers changed %d -> %d", peersBefore, got)
				}
				if got := orgUsersCountRows(t, db, &model.DeviceApiToken{}, ""); got != deviceTokensBefore {
					t.Fatalf("device tokens changed %d -> %d", deviceTokensBefore, got)
				}
				if got := orgUsersCountRows(t, db, &model.AddressBook{}, ""); got != addressBooksBefore {
					t.Fatalf("address books changed %d -> %d", addressBooksBefore, got)
				}
				storedMember := loadUser(t, db, memberA.Id)
				if storedMember.Status != storedMemberBefore.Status || storedMember.Email != storedMemberBefore.Email ||
					storedMember.Password != storedMemberBefore.Password || storedMember.OrgRole != storedMemberBefore.OrgRole ||
					storedMember.Nickname != storedMemberBefore.Nickname {
					t.Fatalf("rejected mutation changed member: before=%+v after=%+v", storedMemberBefore, storedMember)
				}
				storedAssignPeer := loadPeer(t, db, peerRowID(t, peers, "s6-exp-peer-assign"))
				if storedAssignPeer.UserId != 0 || storedAssignPeer.GroupId != 0 ||
					storedAssignPeer.AssignmentState != model.PeerAssignmentStateNone || storedAssignPeer.OrganizationId != orgA.Id {
					t.Fatalf("rejected assign changed peer: %+v", storedAssignPeer)
				}
				if got := orgUsersCountRows(t, db, &model.DeviceGroup{}, "name = ?", "S6 Expiry Rejected DG"); got != 0 {
					t.Fatalf("rejected device group wrote %d rows", got)
				}
				if got := orgUsersCountRows(t, db, &model.DeviceApiToken{}, "name = ?", "s6-exp-rejected-token"); got != 0 {
					t.Fatalf("rejected device token wrote %d rows", got)
				}
				if got := orgUsersCountRows(t, db, &model.Peer{}, "id = ?", "s6-exp-rejected-peer"); got != 0 {
					t.Fatalf("rejected peer create wrote %d rows", got)
				}

				lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
				AllService.PeerService.ClaimLookup = lookup
				cliUser := env.createUser("s6-exp-cli-user", model.RoleSelfService, orgA.Id, model.OrgRoleMember, enabled)
				key := CanonicalIdentityKey(cliUser.Username)
				if key == nil {
					t.Fatal("cli username key is nil")
				}
				if err := db.Model(&model.User{}).Where("id = ?", cliUser.Id).Update("username_key", *key).Error; err != nil {
					t.Fatal(err)
				}
				cliPeer := seedDeviceCliPeer(t, db, lookup, 0xE2)
				cliToken := &model.DeviceApiToken{
					OrganizationId: orgA.Id, Name: "s6-exp-cli-token",
					TokenHash: mfaDigest("s6-exp-cli-token"), Scopes: model.DeviceTokenScopeDevicesWrite,
					ExpiresAt: 4102444800,
				}
				if err := db.Create(cliToken).Error; err != nil {
					t.Fatal(err)
				}
				beforeCLI := loadPeer(t, db, cliPeer.RowId)
				result := AllService.PeerService.AssignDeviceCliForToken(DeviceCliAssignment{
					Id: cliPeer.Id, Uuid: cliPeer.Uuid, UserName: cliString(cliUser.Username),
				}, cliToken)
				assertDeviceCliLines(t, result, []string{"device: license expired", "user_name: aborted"})
				p6bPeerUnchanged(t, beforeCLI, loadPeer(t, db, cliPeer.RowId), "expired CLI assign")
				cliAudits := env.auditRows(orgA.Id, model.ServerAuditActionDeviceCli)
				if len(cliAudits) != 1 || cliAudits[0].Result != model.ServerAuditResultFailure ||
					!strings.Contains(cliAudits[0].Context, "cause=license_expired") {
					t.Fatalf("expired CLI audits = %+v", cliAudits)
				}
				if got := p2CountAudits(t, db); got != auditsBefore+1 {
					t.Fatalf("audits after CLI = %d, want %d", got, auditsBefore+1)
				}

				// Q10-A allowed mutations stay available under enforced expiry.
				statusGuid := "s6-exp-status-guid"
				statusPeer := &model.Peer{
					Id: "s6-exp-status-peer", Uuid: "s6-exp-status-peer", Guid: &statusGuid,
					OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateNone,
				}
				if err := db.Create(statusPeer).Error; err != nil {
					t.Fatal(err)
				}
				usePeerLifecycle(t, &fakePeerLifecycle{
					statusResult: PeerMutationApplied,
					getResults: map[string]*PeerRegistration{
						statusGuid: {Guid: statusGuid, Id: statusPeer.Id, Uuid: statusPeer.Uuid, Status: 1},
					},
				})
				if err := AllService.PeerService.SetHbbsStatusInScope(scopeA, statusPeer.RowId, 1, orgAdminA); err != nil {
					t.Fatalf("expired peer status: %v", err)
				}
				storedStatusPeer := loadPeer(t, db, statusPeer.RowId)
				if storedStatusPeer.HbbsStatus == nil || *storedStatusPeer.HbbsStatus != 1 || storedStatusPeer.HbbsStatusAt == 0 {
					t.Fatalf("expired peer status projection = %+v", storedStatusPeer)
				}
				deleteGuid := "s6-exp-delete-guid"
				deletePeer := &model.Peer{
					Id: "s6-exp-delete-peer", Uuid: "s6-exp-delete-peer", Guid: &deleteGuid,
					OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateNone,
				}
				if err := db.Create(deletePeer).Error; err != nil {
					t.Fatal(err)
				}
				usePeerLifecycle(t, &fakePeerLifecycle{statusResult: PeerMutationApplied})
				deleteOutcome, err := AllService.PeerService.DeleteDeviceInScope(scopeA, deletePeer.RowId, orgAdminA)
				if err != nil || deleteOutcome.Result != PeerDeleteResultDeleted {
					t.Fatalf("expired peer delete = %+v err=%v", deleteOutcome, err)
				}
				if storedDelete := loadPeer(t, db, deletePeer.RowId); storedDelete.MatchState != model.PeerMatchStateRegistrationGone {
					t.Fatalf("expired peer delete projection = %+v", storedDelete)
				}
				updateDG := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "S6 Expiry DG Before"}
				deleteDG := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "S6 Expiry DG Delete"}
				for _, row := range []*model.DeviceGroup{updateDG, deleteDG} {
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := AllService.GroupService.DeviceGroupUpdateInScope(scopeA,
					&model.DeviceGroup{IdModel: updateDG.IdModel, Name: "S6 Expiry DG After"}, orgAdminA); err != nil {
					t.Fatalf("expired device group update: %v", err)
				}
				if storedDG := loadDeviceGroup(t, db, updateDG.Id); storedDG.Name != "S6 Expiry DG After" {
					t.Fatalf("expired device group update projection = %+v", storedDG)
				}
				if err := AllService.GroupService.DeviceGroupDeleteInScope(scopeA, deleteDG.Id, orgAdminA); err != nil {
					t.Fatalf("expired device group delete: %v", err)
				}
				if err := db.First(&model.DeviceGroup{}, deleteDG.Id).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("expired device group delete lookup = %v", err)
				}

				remediated, err := CreateOrganizationAudited(db, globalAdmin, &model.Organization{Name: "S6 Expired Remediation", SeatLimit: 1})
				if err != nil || remediated.Id == 0 {
					t.Fatalf("expired org create = %+v err=%v", remediated, err)
				}
				if got := orgUsersCountRows(t, db, &model.Group{}, "organization_id = ?", remediated.Id); got != 2 {
					t.Fatalf("remediated org groups = %d, want 2", got)
				}
				updatedOrg, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
					Id: remediated.Id, Name: strPtr("S6 Expired Remediation 2"), SeatLimit: intPtr(2),
				})
				if err != nil || updatedOrg.Name != "S6 Expired Remediation 2" || updatedOrg.SeatLimit != 2 {
					t.Fatalf("expired org update = %+v err=%v", updatedOrg, err)
				}
				disabledOrgResult, _, err := DisableOrganizationAudited(db, globalAdmin, remediated.Id)
				if err != nil || disabledOrgResult.Status != model.OrganizationStatusDisabled {
					t.Fatalf("expired org disable = %+v err=%v", disabledOrgResult, err)
				}
				statusEnabled := model.OrganizationStatusEnabled
				reenabled, err := UpdateOrganizationAudited(db, globalAdmin, OrganizationUpdateInput{
					Id: remediated.Id, Status: &statusEnabled,
				})
				if err != nil || reenabled.Status != model.OrganizationStatusEnabled {
					t.Fatalf("expired org re-enable = %+v err=%v", reenabled, err)
				}
				if _, _, err := DisableOrganizationAudited(db, globalAdmin, remediated.Id); err != nil {
					t.Fatalf("expired org disable again: %v", err)
				}
				if err := DeleteOrganizationAudited(db, globalAdmin, remediated.Id); err != nil {
					t.Fatalf("expired org delete: %v", err)
				}
				if err := db.First(&model.Organization{}, remediated.Id).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("deleted remediated org lookup = %v", err)
				}
				if got := orgUsersCountRows(t, db, &model.Group{}, "organization_id = ?", remediated.Id); got != 0 {
					t.Fatalf("deleted remediated org groups = %d, want 0", got)
				}
				if got := orgUsersCountRows(t, db, &model.ServerAudit{},
					"action = ? AND object_id = ?", model.ServerAuditActionOrganizationDelete, uintString(remediated.Id)); got != 1 {
					t.Fatalf("remediated delete audits = %d, want 1", got)
				}
			})

			t.Run("disabled org takes precedence under expired", func(t *testing.T) {
				if _, err := ResolveOrgContext(db, disabledMember.Id, "", false); !errors.Is(err, ErrOrgContextDenied) {
					t.Fatalf("disabled context error = %v", err)
				}
				if _, err := ResolvePrincipal(db, disabledMember.Id); !errors.Is(err, ErrOrgContextDenied) {
					t.Fatalf("disabled principal error = %v", err)
				}
				auditsBefore := p2CountAudits(t, db)
				usersBefore := countAllOrgUsers(t, db)
				if _, err := CreateOrgUserAudited(db, globalAdmin.Id, scopeDisabled, OrgUserCreateInput{
					Username: "s6-exp-disabled-create",
				}); !errors.Is(err, ErrOrganizationDisabled) {
					t.Fatalf("disabled org create error = %v, want ErrOrganizationDisabled", err)
				}
				if _, err := UpdateOrgUserStatusAudited(db, globalAdmin.Id, scopeDisabled, OrgUserStatusInput{
					Id: disabledMember.Id, Status: disabled,
				}); !errors.Is(err, ErrOrganizationDisabled) {
					t.Fatalf("disabled org status error = %v, want ErrOrganizationDisabled", err)
				}
				if countAllOrgUsers(t, db) != usersBefore || p2CountAudits(t, db) != auditsBefore {
					t.Fatal("disabled-org rejected mutations changed state or wrote audit")
				}
				if stored := loadUser(t, db, disabledMember.Id); stored.Status != enabled {
					t.Fatalf("disabled org member changed: %+v", stored)
				}
			})

			t.Run("profile off ignores stored expired license", func(t *testing.T) {
				tokensBefore := orgUsersCountRows(t, db, &model.UserToken{}, "")
				if err := env.svc.SetProfile(model.LicenseProfileOff, true); err != nil {
					t.Fatal(err)
				}
				stage6AssertLicenseState(t, env.svc, model.LicenseStateExpired, false)
				offStatus, err := OrgLicenseStatusForScope(db, scopeA)
				if err != nil || offStatus.State != model.LicenseStateExpired || offStatus.Enforced {
					t.Fatalf("profile off license projection = %+v err=%v", offStatus, err)
				}
				offCreated, err := CreateOrgUserAudited(db, orgAdminA.Id, scopeA, OrgUserCreateInput{Username: "s6-exp-off-created"})
				if err != nil || offCreated.OrganizationId != orgA.Id {
					t.Fatalf("profile off create = %+v err=%v", offCreated, err)
				}
				offDG := &model.DeviceGroup{Name: "S6 Expiry Off DG"}
				if err := AllService.GroupService.DeviceGroupCreateInScope(scopeA, orgA.Id, offDG, orgAdminA); err != nil {
					t.Fatalf("profile off device group create: %v", err)
				}
				offGuid := "s6-exp-off-peer-guid"
				offPeer := &model.Peer{
					Id: "s6-exp-off-peer", Uuid: "s6-exp-off-peer", Guid: &offGuid,
					OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateNone,
				}
				if err := db.Create(offPeer).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := AllService.PeerService.AssignDeviceInScope(scopeA, offPeer.RowId, &memberA.Id, &offDG.Id, orgAdminA); err != nil {
					t.Fatalf("profile off peer assign: %v", err)
				}
				provisioned, err := ProvisionDefaultOrgUser(db, DefaultOrgUserProvisionInput{Username: "s6-exp-off-provisioned"})
				if err != nil || provisioned.OrganizationId != orgA.Id || provisioned.OrgRole != model.OrgRoleMember {
					t.Fatalf("profile off provisioning = %+v err=%v", provisioned, err)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, ""); got != tokensBefore {
					t.Fatalf("profile off off mutations changed tokens %d -> %d", tokensBefore, got)
				}
			})

			t.Run("renewal restores mutations without revoking sessions", func(t *testing.T) {
				if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
					t.Fatal(err)
				}
				stage6AssertLicenseState(t, env.svc, model.LicenseStateExpired, true)
				tokensBeforeRenewal := orgUsersCountRows(t, db, &model.UserToken{}, "")
				env.configureLicense(model.LicenseFeatureIDs(), nil, env.now.Add(-time.Hour), env.now.Add(24*time.Hour))
				stage6AssertLicenseState(t, env.svc, model.LicenseStateValid, true)
				renewStatus, err := OrgLicenseStatusForScope(db, scopeA)
				if err != nil || renewStatus.State != model.LicenseStateValid || !renewStatus.Enforced {
					t.Fatalf("renewed license projection = %+v err=%v", renewStatus, err)
				}
				renewedUser, err := CreateOrgUserAudited(db, orgAdminA.Id, scopeA, OrgUserCreateInput{Username: "s6-exp-renewed-created"})
				if err != nil || renewedUser.OrganizationId != orgA.Id {
					t.Fatalf("renewed create = %+v err=%v", renewedUser, err)
				}
				renewedDG := &model.DeviceGroup{Name: "S6 Expiry Renewed DG"}
				if err := AllService.GroupService.DeviceGroupCreateInScope(scopeA, orgA.Id, renewedDG, orgAdminA); err != nil {
					t.Fatalf("renewed device group create: %v", err)
				}
				renewGuid := "s6-exp-renew-peer-guid"
				renewPeer := &model.Peer{
					Id: "s6-exp-renew-peer", Uuid: "s6-exp-renew-peer", Guid: &renewGuid,
					OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched,
					AssignmentState: model.PeerAssignmentStateNone,
				}
				if err := db.Create(renewPeer).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := AllService.PeerService.AssignDeviceInScope(scopeA, renewPeer.RowId, &renewedUser.Id, &renewedDG.Id, orgAdminA); err != nil {
					t.Fatalf("renewed peer assign: %v", err)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, ""); got != tokensBeforeRenewal {
					t.Fatalf("renewal changed token count %d -> %d", tokensBeforeRenewal, got)
				}
				if got := orgUsersCountRows(t, db, &model.UserToken{}, "id = ?", orgAdminToken.Id); got != 1 {
					t.Fatalf("pre-expiry token rows after renewal = %d, want preserved", got)
				}
				if user, _, err := AllService.UserService.InfoByAccessTokenChecked(context.Background(), orgAdminToken.Token); err != nil || user.Id != orgAdminA.Id {
					t.Fatalf("token resolution after renewal = %+v err=%v", user, err)
				}
			})
		})
	}
}

func peerRowID(t *testing.T, peers []*model.Peer, id string) uint {
	t.Helper()
	for _, peer := range peers {
		if peer.Id == id {
			return peer.RowId
		}
	}
	t.Fatalf("peer %q not found", id)
	return 0
}

func loadDeviceGroup(t *testing.T, db *gorm.DB, id uint) model.DeviceGroup {
	t.Helper()
	var group model.DeviceGroup
	if err := db.First(&group, id).Error; err != nil {
		t.Fatalf("load device group %d: %v", id, err)
	}
	return group
}
