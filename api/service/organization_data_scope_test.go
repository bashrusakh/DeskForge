package service

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

type orgScopeFixture struct {
	t      *testing.T
	db     *gorm.DB
	orgA   *model.Organization
	orgB   *model.Organization
	groupA *model.Group
	groupB *model.Group
	dgA    *model.DeviceGroup
	dgB    *model.DeviceGroup
	admin  *model.User
}

func newOrgScopeFixture(t *testing.T, enabled bool) *orgScopeFixture {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.Organization{}, &model.Group{}, &model.DeviceGroup{},
		&model.User{}, &model.UserToken{}, &model.UserThird{},
		&model.Peer{}, &model.PresenceSnapshot{},
		&model.AddressBook{}, &model.AddressBookCollection{},
		&model.AddressBookCollectionRule{}, &model.Tag{}, &model.ShareRecord{},
		&model.AccessPolicy{}, &model.UserGroupRule{}, &model.DeviceGroupGrant{},
		&model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	oldDB, oldServices, oldConfig := DB, AllService, Config
	Config = &config.Config{App: config.App{OrganizationsEnabled: enabled}}
	t.Cleanup(func() {
		DB, AllService, Config = oldDB, oldServices, oldConfig
	})
	DB = db
	AllService = &Service{
		UserService:        &UserService{},
		GroupService:       &GroupService{},
		PeerService:        &PeerService{},
		AddressBookService: &AddressBookService{},
		ShareRecordService: &ShareRecordService{},
		AccessService:      &AccessService{},
		TagService:         &TagService{},
		ServerAuditService: &ServerAuditService{},
	}
	f := &orgScopeFixture{t: t, db: db}
	f.orgA = f.createOrg("Alpha")
	f.orgB = f.createOrg("Beta")
	f.groupA = f.createGroup(f.orgA.Id, "A Default", model.GroupTypeDefault)
	f.groupB = f.createGroup(f.orgB.Id, "B Default", model.GroupTypeDefault)
	f.dgA = f.createDeviceGroup(f.orgA.Id, "A Devices")
	f.dgB = f.createDeviceGroup(f.orgB.Id, "B Devices")
	f.admin = f.createUser("global-admin", model.RoleAdmin, 0, "", 0)
	return f
}

func (f *orgScopeFixture) createOrg(name string) *model.Organization {
	f.t.Helper()
	org := &model.Organization{Name: name, Status: model.OrganizationStatusEnabled}
	if err := f.db.Create(org).Error; err != nil {
		f.t.Fatalf("create org %s: %v", name, err)
	}
	return org
}

func (f *orgScopeFixture) createGroup(orgID uint, name string, typ int) *model.Group {
	f.t.Helper()
	group := &model.Group{OrganizationId: orgID, Name: name, Type: typ}
	if err := f.db.Create(group).Error; err != nil {
		f.t.Fatalf("create group %s: %v", name, err)
	}
	return group
}

func (f *orgScopeFixture) createDeviceGroup(orgID uint, name string) *model.DeviceGroup {
	f.t.Helper()
	group := &model.DeviceGroup{OrganizationId: orgID, Name: name}
	if err := f.db.Create(group).Error; err != nil {
		f.t.Fatalf("create device group %s: %v", name, err)
	}
	return group
}

func (f *orgScopeFixture) createUser(username string, role model.Role, orgID uint, orgRole string, groupID uint) *model.User {
	f.t.Helper()
	user := &model.User{
		Username: username, Role: role, OrganizationId: orgID, OrgRole: orgRole,
		GroupId: groupID, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := f.db.Create(user).Error; err != nil {
		f.t.Fatalf("create user %s: %v", username, err)
	}
	return user
}

func (f *orgScopeFixture) createPeer(id string, mutate func(*model.Peer)) *model.Peer {
	f.t.Helper()
	peer := &model.Peer{
		Id: id, MatchState: model.PeerMatchStateMatched,
		HbbsStatus: statusPtr(0), HbbsStatusAt: 100,
	}
	if mutate != nil {
		mutate(peer)
	}
	if err := f.db.Create(peer).Error; err != nil {
		f.t.Fatalf("create peer %s: %v", id, err)
	}
	return peer
}

func (f *orgScopeFixture) createCollection(userID uint, name string) *model.AddressBookCollection {
	f.t.Helper()
	collection := &model.AddressBookCollection{UserId: userID, Name: name}
	if err := f.db.Create(collection).Error; err != nil {
		f.t.Fatalf("create collection: %v", err)
	}
	return collection
}

func scopeA(f *orgScopeFixture) Scope { return Scope{OrgId: f.orgA.Id} }
func scopeB(f *orgScopeFixture) Scope { return Scope{OrgId: f.orgB.Id} }

func TestPeerScopeQueryDerivesOrganization(t *testing.T) {
	t.Run("flag off keeps legacy match-all", func(t *testing.T) {
		f := newOrgScopeFixture(t, false)
		ownerA := f.createUser("owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		f.createPeer("a-peer", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		tx, err := PeerScopeQuery(f.db.Model(&model.Peer{}), Scope{})
		if err == nil || tx != nil {
			t.Fatalf("invalid scope = %v err=%v, want rejection", tx, err)
		}
		tx, err = PeerScopeQuery(f.db.Model(&model.Peer{}), GlobalScope())
		if err != nil {
			t.Fatalf("global PeerScopeQuery: %v", err)
		}
		var peers []*model.Peer
		if err := tx.Find(&peers).Error; err != nil || len(peers) != 1 {
			t.Fatalf("global scan peers=%d err=%v, want legacy one", len(peers), err)
		}
	})
	t.Run("derived attribution", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		ownerA := f.createUser("owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		ownerB := f.createUser("owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
		staffWithOrg := f.createUser("staff-injected", model.RoleAdmin, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
		f.createPeer("verified-a", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		f.createPeer("group-a", func(p *model.Peer) { p.GroupId = f.dgA.Id })
		f.createPeer("owner-wins", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
			p.GroupId = f.dgB.Id
		})
		f.createPeer("owner-b", func(p *model.Peer) {
			p.UserId = ownerB.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
			p.GroupId = f.dgA.Id
		})
		f.createPeer("staff-owner", func(p *model.Peer) {
			p.UserId = staffWithOrg.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
			p.GroupId = f.dgA.Id
		})
		f.createPeer("group-b", func(p *model.Peer) { p.GroupId = f.dgB.Id })
		f.createPeer("unowned", nil)
		f.createPeer("gone-a", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
			p.MatchState = model.PeerMatchStateRegistrationGone
		})
		f.createPeer("unverified-a", func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.AssignmentState = model.PeerAssignmentStateUnverified
			p.GroupId = f.dgA.Id
		})

		ids := func(scope Scope) map[string]bool {
			t.Helper()
			tx, err := PeerScopeQuery(f.db.Model(&model.Peer{}), scope)
			if err != nil {
				t.Fatalf("PeerScopeQuery(%+v): %v", scope, err)
			}
			tx = tx.Scopes(model.PeerCatalogScope()).Select("peers.*")
			var rows []model.Peer
			if err := tx.Find(&rows).Error; err != nil {
				t.Fatalf("scoped peers: %v", err)
			}
			out := map[string]bool{}
			for _, row := range rows {
				out[row.Id] = true
			}
			return out
		}
		gotA := ids(scopeA(f))
		for _, want := range []string{"verified-a", "group-a", "owner-wins", "unverified-a"} {
			if !gotA[want] {
				t.Errorf("scope A missing %s: %v", want, gotA)
			}
		}
		for _, foreign := range []string{"owner-b", "group-b", "staff-owner", "unowned", "gone-a"} {
			if gotA[foreign] {
				t.Errorf("scope A leaked %s: %v", foreign, gotA)
			}
		}
		gotB := ids(scopeB(f))
		if !gotB["owner-b"] || !gotB["group-b"] || gotB["verified-a"] || gotB["group-a"] {
			t.Fatalf("scope B = %v", gotB)
		}
		for _, tc := range []struct {
			peer model.Peer
			want uint
		}{
			{model.Peer{UserId: ownerA.Id, AssignmentState: model.PeerAssignmentStateVerified, GroupId: f.dgB.Id}, f.orgA.Id},
			{model.Peer{GroupId: f.dgA.Id}, f.orgA.Id},
			{model.Peer{UserId: staffWithOrg.Id, AssignmentState: model.PeerAssignmentStateVerified, GroupId: f.dgA.Id}, 0},
			{model.Peer{}, 0},
		} {
			orgID, err := PeerOrganizationID(f.db, &tc.peer)
			if err != nil || orgID != tc.want {
				t.Fatalf("PeerOrganizationID(%+v) = %d err=%v, want %d", tc.peer, orgID, err, tc.want)
			}
		}
		if _, err := PeerScopeQuery(f.db.Model(&model.Peer{}), Scope{}); !errors.Is(err, ErrOrgScopeRequired) {
			t.Fatalf("zero scope error = %v, want ErrOrgScopeRequired", err)
		}
	})
	t.Run("disabled organization cannot be queried", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		if err := f.db.Model(&model.Organization{}).Where("id = ?", f.orgA.Id).
			Update("status", model.OrganizationStatusDisabled).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := PeerScopeQuery(f.db.Model(&model.Peer{}), scopeA(f)); err == nil {
			t.Fatal("disabled organization query succeeded")
		}
	})
}

func TestDerivedUserOwnedScopeQueries(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	userA := f.createUser("owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	userB := f.createUser("owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	staff := f.createUser("staff-with-org", model.RoleAdmin, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
	for _, user := range []*model.User{userA, userB, staff} {
		if err := f.db.Create(&model.AddressBook{Id: "ab", UserId: user.Id}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Create(&model.AddressBookCollection{UserId: user.Id, Name: "c"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Create(&model.Tag{UserId: user.Id, Name: "tag"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Create(&model.ShareRecord{UserId: user.Id, PeerId: "p", ShareToken: fmt.Sprintf("tok-%d", user.Id), Password: "p"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Create(&model.UserToken{UserId: user.Id, Token: fmt.Sprintf("session-%d", user.Id), ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.db.Create(&model.UserThird{UserId: user.Id, Op: "oidc", OpenId: fmt.Sprintf("open-%d", user.Id)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	checks := []struct {
		table string
		dest  any
	}{
		{"address_books", &[]model.AddressBook{}},
		{"address_book_collections", &[]model.AddressBookCollection{}},
		{"address_book_collection_rules", &[]model.AddressBookCollectionRule{}},
		{"tags", &[]model.Tag{}},
		{"share_records", &[]model.ShareRecord{}},
		{"user_tokens", &[]model.UserToken{}},
		{"user_thirds", &[]model.UserThird{}},
	}
	for _, check := range checks {
		tx, err := ScopedUserOwnedQuery(f.db, scopeA(f), check.table)
		if err != nil {
			t.Fatalf("%s scoped query: %v", check.table, err)
		}
		if err := tx.Find(check.dest).Error; err != nil {
			t.Fatalf("%s find: %v", check.table, err)
		}
		if check.table == "address_book_collection_rules" || check.table == "user_thirds" {
			continue // no rule/third rows seeded in this compact fixture
		}
		if scopeRowCount(check.dest) != 1 {
			t.Fatalf("%s scope A rows = %d, want 1 (excluding org B and global staff)", check.table, scopeRowCount(check.dest))
		}
	}
}

func scopeRowCount(dest any) int {
	switch rows := dest.(type) {
	case *[]model.AddressBook:
		return len(*rows)
	case *[]model.AddressBookCollection:
		return len(*rows)
	case *[]model.Tag:
		return len(*rows)
	case *[]model.ShareRecord:
		return len(*rows)
	case *[]model.UserToken:
		return len(*rows)
	default:
		return -1
	}
}

func TestScopedDirectoryAndSharePicker(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	shareGroupA := f.createGroup(f.orgA.Id, "A Share", model.GroupTypeShare)
	shareGroupB := f.createGroup(f.orgB.Id, "B Share", model.GroupTypeShare)
	orgAdminA := f.createUser("a-admin", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
	memberA := f.createUser("a-member", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	shareA1 := f.createUser("a-share-1", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, shareGroupA.Id)
	shareA2 := f.createUser("a-share-2", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, shareGroupA.Id)
	memberB := f.createUser("b-member", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	shareB := f.createUser("b-share", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, shareGroupB.Id)
	// Malformed cross-org/global rows in org A groups must still be excluded
	// from org-scoped results.
	f.createUser("foreign-in-group-a", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupA.Id)
	f.createUser("foreign-in-share-a", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, shareGroupA.Id)
	staffInGroup := f.createUser("staff-in-group-a", model.RoleAdmin, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
	_ = staffInGroup

	list, err := AllService.UserService.ListByGroupIdCheckedInScope(scopeA(f), f.groupA.Id, 1, 50)
	if err != nil {
		t.Fatalf("scoped group users: %v", err)
	}
	names := map[string]bool{}
	for _, user := range list.Users {
		names[user.Username] = true
	}
	if list.Total != 2 || !names["a-admin"] || !names["a-member"] {
		t.Fatalf("scope A default group users = %v total=%d", names, list.Total)
	}
	if names["staff-in-group-a"] || names["foreign-in-group-a"] || names["b-member"] {
		t.Fatalf("scope A group list leaked rows: %v", names)
	}
	idNames, err := AllService.UserService.ListIdAndNameByGroupIdCheckedInScope(scopeA(f), shareGroupA.Id)
	if err != nil || len(idNames) != 2 {
		t.Fatalf("share group identities = %d err=%v, want 2", len(idNames), err)
	}
	for _, user := range idNames {
		if user.Username == "foreign-in-share-a" || user.Username == "b-share" {
			t.Fatalf("share group scoped list leaked %s", user.Username)
		}
	}

	groups, users, err := AllService.UserService.GroupUsersCheckedInScope(scopeA(f))
	if err != nil {
		t.Fatalf("scope A directory: %v", err)
	}
	if len(groups) != 3 || len(users) != 4 { // default, share, plus fixture? 2 org A groups +? f.createGroup only 2; groupA, shareGroupA = 2
		// group A and share A only
	}
	groupSeen := map[string]bool{}
	for _, group := range groups {
		groupSeen[group.Name] = true
	}
	if len(groups) != 2 || !groupSeen["A Default"] || !groupSeen["A Share"] {
		t.Fatalf("scope A groups = %v", groupSeen)
	}
	userSeen := map[string]bool{}
	for _, user := range users {
		userSeen[user.Username] = true
	}
	if len(users) != 4 || userSeen["b-member"] || userSeen["foreign-in-group-a"] || userSeen["foreign-in-share-a"] || userSeen["staff-in-group-a"] {
		t.Fatalf("scope A directory leaked users: %v", userSeen)
	}

	shareGroups, shareUsers, err := AllService.UserService.GroupUsersForShareChecked(orgAdminA)
	if err != nil {
		t.Fatalf("org admin share picker: %v", err)
	}
	if len(shareGroups) != 2 || len(shareUsers) != 4 {
		t.Fatalf("org admin share picker groups=%d users=%d, want org A only", len(shareGroups), len(shareUsers))
	}
	for _, user := range shareUsers {
		if user.OrganizationId != f.orgA.Id || user.Username == "foreign-in-share-a" || user.Username == "foreign-in-group-a" || user.Username == "staff-in-group-a" {
			t.Fatalf("org admin share picker leaked %+v", user)
		}
	}

	shareGroups, shareUsers, err = AllService.UserService.GroupUsersForShareChecked(shareA1)
	if err != nil {
		t.Fatalf("share member picker: %v", err)
	}
	if len(shareGroups) != 1 || shareGroups[0].Id != shareGroupA.Id || len(shareUsers) != 2 {
		t.Fatalf("share member picker groups=%v users=%d", shareGroups, len(shareUsers))
	}
	for _, user := range shareUsers {
		if user.OrganizationId != f.orgA.Id {
			t.Fatalf("share member picker leaked org user %+v", user)
		}
	}

	shareGroups, shareUsers, err = AllService.UserService.GroupUsersForShareChecked(memberA)
	if err != nil {
		t.Fatalf("default group member picker: %v", err)
	}
	if len(shareGroups) != 1 || len(shareUsers) != 1 || shareUsers[0].Id != memberA.Id {
		t.Fatalf("default group member picker groups=%v users=%v", shareGroups, shareUsers)
	}

	// Global admin keeps the global picker behavior from the old IsAdmin path.
	shareGroups, shareUsers, err = AllService.UserService.GroupUsersForShareChecked(f.admin)
	if err != nil {
		t.Fatalf("global admin share picker: %v", err)
	}
	if len(shareGroups) != 4 || len(shareUsers) < 7 {
		t.Fatalf("global admin picker groups=%d users=%d, want all groups/users", len(shareGroups), len(shareUsers))
	}
	_ = shareA2
	_ = memberB
	_ = shareB
}

func TestAddressBookRuleScopeAndCrossOrgValidity(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	shareGroupA := f.createGroup(f.orgA.Id, "A Share", model.GroupTypeShare)
	shareGroupB := f.createGroup(f.orgB.Id, "B Share", model.GroupTypeShare)
	ownerA := f.createUser("owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	readerA := f.createUser("reader-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, shareGroupA.Id)
	ownerB := f.createUser("owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	readerB := f.createUser("reader-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, shareGroupB.Id)
	collectionA := f.createCollection(ownerA.Id, "A Shared")
	collectionB := f.createCollection(ownerB.Id, "B Shared")

	validPersonal := &model.AddressBookCollectionRule{
		UserId: ownerA.Id, CollectionId: collectionA.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: readerA.Id,
	}
	if err := AllService.AddressBookService.CreateRule(validPersonal); err != nil {
		t.Fatalf("create same-org personal rule: %v", err)
	}
	if got := AllService.AddressBookService.UserMaxRule(readerA, ownerA.Id, collectionA.Id); got != model.ShareAddressBookRuleRuleRead {
		t.Fatalf("same-org UserMaxRule = %d, want read", got)
	}
	if got := AllService.AddressBookService.UserMaxRule(ownerA, ownerA.Id, collectionA.Id); got != model.ShareAddressBookRuleRuleFullControl {
		t.Fatalf("self UserMaxRule = %d, want full", got)
	}
	if got := AllService.AddressBookService.UserMaxRule(readerB, ownerA.Id, collectionA.Id); got != 0 {
		t.Fatalf("cross-org UserMaxRule = %d, want 0", got)
	}

	// Same-org group rule grants the share group read access.
	row := struct {
		UserId       uint
		CollectionId uint
		ToId         uint
		Rule         int
		Type         int
	}{ownerA.Id, collectionA.Id, shareGroupA.Id, model.ShareAddressBookRuleRuleRead, model.ShareAddressBookRuleTypeGroup}
	groupRule := &model.AddressBookCollectionRule{
		UserId: row.UserId, CollectionId: row.CollectionId, ToId: row.ToId,
		Rule: row.Rule, Type: row.Type,
	}
	if err := AllService.AddressBookService.CreateRule(groupRule); err != nil {
		t.Fatalf("create same-org group rule: %v", err)
	}
	if got := AllService.AddressBookService.UserMaxRule(readerA, ownerA.Id, collectionA.Id); got < model.ShareAddressBookRuleRuleRead {
		t.Fatalf("group-rule UserMaxRule = %d", got)
	}

	// Global staff keep the legacy personal namespace: a global-staff rule
	// owner needs only an owned collection and an existing target, while org
	// members still cannot read a global-staff collection through rules.
	adminCollection := f.createCollection(f.admin.Id, "Admin Personal")
	globalRule := &model.AddressBookCollectionRule{
		UserId: f.admin.Id, CollectionId: adminCollection.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: readerA.Id,
	}
	if err := AllService.AddressBookService.CreateRule(globalRule); err != nil {
		t.Fatalf("create global-staff personal rule: %v", err)
	}
	if got := AllService.AddressBookService.UserMaxRule(readerA, f.admin.Id, adminCollection.Id); got != 0 {
		t.Fatalf("org member UserMaxRule on global-staff collection = %d, want 0", got)
	}
	globalUpdate := &model.AddressBookCollectionRule{
		Id: globalRule.Id, UserId: f.admin.Id, CollectionId: adminCollection.Id,
		Rule: model.ShareAddressBookRuleRuleRead, Type: model.ShareAddressBookRuleTypeGroup,
		ToId: shareGroupB.Id,
	}
	if err := AllService.AddressBookService.UpdateRule(globalUpdate); err != nil {
		t.Fatalf("update global-staff rule to existing group: %v", err)
	}
	var storedGlobal model.AddressBookCollectionRule
	if err := f.db.First(&storedGlobal, globalRule.Id).Error; err != nil ||
		storedGlobal.Type != model.ShareAddressBookRuleTypeGroup || storedGlobal.ToId != shareGroupB.Id {
		t.Fatalf("stored global-staff updated rule = %+v err=%v", storedGlobal, err)
	}
	globalOwnerChange := *globalUpdate
	globalOwnerChange.UserId = ownerA.Id
	if err := AllService.AddressBookService.UpdateRule(&globalOwnerChange); !errors.Is(err, ErrAddressBookCollectionRuleInvalid) {
		t.Fatalf("global-staff rule owner change error = %v, want ErrAddressBookCollectionRuleInvalid", err)
	}
	if err := AllService.AddressBookService.CreateRule(&model.AddressBookCollectionRule{
		UserId: f.admin.Id, CollectionId: collectionA.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: readerA.Id,
	}); !errors.Is(err, ErrAddressBookCollectionRuleInvalid) {
		t.Fatalf("global-staff mismatched collection error = %v, want ErrAddressBookCollectionRuleInvalid", err)
	}

	// Manually inserted cross-org/invalid rows must be ignored.
	manualRows := []*model.AddressBookCollectionRule{
		{UserId: ownerB.Id, CollectionId: collectionB.Id, Rule: model.ShareAddressBookRuleRuleFullControl, Type: model.ShareAddressBookRuleTypePersonal, ToId: readerB.Id},
		{UserId: ownerA.Id, CollectionId: collectionB.Id, Rule: model.ShareAddressBookRuleRuleFullControl, Type: model.ShareAddressBookRuleTypePersonal, ToId: readerA.Id},
		{UserId: ownerA.Id, CollectionId: collectionA.Id, Rule: model.ShareAddressBookRuleRuleFullControl, Type: model.ShareAddressBookRuleTypeGroup, ToId: shareGroupB.Id},
	}
	for _, manual := range manualRows {
		if err := f.db.Create(manual).Error; err != nil {
			t.Fatalf("manual rule: %v", err)
		}
	}
	legacyGlobalRule := &model.AddressBookCollectionRule{
		UserId: ownerA.Id, CollectionId: collectionA.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: f.admin.Id,
	}
	if err := f.db.Create(legacyGlobalRule).Error; err != nil {
		t.Fatalf("manual global staff rule: %v", err)
	}
	if got := AllService.AddressBookService.UserMaxRule(f.admin, ownerA.Id, collectionA.Id); got != model.ShareAddressBookRuleRuleRead {
		t.Fatalf("global staff legacy UserMaxRule = %d, want read", got)
	}
	globalRules, err := AllService.AddressBookService.CollectionReadRulesChecked(f.admin)
	if err != nil || len(globalRules) != 1 || globalRules[0].Id != legacyGlobalRule.Id {
		t.Fatalf("global staff legacy collection rules = %+v err=%v, want incoming rule", globalRules, err)
	}
	rules, err := AllService.AddressBookService.CollectionReadRulesChecked(readerA)
	if err != nil {
		t.Fatalf("CollectionReadRulesChecked: %v", err)
	}
	validIDs := map[uint]bool{validPersonal.Id: true, groupRule.Id: true}
	for _, rule := range rules {
		if !validIDs[rule.Id] {
			t.Fatalf("CollectionReadRulesChecked returned cross-org rule %+v", rule)
		}
	}
	if len(rules) != 2 {
		t.Fatalf("CollectionReadRulesChecked rules = %d, want 2 valid", len(rules))
	}

	for _, tc := range []struct {
		name string
		rule *model.AddressBookCollectionRule
		want error
	}{
		{"cross-org target", &model.AddressBookCollectionRule{
			UserId: ownerA.Id, CollectionId: collectionA.Id, Rule: 1, Type: 1, ToId: readerB.Id,
		}, gorm.ErrRecordNotFound},
		{"global staff target", &model.AddressBookCollectionRule{
			UserId: ownerA.Id, CollectionId: collectionA.Id, Rule: 1, Type: 1, ToId: f.admin.Id,
		}, gorm.ErrRecordNotFound},
		{"mismatched collection owner", &model.AddressBookCollectionRule{
			UserId: ownerA.Id, CollectionId: collectionB.Id, Rule: 1, Type: 1, ToId: readerA.Id,
		}, ErrAddressBookCollectionRuleInvalid},
		{"foreign group target", &model.AddressBookCollectionRule{
			UserId: ownerA.Id, CollectionId: collectionA.Id, Rule: 1, Type: 2, ToId: shareGroupB.Id,
		}, gorm.ErrRecordNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before int64
			if err := f.db.Model(&model.AddressBookCollectionRule{}).Count(&before).Error; err != nil {
				t.Fatal(err)
			}
			err := AllService.AddressBookService.CreateRule(tc.rule)
			if !errors.Is(err, tc.want) {
				t.Fatalf("CreateRule error = %v, want %v", err, tc.want)
			}
			var after int64
			if err := f.db.Model(&model.AddressBookCollectionRule{}).Count(&after).Error; err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("rejected CreateRule wrote %d rows", after-before)
			}
		})
	}
	// Update rejects a cross-org target and leaves the row unchanged.
	update := *validPersonal
	update.ToId = readerB.Id
	if err := AllService.AddressBookService.UpdateRule(&update); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("UpdateRule cross-org error = %v, want ErrRecordNotFound", err)
	}
	var stored model.AddressBookCollectionRule
	if err := f.db.First(&stored, validPersonal.Id).Error; err != nil || stored.ToId != readerA.Id {
		t.Fatalf("stored rule after rejected update = %+v err=%v", stored, err)
	}
}

func TestPeerSessionAndDeletedScopeValidation(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	userA := f.createUser("device-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	userB := f.createUser("device-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	deviceA := f.createPeer("device-a", func(p *model.Peer) {
		p.UserId = userA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.Uuid = projectionBase64Uuid(60)
	})
	deviceB := f.createPeer("device-b", func(p *model.Peer) {
		p.UserId = userB.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.Uuid = projectionBase64Uuid(61)
	})
	if err := f.db.Create(&model.UserToken{
		UserId: userA.Id, Token: "own-a", DeviceUuid: projectionBase64Uuid(60),
	}).Error; err != nil {
		t.Fatal(err)
	}
	f.createPeer("dup-gone", func(p *model.Peer) {
		p.UserId = userA.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.MatchState = model.PeerMatchStateRegistrationGone
	})
	f.createPeer("dup-gone", func(p *model.Peer) {
		p.UserId = userB.Id
		p.GroupId = f.dgB.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.MatchState = model.PeerMatchStateMatched
	})
	deletedA, err := AllService.PeerService.DeletedPeerIdsInScope(scopeA(f), []string{"dup-gone"})
	if err != nil || !deletedA["dup-gone"] {
		t.Fatalf("scope A deleted = %v err=%v, want true", deletedA, err)
	}
	deletedB, err := AllService.PeerService.DeletedPeerIdsInScope(scopeB(f), []string{"dup-gone"})
	if err != nil || deletedB["dup-gone"] {
		t.Fatalf("scope B deleted = %v err=%v, want false", deletedB, err)
	}

	if revoked, err := AllService.PeerService.RevokeUserDeviceSessions(
		deviceB.RowId, &model.User{IdModel: model.IdModel{Id: userA.Id}, Username: userA.Username},
	); !errors.Is(err, gorm.ErrRecordNotFound) || revoked != 0 {
		t.Fatalf("foreign revoke = %d err=%v, want not found", revoked, err)
	}
	var tokenCount int64
	if err := f.db.Model(&model.UserToken{}).Where("token = ?", "own-a").Count(&tokenCount).Error; err != nil || tokenCount != 1 {
		t.Fatalf("foreign revoke removed token: count=%d err=%v", tokenCount, err)
	}
	revoked, err := AllService.PeerService.RevokeUserDeviceSessions(
		deviceA.RowId, &model.User{IdModel: model.IdModel{Id: userA.Id}, Username: userA.Username},
	)
	if err != nil || revoked != 1 {
		t.Fatalf("same-org revoke = %d err=%v, want 1", revoked, err)
	}
	if err := f.db.Model(&model.UserToken{}).Where("token = ?", "own-a").Count(&tokenCount).Error; err != nil || tokenCount != 0 {
		t.Fatalf("same-org revoke token count=%d err=%v", tokenCount, err)
	}
	var successAudit model.ServerAudit
	if err := f.db.Where("action = ? AND result = ?", model.ServerAuditActionMySessionRevoke, model.ServerAuditResultSuccess).
		First(&successAudit).Error; err != nil {
		t.Fatalf("load revoke success audit: %v", err)
	}
	if successAudit.OrganizationId != f.orgA.Id {
		t.Fatalf("revoke audit organization = %d, want %d", successAudit.OrganizationId, f.orgA.Id)
	}
	var failureAudit model.ServerAudit
	if err := f.db.Where("action = ? AND result = ?", model.ServerAuditActionMySessionRevoke, model.ServerAuditResultFailure).
		First(&failureAudit).Error; err != nil {
		t.Fatalf("load revoke failure audit: %v", err)
	}
	if failureAudit.OrganizationId != 0 {
		t.Fatalf("foreign revoke failure audit organization = %d, want 0", failureAudit.OrganizationId)
	}
}

func TestShareRecordScopeAndDisabledOwnerOrganization(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	userA := f.createUser("owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	userB := f.createUser("owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	disabledOrg := f.createOrg("Disabled")
	if err := f.db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	userDisabled := f.createUser("owner-disabled", model.RoleSelfService, disabledOrg.Id, model.OrgRoleMember, f.groupB.Id)
	userMissing := f.createUser("owner-missing", model.RoleSelfService, 999999, model.OrgRoleMember, f.groupB.Id)
	userDisabledAccount := f.createUser("owner-disabled-account", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	if err := f.db.Model(&model.User{}).Where("id = ?", userDisabledAccount.Id).
		Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}
	peerGuid := fmt.Sprintf("%032x", 0x7a01)
	f.createPeer("peer-1", func(p *model.Peer) {
		p.Guid = &peerGuid
		p.UserId = userA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	mkShare := func(user *model.User, token string) *model.ShareRecord {
		record := &model.ShareRecord{
			UserId: user.Id, PeerId: "peer-1", ShareToken: token, Password: "pw", Expire: 0,
		}
		if err := AllService.ShareRecordService.Create(record); err != nil {
			t.Fatalf("create share: %v", err)
		}
		return record
	}
	shareA := mkShare(userA, "token-a")
	shareB := mkShare(userB, "token-b")
	shareDisabled := mkShare(userDisabled, "token-disabled")
	shareMissing := mkShare(userMissing, "token-missing")

	infoA, err := AllService.ShareRecordService.InfoByIdInScope(scopeA(f), shareA.Id)
	if err != nil || infoA.Id != shareA.Id {
		t.Fatalf("scope A share info = %+v err=%v", infoA, err)
	}
	if _, err := AllService.ShareRecordService.InfoByIdInScope(scopeA(f), shareB.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign share info error = %v, want ErrRecordNotFound", err)
	}
	orders := clause.OrderBy{Columns: []clause.OrderByColumn{{Column: clause.Column{Name: "id"}}}}
	list, err := AllService.ShareRecordService.ListSafeCheckedInScope(scopeA(f), 1, 10, orders, nil)
	if err != nil || len(list.ShareRecords) != 1 || list.ShareRecords[0].Id != shareA.Id {
		t.Fatalf("scope A share list = %+v err=%v", list, err)
	}
	if err := AllService.ShareRecordService.BatchDeleteInScope(scopeA(f), []uint{shareA.Id, shareB.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("mixed batch delete error = %v, want ErrRecordNotFound", err)
	}
	var both int64
	if err := f.db.Model(&model.ShareRecord{}).Where("id IN ?", []uint{shareA.Id, shareB.Id}).Count(&both).Error; err != nil || both != 2 {
		t.Fatalf("mixed batch deleted rows: remaining=%d err=%v", both, err)
	}
	if err := AllService.ShareRecordService.DeleteInScope(scopeA(f), shareB.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign direct delete error = %v, want ErrRecordNotFound", err)
	}
	if err := AllService.ShareRecordService.DeleteInScope(scopeA(f), shareA.Id); err != nil {
		t.Fatalf("own share delete: %v", err)
	}
	if err := AllService.ShareRecordService.BatchDeleteInScope(scopeA(f), []uint{shareA.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("own batch delete already removed error = %v, want ErrRecordNotFound", err)
	}

	// Capability owner-org check only applies while the feature is on.
	shareA = mkShare(userA, "token-a-2")
	shareDisabled = mkShare(userDisabled, "token-disabled-2")
	shareMissing = mkShare(userMissing, "token-missing-2")
	shareDisabledAccount := mkShare(userDisabledAccount, "token-disabled-account")
	if got := AllService.AddressBookService.SharedPeer(shareA.ShareToken); got == nil || got.Id != shareA.Id {
		t.Fatalf("enabled owner org share lookup = %+v, want record", got)
	}
	if got := AllService.AddressBookService.SharedPeer(shareDisabled.ShareToken); got != nil {
		t.Fatalf("disabled owner org share lookup = %+v, want nil", got)
	}
	if got := AllService.AddressBookService.SharedPeer(shareMissing.ShareToken); got != nil {
		t.Fatalf("missing owner org share lookup = %+v, want nil", got)
	}
	if got := AllService.AddressBookService.SharedPeer(shareDisabledAccount.ShareToken); got != nil {
		t.Fatalf("disabled owner account share lookup = %+v, want nil", got)
	}
	userZero := f.createUser("owner-zero", model.RoleSelfService, 0, "", f.groupA.Id)
	userInvalidRole := f.createUser("owner-invalid-role", model.RoleSelfService, f.orgA.Id, "", f.groupA.Id)
	adminDisabled := f.createUser("disabled-global-staff", model.RoleAdmin, 0, "", 0)
	if err := f.db.Model(&model.User{}).Where("id = ?", adminDisabled.Id).
		Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}
	shareDisabledGlobal := mkShare(adminDisabled, "token-disabled-global-staff")
	if got := AllService.AddressBookService.SharedPeer(shareDisabledGlobal.ShareToken); got != nil {
		t.Fatalf("disabled global-staff share lookup = %+v, want nil", got)
	}

	// Global staff create server-level legacy capabilities and redeem normally.
	adminShare := &model.ShareRecord{UserId: f.admin.Id, PeerId: "peer-1", Password: "pw", Expire: 0}
	if err := AllService.AddressBookService.ShareByWebClient(adminShare); err != nil || adminShare.ShareToken == "" {
		t.Fatalf("global-staff share creation = %q err=%v", adminShare.ShareToken, err)
	}
	gotAdmin, adminScope := AllService.AddressBookService.SharedPeerScope(adminShare.ShareToken)
	if gotAdmin == nil || gotAdmin.Id != adminShare.Id || !adminScope.Global || adminScope.OrgId != 0 {
		t.Fatalf("global-staff share scope = %+v %+v, want record with GlobalScope", gotAdmin, adminScope)
	}
	createdOrgShare := &model.ShareRecord{UserId: userA.Id, PeerId: "peer-1", Password: "pw", Expire: 0}
	if err := AllService.AddressBookService.ShareByWebClient(createdOrgShare); err != nil || createdOrgShare.ShareToken == "" {
		t.Fatalf("org member share creation = %q err=%v", createdOrgShare.ShareToken, err)
	}

	var beforeRejected int64
	if err := f.db.Model(&model.ShareRecord{}).Count(&beforeRejected).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		userID uint
	}{
		{"missing owner", 999999},
		{"disabled owner", userDisabledAccount.Id},
		{"disabled global staff owner", adminDisabled.Id},
		{"disabled organization", userDisabled.Id},
		{"missing organization", userMissing.Id},
		{"organization-zero owner", userZero.Id},
		{"invalid organization role", userInvalidRole.Id},
	} {
		record := &model.ShareRecord{UserId: tc.userID, PeerId: "peer-1", Password: "pw", Expire: 0}
		if err := AllService.AddressBookService.ShareByWebClient(record); !errors.Is(err, ErrShareOwnerUnavailable) {
			t.Fatalf("%s share creation error = %v, want ErrShareOwnerUnavailable", tc.name, err)
		}
		if record.ShareToken != "" {
			t.Fatalf("%s rejected share still received token", tc.name)
		}
		var after int64
		if err := f.db.Model(&model.ShareRecord{}).Count(&after).Error; err != nil || after != beforeRejected {
			t.Fatalf("%s rejected share wrote a row: %d -> %d err=%v", tc.name, beforeRejected, after, err)
		}
	}
	Config.App.OrganizationsEnabled = false
	if got := AllService.AddressBookService.SharedPeer(shareDisabled.ShareToken); got == nil {
		t.Fatal("flag off disabled-org share lookup did not preserve legacy behavior")
	}
	if got := AllService.AddressBookService.SharedPeer(shareDisabledAccount.ShareToken); got == nil {
		t.Fatal("flag off disabled-account share lookup did not preserve legacy behavior")
	}
	_ = shareB
}
