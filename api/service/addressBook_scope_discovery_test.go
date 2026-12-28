package service

import (
	"testing"

	"rustdesk-server/api/model"
)

func TestSharedProfileDiscoveryExcludesDisabledOwners(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newOrgScopeFixture(t, enabled)
			activeOwner := f.createUser("discover-active-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			disabledOwner := f.createUser("discover-disabled-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			if err := f.db.Model(&model.User{}).Where("id = ?", disabledOwner.Id).
				Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
				t.Fatal(err)
			}
			reader := f.createUser("discover-reader", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			activeColl := f.createCollection(activeOwner.Id, "active shared")
			disabledColl := f.createCollection(disabledOwner.Id, "disabled shared")
			activeRule := &model.AddressBookCollectionRule{
				UserId: activeOwner.Id, CollectionId: activeColl.Id, Rule: model.ShareAddressBookRuleRuleRead,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: reader.Id,
			}
			disabledRule := &model.AddressBookCollectionRule{
				UserId: disabledOwner.Id, CollectionId: disabledColl.Id, Rule: model.ShareAddressBookRuleRuleRead,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: reader.Id,
			}
			for _, row := range []any{activeRule, disabledRule} {
				if err := f.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			rules, err := AllService.AddressBookService.CollectionReadRulesChecked(reader)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[uint]bool{}
			for _, rule := range rules {
				seen[rule.Id] = true
			}
			if !seen[activeRule.Id] {
				t.Fatal("active owner collection rule was not advertised")
			}
			if enabled {
				if seen[disabledRule.Id] {
					t.Fatal("disabled owner collection rule was advertised")
				}
				if got := AllService.AddressBookService.UserMaxRule(reader, disabledOwner.Id, disabledColl.Id); got != 0 {
					t.Fatalf("disabled owner UserMaxRule = %d, want 0", got)
				}
				if got := AllService.AddressBookService.UserMaxRule(reader, activeOwner.Id, activeColl.Id); got != model.ShareAddressBookRuleRuleRead {
					t.Fatalf("active owner UserMaxRule = %d, want read", got)
				}
				principal, err := ResolveScopedPrincipal(f.db, reader.Id)
				if err != nil {
					t.Fatal(err)
				}
				principalRules, err := AllService.AddressBookService.CollectionReadRulesCheckedForPrincipal(principal)
				if err != nil {
					t.Fatal(err)
				}
				if len(principalRules) != 1 || principalRules[0].Id != activeRule.Id {
					t.Fatalf("principal rules = %+v, want only active rule", principalRules)
				}
				return
			}
			if !seen[disabledRule.Id] {
				t.Fatal("flag-off discovery dropped disabled owner rule")
			}
			if got := AllService.AddressBookService.UserMaxRule(reader, disabledOwner.Id, disabledColl.Id); got != model.ShareAddressBookRuleRuleRead {
				t.Fatalf("flag-off disabled owner UserMaxRule = %d, want legacy read", got)
			}
		})
	}
}
