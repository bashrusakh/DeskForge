package service

import (
	"testing"

	"rustdesk-server/api/model"
)

func TestPrincipalAwareScopeMethodsReusePrincipalAndPropagateErrors(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("principal-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	readerA := f.createUser("principal-reader-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	orgAdminA := f.createUser("principal-admin-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
	collection := f.createCollection(ownerA.Id, "principal collection")
	if err := AllService.AddressBookService.CreateRule(&model.AddressBookCollectionRule{
		UserId: ownerA.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: readerA.Id,
	}); err != nil {
		t.Fatalf("create rule: %v", err)
	}
	readerPrincipal, err := ResolveScopedPrincipal(f.db, readerA.Id)
	if err != nil {
		t.Fatalf("resolve reader principal: %v", err)
	}
	adminPrincipal, err := ResolveScopedPrincipal(f.db, orgAdminA.Id)
	if err != nil {
		t.Fatalf("resolve org admin principal: %v", err)
	}

	if err := f.db.Model(&model.User{}).Where("id IN ?", []uint{readerA.Id, orgAdminA.Id}).
		Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatalf("disable persisted actors after principal resolution: %v", err)
	}

	rules, err := AllService.AddressBookService.CollectionReadRulesCheckedForPrincipal(readerPrincipal)
	if err != nil || len(rules) != 1 || rules[0].UserId != ownerA.Id {
		t.Fatalf("CollectionReadRulesCheckedForPrincipal = %+v err=%v", rules, err)
	}
	if ok, err := AllService.AddressBookService.CheckUserReadPrivilegeForPrincipal(
		readerPrincipal, readerA.Id, collection.Id,
	); err != nil || !ok {
		t.Fatalf("self CheckUserReadPrivilegeForPrincipal = %v err=%v, want true", ok, err)
	}
	groups, users, err := AllService.UserService.GroupUsersForShareForPrincipal(adminPrincipal)
	if err != nil || len(groups) != 1 || groups[0].OrganizationId != f.orgA.Id || len(users) == 0 {
		t.Fatalf("GroupUsersForShareForPrincipal groups=%+v users=%d err=%v", groups, len(users), err)
	}

	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := AllService.AddressBookService.CollectionReadRulesCheckedForPrincipal(readerPrincipal); err == nil {
		t.Fatal("CollectionReadRulesCheckedForPrincipal swallowed a database failure")
	}
	if _, err := AllService.AddressBookService.UserMaxRuleForPrincipal(readerPrincipal, ownerA.Id, collection.Id); err == nil {
		t.Fatal("UserMaxRuleForPrincipal swallowed a database failure")
	}
	if _, err := AllService.AddressBookService.CheckUserReadPrivilegeForPrincipal(readerPrincipal, ownerA.Id, collection.Id); err == nil {
		t.Fatal("CheckUserReadPrivilegeForPrincipal swallowed a database failure")
	}
	if _, _, err := AllService.UserService.GroupUsersForShareForPrincipal(adminPrincipal); err == nil {
		t.Fatal("GroupUsersForShareForPrincipal swallowed a database failure")
	}
	if _, err := AllService.PeerService.RevokeUserDeviceSessionsBatchForPrincipal(
		readerPrincipal, []uint{1}, &model.User{IdModel: model.IdModel{Id: readerA.Id}},
	); err == nil {
		t.Fatal("RevokeUserDeviceSessionsBatchForPrincipal swallowed a database failure")
	}
	if _, err := AllService.AddressBookService.CollectionReadRulesChecked(readerA); err == nil {
		t.Fatal("legacy CollectionReadRulesChecked swallowed a database failure")
	}
	if _, _, err := AllService.UserService.GroupUsersForShareChecked(readerA); err == nil {
		t.Fatal("legacy GroupUsersForShareChecked swallowed a database failure")
	}
	if _, err := AllService.PeerService.RevokeUserDeviceSessionsBatch(
		[]uint{1}, &model.User{IdModel: model.IdModel{Id: readerA.Id}},
	); err == nil {
		t.Fatal("legacy RevokeUserDeviceSessionsBatch swallowed a database failure")
	}
}
