package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

func stage4PortabilityEnv(t *testing.T, db *gorm.DB) *orgUsersServiceEnv {
	t.Helper()
	env := newOrgUsersServiceEnv(t, db)
	env.cfg.App.OrganizationsEnabled = true
	global.Config.App.OrganizationsEnabled = true
	AllService.ShareRecordService = &ShareRecordService{}
	AllService.AccessService = &AccessService{}
	AllService.AuditService = &AuditService{}
	AllService.LoginLogService = &LoginLogService{}
	AllService.DeviceTokenService = &DeviceTokenService{}
	AllService.DeviceDeploymentService = &DeviceDeploymentService{}
	return env
}

func stage4PortabilityGuid(n int) string {
	return fmt.Sprintf("%032x", 0x5100+n)
}

func stage4PortabilityPeer(t *testing.T, db *gorm.DB, id, guid string, mutate func(*model.Peer)) *model.Peer {
	t.Helper()
	peer := &model.Peer{
		Id: id, Guid: &guid, MatchState: model.PeerMatchStateMatched,
		HbbsStatus: statusPtr(0), HbbsStatusAt: 100,
	}
	if mutate != nil {
		mutate(peer)
	}
	if err := db.Create(peer).Error; err != nil {
		t.Fatalf("create peer %q: %v", id, err)
	}
	return peer
}

func stage4PortabilityClearModels() []any {
	return []any{
		&model.AuditConn{}, &model.AuditFile{}, &model.LoginLog{},
		&model.UserGroupRule{}, &model.DeviceGroupGrant{},
		&model.AddressBookCollectionRule{}, &model.AddressBook{}, &model.AddressBookCollection{},
		&model.ShareRecord{}, &model.UserToken{}, &model.UserThird{}, &model.MFAChallenge{},
		&model.DeviceDeployment{}, &model.DeviceApiToken{}, &model.AccessPolicy{},
		&model.Peer{}, &model.ServerAudit{}, &model.DeviceGroup{},
		&model.Oauth{}, &model.LicenseActivation{}, &model.License{},
		&model.User{}, &model.Group{}, &model.Organization{},
	}
}

func clearStage4PortabilityRows(db *gorm.DB) error {
	for _, value := range stage4PortabilityClearModels() {
		if err := db.Session(&gorm.Session{AllowGlobalUpdate: true}).
			Where("1 = 1").Delete(value).Error; err != nil {
			return fmt.Errorf("clear %T: %w", value, err)
		}
	}
	return nil
}

func TestStage4CrossEnginePortability(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skipf("%s not configured", spec.env)
			}
			if err := db.AutoMigrate(
				&model.DeviceGroup{}, &model.DeviceDeployment{}, &model.DeviceApiToken{},
				&model.AccessPolicy{}, &model.UserGroupRule{}, &model.ShareRecord{},
				&model.LoginLog{}, &model.AuditConn{}, &model.AuditFile{},
			); err != nil {
				t.Fatalf("migrate stage4 portability tables on %s: %v", spec.name, err)
			}
			if err := clearStage4PortabilityRows(db); err != nil {
				t.Fatalf("clear stage4 portability rows on %s: %v", spec.name, err)
			}
			t.Cleanup(func() {
				if err := clearStage4PortabilityRows(db); err != nil {
					t.Errorf("clear stage4 portability rows on %s: %v", spec.name, err)
				}
			})
			reset := func(t *testing.T) {
				t.Helper()
				if err := clearStage4PortabilityRows(db); err != nil {
					t.Fatalf("clear stage4 portability rows: %v", err)
				}
			}

			t.Run("derived_scoping", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Scope A", 0)
				orgB := env.createOrg("Stage4 Scope B", 0)
				userA := env.createUser("stage4-scope-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				userB := env.createUser("stage4-scope-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				dgB := &model.DeviceGroup{OrganizationId: orgB.Id, Name: "Stage4 B devices"}
				if err := db.Create(dgB).Error; err != nil {
					t.Fatal(err)
				}
				stage4PortabilityPeer(t, db, "stage4-peer-a", stage4PortabilityGuid(1), func(p *model.Peer) {
					p.UserId = userA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-peer-b", stage4PortabilityGuid(2), func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-peer-group-b", stage4PortabilityGuid(3), func(p *model.Peer) {
					p.GroupId = dgB.Id
				})
				stage4PortabilityPeer(t, db, "stage4-peer-unowned", stage4PortabilityGuid(4), nil)

				scopeA := env.scope(orgA.Id)
				tx, err := PeerScopeQuery(db.Model(&model.Peer{}), scopeA)
				if err != nil {
					t.Fatalf("PeerScopeQuery: %v", err)
				}
				var peers []model.Peer
				if err := tx.Scopes(model.PeerCatalogScope()).Select("peers.*").Find(&peers).Error; err != nil {
					t.Fatalf("scoped peer query: %v", err)
				}
				if len(peers) != 1 || peers[0].Id != "stage4-peer-a" {
					t.Fatalf("PeerScopeQuery org A = %+v, want only stage4-peer-a", peers)
				}
				byUsers, err := AllService.PeerService.ListByUserIdsCheckedInScope(
					scopeA, []uint{userA.Id, userB.Id}, 1, 10)
				if err != nil {
					t.Fatalf("ListByUserIdsCheckedInScope: %v", err)
				}
				if byUsers.Total != 1 || len(byUsers.Peers) != 1 || byUsers.Peers[0].Id != "stage4-peer-a" {
					t.Fatalf("ListByUserIdsCheckedInScope org A = %+v", byUsers)
				}
				listed, err := AllService.PeerService.ListCheckedInScope(scopeA, 1, 10, nil)
				if err != nil {
					t.Fatalf("PeerService.ListCheckedInScope: %v", err)
				}
				if listed.Total != 1 || len(listed.Peers) != 1 || listed.Peers[0].Id != "stage4-peer-a" {
					t.Fatalf("PeerService.ListCheckedInScope org A = %+v", listed)
				}

				colA := &model.AddressBookCollection{UserId: userA.Id, Name: "Stage4 A collection"}
				colB := &model.AddressBookCollection{UserId: userB.Id, Name: "Stage4 B collection"}
				for _, collection := range []*model.AddressBookCollection{colA, colB} {
					if err := db.Create(collection).Error; err != nil {
						t.Fatal(err)
					}
				}
				tx, err = ScopedUserOwnedQuery(
					db.Model(&model.AddressBookCollection{}), scopeA, "address_book_collections")
				if err != nil {
					t.Fatalf("ScopedUserOwnedQuery collections: %v", err)
				}
				var collections []model.AddressBookCollection
				if err := tx.Find(&collections).Error; err != nil {
					t.Fatalf("scoped collections query: %v", err)
				}
				if len(collections) != 1 || collections[0].Id != colA.Id {
					t.Fatalf("ScopedUserOwnedQuery collections org A = %+v, want %d", collections, colA.Id)
				}
				for i, userID := range []uint{userA.Id, userB.Id} {
					share := &model.ShareRecord{
						UserId: userID, PeerId: "stage4-peer", ShareToken: fmt.Sprintf("stage4-share-%d", i),
						Password: "x", CredentialFormat: model.ShareCredentialHash,
					}
					if err := db.Create(share).Error; err != nil {
						t.Fatal(err)
					}
				}
				shares, err := AllService.ShareRecordService.ListCheckedInScope(scopeA, 1, 10, nil)
				if err != nil {
					t.Fatalf("ShareRecordService.ListCheckedInScope: %v", err)
				}
				if shares.Total != 1 || len(shares.ShareRecords) != 1 || shares.ShareRecords[0].UserId != userA.Id {
					t.Fatalf("ShareRecordService.ListCheckedInScope org A = %+v", shares)
				}
			})

			t.Run("acl_evaluator", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 ACL A", 0)
				orgB := env.createOrg("Stage4 ACL B", 0)
				subjectGroupA := env.addOrgGroup(orgA.Id, "Stage4 ACL subject A")
				ownerGroupA := env.addOrgGroup(orgA.Id, "Stage4 ACL owner A")
				subjectGroupB := env.addOrgGroup(orgB.Id, "Stage4 ACL subject B")
				ownerGroupB := env.addOrgGroup(orgB.Id, "Stage4 ACL owner B")
				createUser := func(name string, orgID, groupID uint) *model.User {
					t.Helper()
					user := env.createUser(name, model.RoleSelfService, orgID, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
					if err := db.Model(user).Update("group_id", groupID).Error; err != nil {
						t.Fatal(err)
					}
					user.GroupId = groupID
					return user
				}
				subjectA := createUser("stage4-acl-subject-a", orgA.Id, subjectGroupA.Id)
				ownerA := createUser("stage4-acl-owner-a", orgA.Id, ownerGroupA.Id)
				subjectB := createUser("stage4-acl-subject-b", orgB.Id, subjectGroupB.Id)
				ownerB := createUser("stage4-acl-owner-b", orgB.Id, ownerGroupB.Id)
				dgA := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "Stage4 ACL A devices"}
				dg0 := &model.DeviceGroup{OrganizationId: 0, Name: "Stage4 ACL zero devices"}
				for _, group := range []*model.DeviceGroup{dgA, dg0} {
					if err := db.Create(group).Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := db.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedLoggedIn,
				}).Error; err != nil {
					t.Fatal(err)
				}
				for _, rule := range []*model.UserGroupRule{
					{FromGroupId: subjectGroupA.Id, ToGroupId: ownerGroupA.Id},
					{FromGroupId: subjectGroupA.Id, ToGroupId: ownerGroupB.Id},
				} {
					if err := db.Create(rule).Error; err != nil {
						t.Fatal(err)
					}
				}
				for _, grant := range []*model.DeviceGroupGrant{
					{DeviceGroupId: dgA.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectB.Id},
					{DeviceGroupId: dg0.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectA.Id},
				} {
					if err := db.Create(grant).Error; err != nil {
						t.Fatal(err)
					}
				}
				peerOwnerA := stage4PortabilityPeer(t, db, "stage4-acl-owner-a-peer", stage4PortabilityGuid(21), func(p *model.Peer) {
					p.UserId = ownerA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				peerOwnerB := stage4PortabilityPeer(t, db, "stage4-acl-owner-b-peer", stage4PortabilityGuid(22), func(p *model.Peer) {
					p.UserId = ownerB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				peerDGA := stage4PortabilityPeer(t, db, "stage4-acl-dg-a-peer", stage4PortabilityGuid(23), func(p *model.Peer) {
					p.GroupId = dgA.Id
				})
				peerDG0 := stage4PortabilityPeer(t, db, "stage4-acl-dg-zero-peer", stage4PortabilityGuid(24), func(p *model.Peer) {
					p.GroupId = dg0.Id
				})
				unassigned := stage4PortabilityPeer(t, db, "stage4-acl-unassigned-peer", stage4PortabilityGuid(25), nil)
				decide := func(peer *model.Peer, operatorID uint, anonymous bool) model.AccessDecision {
					t.Helper()
					decision, err := DecideRegistrationAccess(
						db, *peer.Guid, operatorID, anonymous, model.AccessRoutePunch, "")
					if err != nil {
						t.Fatalf("DecideRegistrationAccess(%s): %v", peer.Id, err)
					}
					return decision
				}
				if got := decide(peerOwnerA, subjectA.Id, false); !got.Allow || got.Reason != model.AccessReasonUserGroupRule {
					t.Fatalf("same-org ACL rule = %+v, want allow user_group_rule", got)
				}
				if got := decide(peerOwnerB, subjectA.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("cross-org manual rule = %+v, want organization_denied", got)
				}
				if got := decide(peerDGA, subjectA.Id, false); got.Allow || got.Reason != model.AccessReasonNoGrant {
					t.Fatalf("manual foreign grant for org A subject = %+v, want no_grant", got)
				}
				if got := decide(peerDGA, subjectB.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("cross-org subject on org A device = %+v, want organization_denied", got)
				}
				if got := decide(peerDG0, subjectA.Id, false); got.Allow || got.Reason != model.AccessReasonOrganizationDenied {
					t.Fatalf("manual grant on org-zero target = %+v, want organization_denied", got)
				}
				if got := decide(unassigned, subjectA.Id, false); !got.Allow || got.Reason != model.AccessReasonUnassignedLoggedIn {
					t.Fatalf("global unassigned logged_in policy = %+v, want allow unassigned_logged_in", got)
				}
				if got := decide(unassigned, 0, true); got.Allow || got.Reason != model.AccessReasonUnassignedLoginRequired {
					t.Fatalf("anonymous unassigned logged_in policy = %+v, want unassigned_login_required", got)
				}
			})

			t.Run("oauth_email", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 OAuth Default", 0)
				orgB := env.createOrg("Stage4 OAuth Other", 0)
				userB := env.createUser("stage4-oauth-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				if err := db.Model(userB).Update("email", "Other.User@Example.COM").Error; err != nil {
					t.Fatal(err)
				}
				userA := env.createUser("stage4-oauth-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				if err := db.Model(userA).Update("email", "Default.User@Example.COM").Error; err != nil {
					t.Fatal(err)
				}

				userService := &UserService{}
				if got, err := userService.resolveOauthEmailTarget(db, nil, strings.ToLower("Other.User@Example.COM")); !errors.Is(err, ErrOauthEmailLinkRejected) || got != nil {
					t.Fatalf("cross-org OAuth email resolution = %+v, %v; want ErrOauthEmailLinkRejected", got, err)
				}
				got, err := userService.resolveOauthEmailTarget(db, nil, "default.user@example.com")
				if err != nil || got == nil || got.Id != userA.Id {
					t.Fatalf("default-org OAuth email resolution = %+v, %v; want user %d", got, err, userA.Id)
				}
				if err := userService.UpdateLdapProfile(
					userA.Id, "stage4-oauth-a-ldap", "Updated.User@Example.COM", "Stage4 LDAP",
				); err != nil {
					t.Fatalf("UpdateLdapProfile: %v", err)
				}
				var stored model.User
				if err := db.First(&stored, userA.Id).Error; err != nil {
					t.Fatal(err)
				}
				if stored.Username != "stage4-oauth-a-ldap" || stored.Email != "Updated.User@Example.COM" ||
					stored.Nickname != "Stage4 LDAP" || stored.Role != model.RoleSelfService ||
					stored.Status != model.COMMON_STATUS_ENABLE || stored.OrganizationId != orgA.Id ||
					stored.OrgRole != model.OrgRoleMember {
					t.Fatalf("UpdateLdapProfile stored = %+v, want updated profile with preserved role/status/org", stored)
				}
				if got, err := userService.resolveOauthEmailTarget(db, nil, "updated.user@example.com"); err != nil || got == nil || got.Id != userA.Id {
					t.Fatalf("updated mixed-case OAuth email resolution = %+v, %v; want user %d", got, err, userA.Id)
				}
			})

			t.Run("audit_scoping", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Audit A", 0)
				orgB := env.createOrg("Stage4 Audit B", 0)
				userA := env.createUser("stage4-audit-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				userB := env.createUser("stage4-audit-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				dgA := &model.DeviceGroup{OrganizationId: orgA.Id, Name: "Stage4 Audit A devices"}
				if err := db.Create(dgA).Error; err != nil {
					t.Fatal(err)
				}
				guidA := stage4PortabilityGuid(41)
				guidB := stage4PortabilityGuid(42)
				guidGroupA := stage4PortabilityGuid(43)
				stage4PortabilityPeer(t, db, "stage4-audit-reporter-a", guidA, func(p *model.Peer) {
					p.UserId = userA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-reporter-b", guidB, func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-reporter-group-a", guidGroupA, func(p *model.Peer) {
					p.GroupId = dgA.Id
				})
				stage4PortabilityPeer(t, db, "stage4-audit-source-a", stage4PortabilityGuid(44), func(p *model.Peer) {
					p.UserId = userA.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-source-b", stage4PortabilityGuid(45), func(p *model.Peer) {
					p.UserId = userB.Id
					p.AssignmentState = model.PeerAssignmentStateVerified
				})
				stage4PortabilityPeer(t, db, "stage4-audit-source-group-a", stage4PortabilityGuid(46), func(p *model.Peer) {
					p.GroupId = dgA.Id
				})

				audits := &AuditService{}
				connBy := map[string]*model.AuditConn{}
				connEvents := []struct {
					name, guid, from string
					wantOrg          uint
				}{
					{"same-owner", guidA, "stage4-audit-source-a", orgA.Id},
					{"same-group", guidGroupA, "stage4-audit-source-group-a", orgA.Id},
					{"cross-org", guidA, "stage4-audit-source-b", 0},
					{"unknown-source", guidA, "stage4-audit-missing", 0},
					{"foreign-org", guidB, "stage4-audit-source-b", orgB.Id},
				}
				for i, event := range connEvents {
					guid := event.guid
					row := &model.AuditConn{
						Action: model.AuditActionNew, ConnId: int64(100 + i), PeerId: "stage4-target",
						Uuid: projectionBase64Uuid(byte(0x60 + i)), FromPeer: event.from,
						Nonce: fmt.Sprintf("stage4-conn-%d", i+1), RegistrationGuid: &guid,
						Source: model.AuditSourceClient, OrganizationId: 99999,
					}
					if err := audits.RecordAuditConn(row); err != nil {
						t.Fatalf("RecordAuditConn(%s): %v", event.name, err)
					}
					var stored model.AuditConn
					if err := db.First(&stored, row.Id).Error; err != nil {
						t.Fatal(err)
					}
					if stored.OrganizationId != event.wantOrg {
						t.Fatalf("RecordAuditConn(%s) organization = %d, want %d", event.name, stored.OrganizationId, event.wantOrg)
					}
					connBy[event.name] = &stored
				}
				fileEvents := []struct {
					name, guid, from string
					wantOrg          uint
				}{
					{"same-owner", guidA, "stage4-audit-source-a", orgA.Id},
					{"same-group", guidGroupA, "stage4-audit-source-group-a", orgA.Id},
					{"cross-org", guidA, "stage4-audit-source-b", 0},
					{"unknown-source", guidA, "stage4-audit-missing", 0},
					{"foreign-org", guidB, "stage4-audit-source-b", orgB.Id},
				}
				for i, event := range fileEvents {
					guid := event.guid
					row := &model.AuditFile{
						PeerId: "stage4-target", FromPeer: event.from, Path: "/tmp/stage4-audit",
						Info: "{}", Uuid: "stage4-audit-file", ConnId: int64(200 + i),
						Nonce: fmt.Sprintf("stage4-file-%d", i+1), RegistrationGuid: &guid,
						Source: model.AuditSourceClient, OrganizationId: 99999,
					}
					if err := audits.RecordAuditFile(row); err != nil {
						t.Fatalf("RecordAuditFile(%s): %v", event.name, err)
					}
					var stored model.AuditFile
					if err := db.First(&stored, row.Id).Error; err != nil {
						t.Fatal(err)
					}
					if stored.OrganizationId != event.wantOrg {
						t.Fatalf("RecordAuditFile(%s) organization = %d, want %d", event.name, stored.OrganizationId, event.wantOrg)
					}
				}

				scopeA := env.scope(orgA.Id)
				connList, err := audits.AuditConnListCheckedInScope(scopeA, 1, 20, nil)
				if err != nil || connList.Total != 2 || len(connList.AuditConns) != 2 {
					t.Fatalf("AuditConnListCheckedInScope org A = %+v, err=%v", connList, err)
				}
				for _, row := range connList.AuditConns {
					if row.OrganizationId != orgA.Id {
						t.Fatalf("AuditConnListCheckedInScope org A leaked %+v", row)
					}
				}
				fileList, err := audits.AuditFileListCheckedInScope(scopeA, 1, 20, nil)
				if err != nil || fileList.Total != 2 || len(fileList.AuditFiles) != 2 {
					t.Fatalf("AuditFileListCheckedInScope org A = %+v, err=%v", fileList, err)
				}
				for _, row := range fileList.AuditFiles {
					if row.OrganizationId != orgA.Id {
						t.Fatalf("AuditFileListCheckedInScope org A leaked %+v", row)
					}
				}
				for _, id := range []uint{connBy["foreign-org"].Id, connBy["cross-org"].Id} {
					if err := audits.DeleteAuditConnInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
						t.Fatalf("DeleteAuditConnInScope(%d) error = %v, want ErrRecordNotFound", id, err)
					}
				}
				if row := audits.ConnInfoById(connBy["foreign-org"].Id); row.Id != connBy["foreign-org"].Id {
					t.Fatal("foreign audit conn delete changed the row")
				}
				if err := audits.DeleteAuditConnInScope(scopeA, connBy["same-owner"].Id); err != nil {
					t.Fatalf("own audit conn delete: %v", err)
				}
				if err := audits.BatchDeleteAuditConnInScope(
					scopeA, []uint{connBy["same-group"].Id, connBy["foreign-org"].Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("mixed audit conn batch delete error = %v, want ErrRecordNotFound", err)
				}
				if row := audits.ConnInfoById(connBy["same-group"].Id); row.Id != connBy["same-group"].Id {
					t.Fatal("mixed audit conn batch deleted an own row")
				}
				if err := audits.BatchDeleteAuditConnInScope(scopeA, []uint{connBy["same-group"].Id}); err != nil {
					t.Fatalf("own audit conn batch delete: %v", err)
				}

				mkLog := func(orgID, userID uint) *model.LoginLog {
					row := &model.LoginLog{
						OrganizationId: orgID, UserId: userID, Client: model.LoginLogClientApp,
						Type: model.LoginLogTypeAccount, Ip: "192.0.2.1",
					}
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
					return row
				}
				logA1, logA2 := mkLog(orgA.Id, userA.Id), mkLog(orgA.Id, userA.Id)
				logB, log0 := mkLog(orgB.Id, userB.Id), mkLog(0, 0)
				logins := &LoginLogService{}
				loginList, err := logins.ListCheckedInScope(scopeA, 1, 20, nil)
				if err != nil || loginList.Total != 2 || len(loginList.LoginLogs) != 2 {
					t.Fatalf("LoginLogService.ListCheckedInScope org A = %+v, err=%v", loginList, err)
				}
				for _, row := range loginList.LoginLogs {
					if row.OrganizationId != orgA.Id {
						t.Fatalf("LoginLogService.ListCheckedInScope leaked %+v", row)
					}
				}
				for _, id := range []uint{logB.Id, log0.Id} {
					if _, err := logins.InfoByIdInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
						t.Fatalf("foreign login InfoByIdInScope(%d) error = %v, want ErrRecordNotFound", id, err)
					}
					if err := logins.DeleteInScope(scopeA, id); !errors.Is(err, gorm.ErrRecordNotFound) {
						t.Fatalf("foreign login DeleteInScope(%d) error = %v, want ErrRecordNotFound", id, err)
					}
				}
				if err := logins.BatchDeleteInScope(scopeA, []uint{logA1.Id, logB.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("mixed login batch delete error = %v, want ErrRecordNotFound", err)
				}
				var loginRemaining int64
				if err := db.Model(&model.LoginLog{}).Where("id IN ?", []uint{logA1.Id, logB.Id}).Count(&loginRemaining).Error; err != nil || loginRemaining != 2 {
					t.Fatalf("mixed login batch remaining = %d, err=%v, want 2", loginRemaining, err)
				}
				if err := logins.BatchDeleteInScope(scopeA, []uint{logA1.Id, logA2.Id, logA1.Id}); err != nil {
					t.Fatalf("own login batch delete: %v", err)
				}
				if err := db.Model(&model.LoginLog{}).Where("id IN ?", []uint{logA1.Id, logA2.Id}).Count(&loginRemaining).Error; err != nil || loginRemaining != 0 {
					t.Fatalf("own login batch remaining = %d, err=%v, want 0", loginRemaining, err)
				}
			})

			t.Run("deploy_org", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				orgA := env.createOrg("Stage4 Deploy A", 0)
				orgB := env.createOrg("Stage4 Deploy B", 0)
				tokenA, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgA.Id), "stage4-deploy-a", []string{model.DeviceTokenScopeDevicesWrite}, 0, nil)
				if err != nil {
					t.Fatalf("create org A deploy token: %v", err)
				}
				tokenB, _, err := AllService.DeviceTokenService.CreateForScope(
					env.scope(orgB.Id), "stage4-deploy-b", []string{model.DeviceTokenScopeDevicesWrite}, 0, nil)
				if err != nil {
					t.Fatalf("create org B deploy token: %v", err)
				}
				if err := db.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: true,
				}).Error; err != nil {
					t.Fatal(err)
				}
				lookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{}}
				const peerID = "stage4-deploy-peer"
				if got := AllService.DeviceDeploymentService.Deploy(
					peerID, deployUuidBase64(0x51), deployPkBase64(0x51), tokenA, lookup); got != DeviceDeployResultOK {
					t.Fatalf("org A Deploy = %q, want OK", got)
				}
				before := loadDeployment(t, db, peerID)
				if before.OrganizationId != orgA.Id || before.TokenId != tokenA.Id ||
					before.UuidHex != deployUuidHex(0x51) || before.ConsumedAt != 0 {
					t.Fatalf("org A deployment = %+v, want org %d token %d", before, orgA.Id, tokenA.Id)
				}
				if got := AllService.DeviceDeploymentService.Deploy(
					peerID, deployUuidBase64(0x52), deployPkBase64(0x52), tokenB, lookup); got != DeviceDeployResultIDTaken {
					t.Fatalf("foreign org Deploy = %q, want ID_TAKEN", got)
				}
				after := loadDeployment(t, db, peerID)
				if after.OrganizationId != orgA.Id || after.TokenId != tokenA.Id ||
					after.UuidHex != before.UuidHex || after.PkHex != before.PkHex ||
					after.ConsumedAt != before.ConsumedAt {
					t.Fatalf("foreign deploy changed row: before %+v after %+v", before, after)
				}
			})
		})
	}
}
