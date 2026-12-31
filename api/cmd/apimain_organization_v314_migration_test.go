package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

const (
	v314GuidDefaultOwner = "a1111111111111111111111111111111"
	v314GuidOtherOwner   = "a2222222222222222222222222222222"
	v314GuidConflictPeer = "a3333333333333333333333333333333"
	v314GuidGroupPeer    = "a4444444444444444444444444444444"
	v314GuidStaffPeer    = "a5555555555555555555555555555555"
	v314GuidUnknownPeer  = "a6666666666666666666666666666666"
	v314GuidUnverified   = "a7777777777777777777777777777777"
)

type organizationV314Fixture struct {
	defaultOrg, otherOrg     uint
	defaultGroup, otherGroup uint
	admin                    uint
	alice, alice2, bob       uint
	emptyEmail, spaceEmail   uint
	legacyUser, conflictUser uint
	collideA, collideB       uint
}

func seedOrganization313Fixture(t *testing.T, db *gorm.DB) organizationV314Fixture {
	t.Helper()
	mustNoError(t, autoMigrateModels(db))

	defaultOrg := model.Organization{Name: service.DefaultOrganizationName, Status: model.OrganizationStatusEnabled}
	mustNoError(t, db.Create(&defaultOrg).Error)
	mustNoError(t, service.EnsureOrganizationGroups(db, defaultOrg.Id))
	defaultGroup, err := service.DefaultGroupIdFor(db, defaultOrg.Id)
	mustNoError(t, err)

	otherOrg := &model.Organization{Name: "Other Org"}
	_, err = service.CreateOrganization(db, otherOrg)
	mustNoError(t, err)
	otherGroup, err := service.DefaultGroupIdFor(db, otherOrg.Id)
	mustNoError(t, err)

	mustNoError(t, db.Create(&model.Group{Name: "Legacy Group", Type: 3}).Error)
	deviceGroups := []model.DeviceGroup{
		{Name: "Default Devices", OrganizationId: defaultOrg.Id},
		{Name: "Other Devices", OrganizationId: otherOrg.Id},
		{Name: "Legacy Devices"},
	}
	for i := range deviceGroups {
		mustNoError(t, db.Create(&deviceGroups[i]).Error)
	}
	defaultDeviceGroup, otherDeviceGroup := deviceGroups[0], deviceGroups[1]

	newUser := func(user model.User) model.User {
		user.Status = model.COMMON_STATUS_ENABLE
		mustNoError(t, db.Create(&user).Error)
		return user
	}
	admin := newUser(model.User{Username: "admin", Role: model.RoleAdmin, OrganizationId: 0, OrgRole: "", GroupId: defaultGroup})
	alice := newUser(model.User{Username: "alice", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup, Email: " Alice@Example.com "})
	alice2 := newUser(model.User{Username: "alice2", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup, Email: "alice@example.com"})
	bob := newUser(model.User{Username: "bob", Role: model.RoleSelfService, OrganizationId: otherOrg.Id, OrgRole: model.OrgRoleMember, GroupId: otherGroup, Email: "bob@example.com"})
	emptyEmail := newUser(model.User{Username: "empty-email", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup})
	spaceEmail := newUser(model.User{Username: "space-email", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup, Email: "   "})
	legacyUser := newUser(model.User{Username: "legacy-user", Role: model.RoleSelfService, OrganizationId: 0, OrgRole: "", GroupId: 0, Email: "legacy@example.com"})
	conflictUser := newUser(model.User{Username: "conflict-user", Role: model.RoleSelfService, OrganizationId: 0, OrgRole: "", GroupId: otherGroup})
	collideA := newUser(model.User{Username: "collide", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup})
	collideB := newUser(model.User{Username: " collide ", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup})

	peers := []model.Peer{
		{Id: "peer-default-owner", UserId: alice.Id, GroupId: defaultDeviceGroup.Id, AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched, Guid: guidPtr(v314GuidDefaultOwner)},
		{Id: "peer-other-owner", UserId: bob.Id, GroupId: otherDeviceGroup.Id, AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched, Guid: guidPtr(v314GuidOtherOwner)},
		{Id: "peer-conflict-owner-group", UserId: bob.Id, GroupId: defaultDeviceGroup.Id, AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched, Guid: guidPtr(v314GuidConflictPeer)},
		{Id: "peer-group-fallback", GroupId: otherDeviceGroup.Id, AssignmentState: model.PeerAssignmentStateNone, MatchState: model.PeerMatchStateMatched, Guid: guidPtr(v314GuidGroupPeer)},
		{Id: "peer-staff-owner", UserId: admin.Id, GroupId: otherDeviceGroup.Id, AssignmentState: model.PeerAssignmentStateVerified, MatchState: model.PeerMatchStateMatched, Guid: guidPtr(v314GuidStaffPeer)},
		{Id: "peer-unknown", AssignmentState: model.PeerAssignmentStateNone, MatchState: model.PeerMatchStateMatched, Guid: guidPtr(v314GuidUnknownPeer)},
		{Id: "peer-unverified-owner", UserId: bob.Id, GroupId: defaultDeviceGroup.Id, AssignmentState: model.PeerAssignmentStateUnverified, MatchState: model.PeerMatchStateMatched, Guid: guidPtr(v314GuidUnverified)},
	}
	for i := range peers {
		mustNoError(t, db.Create(&peers[i]).Error)
	}
	for _, guid := range []*string{
		guidPtr(v314GuidDefaultOwner), guidPtr(v314GuidOtherOwner), guidPtr(v314GuidConflictPeer),
		guidPtr("ffffffffffffffffffffffffffffffff"), nil,
	} {
		mustNoError(t, db.Create(&model.AuditConn{Action: model.AuditActionNew, RegistrationGuid: guid}).Error)
		mustNoError(t, db.Create(&model.AuditFile{Info: "[]", Path: "/tmp", RegistrationGuid: guid}).Error)
	}
	mustNoError(t, db.Create(&model.AuditConn{OrganizationId: otherOrg.Id, Action: model.AuditActionNew, RegistrationGuid: guidPtr(v314GuidDefaultOwner)}).Error)
	mustNoError(t, db.Create(&model.AuditFile{OrganizationId: otherOrg.Id, Info: "[]", Path: "/tmp", RegistrationGuid: guidPtr(v314GuidDefaultOwner)}).Error)
	for _, userID := range []uint{alice.Id, bob.Id, admin.Id, 0, legacyUser.Id} {
		mustNoError(t, db.Create(&model.LoginLog{UserId: userID, Client: model.LoginLogClientWebAdmin}).Error)
	}
	mustNoError(t, db.Create(&model.DeviceApiToken{Name: "legacy-token", TokenHash: "token-legacy"}).Error)
	mustNoError(t, db.Create(&model.DeviceApiToken{Name: "other-token", TokenHash: "token-other", OrganizationId: otherOrg.Id}).Error)
	for _, deployment := range []model.DeviceDeployment{
		{Id: "peer-default-owner"},
		{Id: "unrelated-deploy"},
		{Id: "peer-other-owner"},
		{Id: "existing-other-deploy", OrganizationId: otherOrg.Id},
	} {
		mustNoError(t, db.Create(&deployment).Error)
	}
	for i := 0; i < 2; i++ {
		mustNoError(t, db.Create(&model.ServerAudit{OperatorUserId: admin.Id, Action: model.ServerAuditActionPeerDelete, Result: model.ServerAuditResultSuccess}).Error)
	}
	mustNoError(t, db.Create(&model.ServerAudit{OrganizationId: otherOrg.Id, OperatorUserId: admin.Id, Action: model.ServerAuditActionOrganizationUpdate, Result: model.ServerAuditResultSuccess}).Error)

	dropOrganizationSchema314(t, db)
	mustNoError(t, db.Create(&model.Version{Version: 313}).Error)
	mustNoError(t, db.Create(&model.DataMigration{Name: organizationBackfillMarker}).Error)
	return organizationV314Fixture{
		defaultOrg: defaultOrg.Id, otherOrg: otherOrg.Id,
		defaultGroup: defaultGroup, otherGroup: otherGroup,
		admin: admin.Id, alice: alice.Id, alice2: alice2.Id, bob: bob.Id,
		emptyEmail: emptyEmail.Id, spaceEmail: spaceEmail.Id,
		legacyUser: legacyUser.Id, conflictUser: conflictUser.Id,
		collideA: collideA.Id, collideB: collideB.Id,
	}
}

func withOrganizationsFlag(t *testing.T, enabled bool) {
	t.Helper()
	previousFlag := global.Config.App.OrganizationsEnabled
	previousServiceConfig := service.Config
	service.Config = nil
	global.Config.App.OrganizationsEnabled = enabled
	t.Cleanup(func() {
		global.Config.App.OrganizationsEnabled = previousFlag
		service.Config = previousServiceConfig
	})
}

func readUserByID(t *testing.T, db *gorm.DB, id uint) model.User {
	t.Helper()
	var user model.User
	if err := db.First(&user, id).Error; err != nil {
		t.Fatalf("read user %d: %v", id, err)
	}
	return user
}

func requireCanonicalKey(t *testing.T, label string, got *string, value string) {
	t.Helper()
	want := service.CanonicalIdentityKey(value)
	if want == nil || got == nil || *got != *want {
		t.Fatalf("%s key = %v, want %v", label, got, want)
	}
}

func assertPeerOrg(t *testing.T, db *gorm.DB, peerID string, want uint) {
	t.Helper()
	var peer model.Peer
	if err := db.Where("id = ?", peerID).First(&peer).Error; err != nil {
		t.Fatalf("read peer %s: %v", peerID, err)
	}
	if peer.OrganizationId != want {
		t.Fatalf("peer %s organization = %d, want %d", peerID, peer.OrganizationId, want)
	}
}

func assertOrganizationV314Upgrade(t *testing.T, db *gorm.DB, fx organizationV314Fixture) {
	t.Helper()
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
	}
	for _, marker := range []string{organizationBackfillMarker, organizationDataBackfillMarker} {
		if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", marker); got != 1 {
			t.Fatalf("marker %s count = %d, want 1", marker, got)
		}
	}
	if got := organizationRowCount(t, db, &model.MutationGuard{}, "name = ?", model.MutationGuardGlobal); got != 1 {
		t.Fatalf("mutation guard count = %d, want 1", got)
	}
	assertOrganizationIndexes(t, db)
	assertUniquenessIndex(t, db, &model.User{}, "idx_users_username_key", true)

	admin := readUserByID(t, db, fx.admin)
	if admin.OrganizationId != 0 || admin.OrgRole != "" {
		t.Fatalf("global staff attribution changed: org=%d role=%q", admin.OrganizationId, admin.OrgRole)
	}
	requireCanonicalKey(t, "admin username", admin.UsernameKey, "admin")

	alice := readUserByID(t, db, fx.alice)
	alice2 := readUserByID(t, db, fx.alice2)
	if alice.OrganizationId != fx.defaultOrg || alice2.OrganizationId != fx.defaultOrg {
		t.Fatalf("default-org users = %d/%d, want %d", alice.OrganizationId, alice2.OrganizationId, fx.defaultOrg)
	}
	for _, user := range []model.User{alice, alice2} {
		if !user.EmailLinkEligible || user.EmailKey == nil {
			t.Fatalf("historical non-empty email user %d eligible=%v key=%v", user.Id, user.EmailLinkEligible, user.EmailKey)
		}
	}
	if *alice.EmailKey != *alice2.EmailKey || *alice.EmailKey != *service.CanonicalIdentityKey("alice@example.com") {
		t.Fatalf("duplicate org emails keys = %q / %q, want shared canonical key", *alice.EmailKey, *alice2.EmailKey)
	}
	requireCanonicalKey(t, "alice username", alice.UsernameKey, "alice")
	requireCanonicalKey(t, "alice2 username", alice2.UsernameKey, "alice2")

	bob := readUserByID(t, db, fx.bob)
	if bob.OrganizationId != fx.otherOrg || !bob.EmailLinkEligible {
		t.Fatalf("other-org user = org %d eligible %v", bob.OrganizationId, bob.EmailLinkEligible)
	}
	requireCanonicalKey(t, "bob email", bob.EmailKey, "bob@example.com")

	for _, id := range []uint{fx.emptyEmail, fx.spaceEmail} {
		user := readUserByID(t, db, id)
		if user.EmailLinkEligible || user.EmailKey != nil {
			t.Fatalf("empty/whitespace email user %d eligible=%v key=%v, want false/nil", id, user.EmailLinkEligible, user.EmailKey)
		}
	}
	emptyEmail := readUserByID(t, db, fx.emptyEmail)
	requireCanonicalKey(t, "empty-email username", emptyEmail.UsernameKey, "empty-email")

	legacy := readUserByID(t, db, fx.legacyUser)
	if legacy.OrganizationId != fx.defaultOrg || legacy.OrgRole != model.OrgRoleMember || legacy.GroupId != fx.defaultGroup {
		t.Fatalf("legacy self-service user = org %d role %q group %d", legacy.OrganizationId, legacy.OrgRole, legacy.GroupId)
	}
	if !legacy.EmailLinkEligible || legacy.EmailKey == nil || *legacy.EmailKey != *service.CanonicalIdentityKey("legacy@example.com") {
		t.Fatalf("legacy email eligibility/key = %v / %v", legacy.EmailLinkEligible, legacy.EmailKey)
	}

	conflict := readUserByID(t, db, fx.conflictUser)
	if conflict.OrganizationId != 0 || conflict.OrgRole != "" {
		t.Fatalf("conflicting org user was attributed: org=%d role=%q", conflict.OrganizationId, conflict.OrgRole)
	}
	requireCanonicalKey(t, "conflict-user username", conflict.UsernameKey, "conflict-user")

	for _, id := range []uint{fx.collideA, fx.collideB} {
		user := readUserByID(t, db, id)
		if user.UsernameKey != nil {
			t.Fatalf("canonical username collision user %d got key %q, want NULL", id, *user.UsernameKey)
		}
	}

	assertPeerOrg(t, db, "peer-default-owner", fx.defaultOrg)
	assertPeerOrg(t, db, "peer-other-owner", fx.otherOrg)
	assertPeerOrg(t, db, "peer-conflict-owner-group", 0)
	assertPeerOrg(t, db, "peer-group-fallback", fx.otherOrg)
	assertPeerOrg(t, db, "peer-staff-owner", 0)
	assertPeerOrg(t, db, "peer-unknown", 0)
	assertPeerOrg(t, db, "peer-unverified-owner", fx.defaultOrg)

	if got := organizationRowCount(t, db, &model.LoginLog{}, "organization_id = ?", fx.defaultOrg); got != 2 {
		t.Fatalf("default-org login logs = %d, want 2", got)
	}
	if got := organizationRowCount(t, db, &model.LoginLog{}, "organization_id = ?", fx.otherOrg); got != 1 {
		t.Fatalf("other-org login logs = %d, want 1", got)
	}
	if got := organizationRowCount(t, db, &model.LoginLog{}, "organization_id = 0"); got != 2 {
		t.Fatalf("global login logs = %d, want 2", got)
	}
	for _, value := range []any{&model.AuditConn{}, &model.AuditFile{}} {
		if got := organizationRowCount(t, db, value, "organization_id = ?", fx.defaultOrg); got != 1 {
			t.Fatalf("default-org %T rows = %d, want 1", value, got)
		}
		if got := organizationRowCount(t, db, value, "organization_id = ?", fx.otherOrg); got != 2 {
			t.Fatalf("other-org %T rows = %d, want 2", value, got)
		}
		if got := organizationRowCount(t, db, value, "organization_id = 0"); got != 3 {
			t.Fatalf("unattributed %T rows = %d, want 3", value, got)
		}
	}
	if got := organizationRowCount(t, db, &model.ServerAudit{}, "organization_id = 0"); got != 2 {
		t.Fatalf("server audits at 0 = %d, want 2", got)
	}
	var legacyToken, otherToken model.DeviceApiToken
	mustNoError(t, db.Where("token_hash = ?", "token-legacy").First(&legacyToken).Error)
	mustNoError(t, db.Where("token_hash = ?", "token-other").First(&otherToken).Error)
	if legacyToken.OrganizationId != fx.defaultOrg || otherToken.OrganizationId != fx.otherOrg {
		t.Fatalf("device tokens org = %d / %d, want %d / %d", legacyToken.OrganizationId, otherToken.OrganizationId, fx.defaultOrg, fx.otherOrg)
	}
	for _, tc := range []struct {
		id   string
		want uint
	}{
		{"peer-default-owner", fx.defaultOrg},
		{"unrelated-deploy", fx.defaultOrg},
		{"peer-other-owner", 0},
		{"existing-other-deploy", fx.otherOrg},
	} {
		var deployment model.DeviceDeployment
		if err := db.Where("id = ?", tc.id).First(&deployment).Error; err != nil {
			t.Fatalf("read deployment %s: %v", tc.id, err)
		}
		if deployment.OrganizationId != tc.want {
			t.Fatalf("deployment %s organization = %d, want %d", tc.id, deployment.OrganizationId, tc.want)
		}
	}

	encodedUser, err := json.Marshal(alice)
	mustNoError(t, err)
	for _, hidden := range []string{"username_key", "email_key", "email_link_eligible"} {
		if strings.Contains(string(encodedUser), hidden) {
			t.Fatalf("user JSON exposes hidden field %q", hidden)
		}
	}
	var peer model.Peer
	mustNoError(t, db.Where("id = ?", "peer-default-owner").First(&peer).Error)
	encodedPeer, err := json.Marshal(peer)
	mustNoError(t, err)
	if strings.Contains(string(encodedPeer), "organization_id") {
		t.Fatal("peer JSON exposes hidden organization_id")
	}
}

func TestOrganizationIdentityV314Upgrade(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			fx := seedOrganization313Fixture(t, db)

			mustNoError(t, DatabaseAutoUpdate())
			assertOrganizationV314Upgrade(t, db, fx)

			// Flag-on validation fails closed on the canonical username collision.
			mustNoError(t, db.Model(&model.User{}).Where("id = ?", fx.conflictUser).
				Update("group_id", fx.defaultGroup).Error)
			withOrganizationsFlag(t, true)
			err := DatabaseAutoUpdate()
			if !errors.Is(err, service.ErrOrganizationStartupMissingUsernameKey) {
				t.Fatalf("flag-on startup error = %v, want missing username key", err)
			}
			message := err.Error()
			if strings.Contains(message, "collide") || strings.Contains(message, "collide ") {
				t.Fatalf("startup diagnostic leaked a username: %q", message)
			}
		})
	}
}

func TestOrganizationIdentityV314RetryAndMarkerGate(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			fx := seedOrganization313Fixture(t, db)

			injected := errors.New("injected 314 backfill failure")
			organizationDataBackfillFault = func(tx *gorm.DB) error {
				var token model.DeviceApiToken
				if err := tx.Where("token_hash = ?", "token-legacy").First(&token).Error; err != nil {
					return err
				}
				var peer model.Peer
				if err := tx.Where("id = ?", "peer-default-owner").First(&peer).Error; err != nil {
					return err
				}
				var alice model.User
				if err := tx.First(&alice, fx.alice).Error; err != nil {
					return err
				}
				if token.OrganizationId != fx.defaultOrg || peer.OrganizationId != fx.defaultOrg || !alice.EmailLinkEligible {
					return fmt.Errorf("314 backfill updates missing inside transaction: token=%d peer=%d eligible=%v",
						token.OrganizationId, peer.OrganizationId, alice.EmailLinkEligible)
				}
				return injected
			}
			t.Cleanup(func() { organizationDataBackfillFault = nil })

			err := DatabaseAutoUpdate()
			if !errors.Is(err, injected) {
				t.Fatalf("migration error = %v, want injected 314 failure", err)
			}
			if got := latestVersion(t, db); got != 313 {
				t.Fatalf("recorded version after failed 314 backfill = %d, want 313", got)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationDataBackfillMarker); got != 0 {
				t.Fatalf("314 marker survived rollback: %d", got)
			}
			if got := organizationRowCount(t, db, &model.DataMigration{}, "name = ?", organizationBackfillMarker); got != 1 {
				t.Fatalf("313 marker changed after rollback: %d", got)
			}
			var token model.DeviceApiToken
			mustNoError(t, db.Where("token_hash = ?", "token-legacy").First(&token).Error)
			if token.OrganizationId != 0 {
				t.Fatalf("device token attribution survived rollback: %d", token.OrganizationId)
			}
			var peer model.Peer
			mustNoError(t, db.Where("id = ?", "peer-default-owner").First(&peer).Error)
			if peer.OrganizationId != 0 {
				t.Fatalf("peer attribution survived rollback: %d", peer.OrganizationId)
			}
			alice := readUserByID(t, db, fx.alice)
			if alice.EmailLinkEligible || alice.EmailKey != nil {
				t.Fatalf("email eligibility survived rollback: %v / %v", alice.EmailLinkEligible, alice.EmailKey)
			}
			if got := organizationRowCount(t, db, &model.MutationGuard{}, "name = ?", model.MutationGuardGlobal); got != 1 {
				t.Fatalf("guard seed not retry-safe: %d", got)
			}

			organizationDataBackfillFault = nil
			mustNoError(t, DatabaseAutoUpdate())
			assertOrganizationV314Upgrade(t, db, fx)

			// The 314 marker prevents re-attribution of rows created after it.
			lateUser := model.User{
				Username: "late-user", Email: "late@example.com", Role: model.RoleSelfService,
				Status: model.COMMON_STATUS_ENABLE, OrganizationId: 0, OrgRole: "", GroupId: fx.defaultGroup,
			}
			mustNoError(t, db.Create(&lateUser).Error)
			mustNoError(t, db.Create(&model.DeviceApiToken{Name: "late-token", TokenHash: "token-late"}).Error)
			mustNoError(t, db.Create(&model.DeviceDeployment{Id: "late-deploy"}).Error)
			mustNoError(t, db.Create(&model.LoginLog{UserId: lateUser.Id, Client: model.LoginLogClientWebAdmin}).Error)
			mustNoError(t, DatabaseAutoUpdate())
			late := readUserByID(t, db, lateUser.Id)
			if late.OrganizationId != 0 || late.OrgRole != "" {
				t.Fatalf("late org-0 user was re-attributed: org=%d role=%q", late.OrganizationId, late.OrgRole)
			}
			if late.EmailLinkEligible || late.EmailKey != nil {
				t.Fatalf("late user email became eligible/keyed: %v / %v", late.EmailLinkEligible, late.EmailKey)
			}
			if got := organizationRowCount(t, db, &model.DeviceApiToken{}, "token_hash = ? AND organization_id = 0", "token-late"); got != 1 {
				t.Fatalf("late device token was re-attributed")
			}
			if got := organizationRowCount(t, db, &model.DeviceDeployment{}, "id = ? AND organization_id = 0", "late-deploy"); got != 1 {
				t.Fatalf("late deployment was re-attributed")
			}
			if got := organizationRowCount(t, db, &model.LoginLog{}, "user_id = ? AND organization_id = 0", lateUser.Id); got != 1 {
				t.Fatalf("late login log was re-attributed")
			}
		})
	}
}

func TestOrganizationIdentityV314StartupFlagOn(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name+"/attribution", func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			mustNoError(t, DatabaseAutoUpdate())

			var defaultOrg model.Organization
			mustNoError(t, db.Order("id asc").First(&defaultOrg).Error)
			defaultGroup, err := service.DefaultGroupIdFor(db, defaultOrg.Id)
			mustNoError(t, err)
			otherOrg := &model.Organization{Name: "Other Org"}
			_, err = service.CreateOrganization(db, otherOrg)
			mustNoError(t, err)

			mustNoError(t, db.Create(&model.Group{Name: "Flagoff Group", Type: 3}).Error)
			mustNoError(t, db.Create(&model.DeviceGroup{Name: "Flagoff Devices"}).Error)
			flagoffUser := model.User{
				Username: "flagoff-user", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: 0, OrgRole: "", GroupId: defaultGroup,
			}
			groupZeroUser := model.User{
				Username: "groupzero-user", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: 0, OrgRole: "", GroupId: 0,
			}
			mustNoError(t, db.Create(&flagoffUser).Error)
			mustNoError(t, db.Create(&groupZeroUser).Error)
			mustNoError(t, db.Create(&model.DeviceApiToken{Name: "flagoff-token", TokenHash: "flagoff-hash"}).Error)
			mustNoError(t, db.Create(&model.DeviceDeployment{Id: "flagoff-deploy"}).Error)
			mustNoError(t, db.Create(&model.DeviceDeployment{Id: "conflict-deploy"}).Error)
			mustNoError(t, db.Create(&model.Peer{
				Id: "conflict-deploy", OrganizationId: otherOrg.Id, MatchState: model.PeerMatchStateMatched,
			}).Error)
			mustNoError(t, db.Create(&model.Peer{
				Id: "flagoff-peer", UserId: flagoffUser.Id, GroupId: defaultGroup, OrganizationId: 0,
				MatchState: model.PeerMatchStateMatched,
			}).Error)
			dupUsers := []model.User{
				{Username: "emaildup-a", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup, Email: "dup@example.com", EmailLinkEligible: true},
				{Username: "emaildup-b", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE, OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup, Email: "dup@example.com", EmailLinkEligible: true},
			}
			for i := range dupUsers {
				mustNoError(t, db.Create(&dupUsers[i]).Error)
			}

			var logBuf bytes.Buffer
			global.Logger = slog.New(slog.NewTextHandler(&logBuf, nil))
			withOrganizationsFlag(t, true)
			mustNoError(t, DatabaseAutoUpdate())

			if got := organizationRowCount(t, db, &model.Group{}, "name = ? AND organization_id = ?", "Flagoff Group", defaultOrg.Id); got != 1 {
				t.Fatalf("org=0 group not attributed to default org")
			}
			if got := organizationRowCount(t, db, &model.DeviceGroup{}, "name = ? AND organization_id = ?", "Flagoff Devices", defaultOrg.Id); got != 1 {
				t.Fatalf("org=0 device group not attributed to default org")
			}
			updatedFlagoff := readUserByID(t, db, flagoffUser.Id)
			if updatedFlagoff.OrganizationId != defaultOrg.Id || updatedFlagoff.OrgRole != model.OrgRoleMember {
				t.Fatalf("flagoff user = org %d role %q", updatedFlagoff.OrganizationId, updatedFlagoff.OrgRole)
			}
			updatedGroupZero := readUserByID(t, db, groupZeroUser.Id)
			if updatedGroupZero.OrganizationId != defaultOrg.Id || updatedGroupZero.OrgRole != model.OrgRoleMember ||
				updatedGroupZero.GroupId != defaultGroup {
				t.Fatalf("group-zero user = org %d role %q group %d", updatedGroupZero.OrganizationId, updatedGroupZero.OrgRole, updatedGroupZero.GroupId)
			}
			if got := organizationRowCount(t, db, &model.DeviceApiToken{}, "token_hash = ? AND organization_id = ?", "flagoff-hash", defaultOrg.Id); got != 1 {
				t.Fatalf("flagoff device token not attributed to default org")
			}
			var deploy, conflictDeploy model.DeviceDeployment
			mustNoError(t, db.Where("id = ?", "flagoff-deploy").First(&deploy).Error)
			mustNoError(t, db.Where("id = ?", "conflict-deploy").First(&conflictDeploy).Error)
			if deploy.OrganizationId != defaultOrg.Id || conflictDeploy.OrganizationId != 0 {
				t.Fatalf("startup deployments = %d / %d, want %d / 0", deploy.OrganizationId, conflictDeploy.OrganizationId, defaultOrg.Id)
			}
			if got := organizationRowCount(t, db, &model.Peer{}, "id = ? AND organization_id = 0", "flagoff-peer"); got != 1 {
				t.Fatalf("startup attributed a peer row")
			}
			dupA, dupB := readUserByID(t, db, dupUsers[0].Id), readUserByID(t, db, dupUsers[1].Id)
			if dupA.EmailKey == nil || dupB.EmailKey == nil || *dupA.EmailKey != *dupB.EmailKey {
				t.Fatalf("duplicate emails did not share a key: %v / %v", dupA.EmailKey, dupB.EmailKey)
			}
			logged := logBuf.String()
			if !strings.Contains(logged, "conflicting legacy device deployments") || !strings.Contains(logged, "count=1") {
				t.Fatalf("conflicting deployment warning missing or wrong: %q", logged)
			}
			report, err := service.PrepareOrganizationStartup(db)
			mustNoError(t, err)
			if report.ConflictingDeviceDeployments != 1 {
				t.Fatalf("startup report conflicts = %d, want 1", report.ConflictingDeviceDeployments)
			}
		})

		t.Run(tc.name+"/conflict-user-fails-closed", func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			mustNoError(t, DatabaseAutoUpdate())
			otherOrg := &model.Organization{Name: "Other Org"}
			_, err := service.CreateOrganization(db, otherOrg)
			mustNoError(t, err)
			otherGroup, err := service.DefaultGroupIdFor(db, otherOrg.Id)
			mustNoError(t, err)
			blocked := model.User{
				Username: "blocked-secretname", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: 0, OrgRole: "", GroupId: otherGroup,
			}
			mustNoError(t, db.Create(&blocked).Error)

			withOrganizationsFlag(t, true)
			err = DatabaseAutoUpdate()
			if !errors.Is(err, service.ErrOrganizationStartupUnresolvedSelfService) {
				t.Fatalf("flag-on startup error = %v, want unresolved self-service", err)
			}
			if strings.Contains(err.Error(), "blocked-secretname") || strings.Contains(err.Error(), "Other Org") {
				t.Fatalf("startup diagnostic leaked account/org data: %q", err.Error())
			}
			if got := readUserByID(t, db, blocked.Id); got.OrganizationId != 0 {
				t.Fatalf("conflicting org user was attributed: %d", got.OrganizationId)
			}
		})

		t.Run(tc.name+"/missing-guard-fails-closed", func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			mustNoError(t, DatabaseAutoUpdate())
			mustNoError(t, db.Where("name = ?", model.MutationGuardGlobal).Delete(&model.MutationGuard{}).Error)
			withOrganizationsFlag(t, true)
			if err := DatabaseAutoUpdate(); !errors.Is(err, service.ErrOrganizationStartupGuardMissing) {
				t.Fatalf("flag-on startup error = %v, want missing guard", err)
			}
		})
	}
}

func TestOrganizationIdentityV314StaleKeysAndDowngrade(t *testing.T) {
	for _, tc := range organizationTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			db, ok := openOrganizationTestEngine(t, tc)
			if !ok {
				t.Skip("external test database not configured")
			}
			setOrganizationMigrationGlobals(t, db, tc.name)
			withOrganizationsFlag(t, false)
			mustNoError(t, DatabaseAutoUpdate())
			var defaultOrg model.Organization
			mustNoError(t, db.Order("id asc").First(&defaultOrg).Error)
			defaultGroup, err := service.DefaultGroupIdFor(db, defaultOrg.Id)
			mustNoError(t, err)

			alice := model.User{
				Username: "alice", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup,
				Email: "alice@example.com", EmailLinkEligible: true,
			}
			bob := model.User{
				Username: "bob", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup,
				Email: "bob@example.com",
			}
			mustNoError(t, db.Create(&alice).Error)
			mustNoError(t, db.Create(&bob).Error)
			mustNoError(t, service.EnsureIdentityKeys(db))
			alice = readUserByID(t, db, alice.Id)
			bob = readUserByID(t, db, bob.Id)
			if alice.EmailKey == nil || *alice.EmailKey != *service.CanonicalIdentityKey("alice@example.com") {
				t.Fatalf("alice initial email key = %v", alice.EmailKey)
			}
			historicalEmailKey := *alice.EmailKey

			keyAlice := service.CanonicalIdentityKey("alice")
			keyBob := service.CanonicalIdentityKey("bob")
			mustNoError(t, db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&model.User{}).Where("id IN ?", []uint{alice.Id, bob.Id}).
					UpdateColumn("username_key", nil).Error; err != nil {
					return err
				}
				if err := tx.Model(&model.User{}).Where("id = ?", alice.Id).
					UpdateColumn("username_key", *keyBob).Error; err != nil {
					return err
				}
				return tx.Model(&model.User{}).Where("id = ?", bob.Id).
					UpdateColumn("username_key", *keyAlice).Error
			}))
			wrongPrefix := "v0:deadbeef"
			stale := model.User{
				Username: "stale", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup,
				UsernameKey: &wrongPrefix,
			}
			mustNoError(t, db.Create(&stale).Error)
			oldBin := model.User{
				Username: "oldbin", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup,
				Email: "old@example.com",
			}
			mustNoError(t, db.Create(&oldBin).Error)
			rawOld := readUserByID(t, db, oldBin.Id)
			if rawOld.UsernameKey != nil || rawOld.EmailLinkEligible || rawOld.EmailKey != nil {
				t.Fatalf("old-binary row keys = %v / eligible %v / %v, want NULL/false/NULL",
					rawOld.UsernameKey, rawOld.EmailLinkEligible, rawOld.EmailKey)
			}

			mustNoError(t, DatabaseAutoUpdate())
			repairedAlice := readUserByID(t, db, alice.Id)
			repairedBob := readUserByID(t, db, bob.Id)
			repairedStale := readUserByID(t, db, stale.Id)
			repairedOld := readUserByID(t, db, oldBin.Id)
			requireCanonicalKey(t, "alice repaired username", repairedAlice.UsernameKey, "alice")
			requireCanonicalKey(t, "bob repaired username", repairedBob.UsernameKey, "bob")
			requireCanonicalKey(t, "stale repaired username", repairedStale.UsernameKey, "stale")
			requireCanonicalKey(t, "oldbin repaired username", repairedOld.UsernameKey, "oldbin")
			if !repairedAlice.EmailLinkEligible || repairedAlice.EmailKey == nil || *repairedAlice.EmailKey != historicalEmailKey {
				t.Fatalf("historical email eligibility/key changed: %v / %v", repairedAlice.EmailLinkEligible, repairedAlice.EmailKey)
			}
			if repairedOld.EmailLinkEligible || repairedOld.EmailKey != nil {
				t.Fatalf("old-binary row became email-eligible/keyed: %v / %v", repairedOld.EmailLinkEligible, repairedOld.EmailKey)
			}

			dupeA := model.User{
				Username: "dupe", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup,
			}
			dupeB := model.User{
				Username: " dupe ", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE,
				OrganizationId: defaultOrg.Id, OrgRole: model.OrgRoleMember, GroupId: defaultGroup,
			}
			mustNoError(t, db.Create(&dupeA).Error)
			mustNoError(t, db.Create(&dupeB).Error)
			mustNoError(t, DatabaseAutoUpdate())
			if rawA, rawB := readUserByID(t, db, dupeA.Id), readUserByID(t, db, dupeB.Id); rawA.UsernameKey != nil || rawB.UsernameKey != nil {
				t.Fatalf("canonical collision keys = %v / %v, want NULL", rawA.UsernameKey, rawB.UsernameKey)
			}
			withOrganizationsFlag(t, true)
			err = DatabaseAutoUpdate()
			if !errors.Is(err, service.ErrOrganizationStartupMissingUsernameKey) {
				t.Fatalf("flag-on startup error = %v, want missing username key", err)
			}
			if strings.Contains(err.Error(), "dupe") {
				t.Fatalf("startup diagnostic leaked username: %q", err.Error())
			}
		})
	}
}
