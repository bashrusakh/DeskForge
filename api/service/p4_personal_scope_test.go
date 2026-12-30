package service

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestP4ServicePersonalScopeAndCrossOrgRules(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = true
	if err := env.db.AutoMigrate(&model.PresenceSnapshot{}, &model.Tag{}, &model.ShareRecord{}); err != nil {
		t.Fatal(err)
	}
	orgA := env.createOrg("P4 Service A", 0)
	orgB := env.createOrg("P4 Service B", 0)
	ownerA := env.createUser("p4-owner-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	granteeA := env.createUser("p4-grantee-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	ownerB := env.createUser("p4-owner-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	collectionA := &model.AddressBookCollection{UserId: ownerA.Id, Name: "A"}
	collectionB := &model.AddressBookCollection{UserId: ownerB.Id, Name: "B"}
	for _, row := range []any{collectionA, collectionB} {
		if err := env.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	ruleA := &model.AddressBookCollectionRule{UserId: ownerA.Id, CollectionId: collectionA.Id, Type: model.ShareAddressBookRuleTypePersonal, ToId: granteeA.Id, Rule: model.ShareAddressBookRuleRuleRead}
	crossRule := &model.AddressBookCollectionRule{UserId: ownerB.Id, CollectionId: collectionB.Id, Type: model.ShareAddressBookRuleTypePersonal, ToId: granteeA.Id, Rule: model.ShareAddressBookRuleRuleFullControl}
	for _, row := range []any{ruleA, crossRule} {
		if err := env.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	rules, err := (&AddressBookService{}).CollectionReadRulesChecked(granteeA)
	if err != nil || len(rules) != 1 || rules[0].Id != ruleA.Id {
		t.Fatalf("flag-on collection read rules = %+v err=%v, want only same-org rule", rules, err)
	}
	if (&AddressBookService{}).UserMaxRule(granteeA, ownerA.Id, collectionA.Id) < model.ShareAddressBookRuleRuleRead {
		t.Fatal("same-org collection rule was not evaluated")
	}
	if got := (&AddressBookService{}).UserMaxRule(granteeA, ownerB.Id, collectionB.Id); got != 0 {
		t.Fatalf("cross-org rule evaluation = %d, want inert 0", got)
	}

	// Personal address-book rows are filtered by the owner's organization and
	// direct batch validation rejects a foreign id before mutation.
	entries := []*model.AddressBook{
		{Id: "p4-ab-a", UserId: ownerA.Id},
		{Id: "p4-ab-b", UserId: ownerB.Id},
	}
	for _, entry := range entries {
		if err := env.db.Create(entry).Error; err != nil {
			t.Fatal(err)
		}
	}
	scopeA, err := OrgScope(orgA.Id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := (&AddressBookService{}).ListInScope(scopeA, 1, 10, nil)
	if err != nil || list.Total != 1 || list.AddressBooks[0].Id != "p4-ab-a" {
		t.Fatalf("scoped address book list = %+v err=%v", list, err)
	}
	if _, err := (&AddressBookService{}).EntriesByIDsInScope(scopeA, ownerA.Id, 0, []string{"p4-ab-a", "p4-ab-b"}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("mixed address book batch error = %v, want not found", err)
	}

	// MarkDeletedPeerDevicesInScope ignores a foreign organization's gone row.
	deletedEntry := []*model.AddressBook{{Id: "p4-deleted", UserId: ownerA.Id}}
	foreignGone := &model.Peer{Id: "p4-deleted", OrganizationId: orgB.Id, MatchState: model.PeerMatchStateRegistrationGone}
	if err := env.db.Create(foreignGone).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&AddressBookService{}).MarkDeletedPeerDevicesInScope(scopeA, deletedEntry); err != nil {
		t.Fatal(err)
	}
	if deletedEntry[0].Deleted {
		t.Fatal("foreign organization gone row marked the entry deleted")
	}
	ownGone := &model.Peer{Id: "p4-deleted", OrganizationId: orgA.Id, MatchState: model.PeerMatchStateRegistrationGone}
	if err := env.db.Create(ownGone).Error; err != nil {
		t.Fatal(err)
	}
	if err := (&AddressBookService{}).MarkDeletedPeerDevicesInScope(scopeA, deletedEntry); err != nil || !deletedEntry[0].Deleted {
		t.Fatalf("own gone row mark = %v err=%v", deletedEntry[0].Deleted, err)
	}

	// Online presence uniqueness counts only the actor organization's rows.
	snapshotAt := time.Now().Unix()
	if err := env.db.Create(&model.PresenceSnapshot{Id: model.PresenceSnapshotID, SyncedAt: snapshotAt}).Error; err != nil {
		t.Fatal(err)
	}
	for _, peer := range []model.Peer{
		{Id: "p4-online", OrganizationId: orgA.Id, MatchState: model.PeerMatchStateMatched, HbbsOnline: false},
		{Id: "p4-online", OrganizationId: orgB.Id, MatchState: model.PeerMatchStateMatched, HbbsOnline: true},
	} {
		if err := env.db.Create(&peer).Error; err != nil {
			t.Fatal(err)
		}
	}
	scopeB, err := OrgScope(orgB.Id)
	if err != nil {
		t.Fatal(err)
	}
	onlineA, err := (&PeerService{}).UniqueMatchedOnlineByIdInScope(scopeA, []string{"p4-online"})
	if err != nil || onlineA["p4-online"] {
		t.Fatalf("org A online lookup = %v err=%v, want false", onlineA, err)
	}
	onlineB, err := (&PeerService{}).UniqueMatchedOnlineByIdInScope(scopeB, []string{"p4-online"})
	if err != nil || !onlineB["p4-online"] {
		t.Fatalf("org B online lookup = %v err=%v, want true", onlineB, err)
	}

	// Unknown stored roles fail principal resolution closed.
	unknown := env.createUser("p4-unknown", model.Role("legacy-unknown"), orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	if principal, err := ResolvePrincipal(env.db, unknown.Id); err == nil || principal != nil {
		t.Fatalf("unknown role principal = %+v err=%v, want denial", principal, err)
	}
}
