package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestAddressBookDeleteUsesOwnerPredicate(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("ab-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	other := f.createUser("ab-other", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	row := &model.AddressBook{Id: "owner-race-peer", UserId: owner.Id}
	if err := f.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	snapshot := *row
	if err := f.db.Model(&model.AddressBook{}).Where("row_id = ?", row.RowId).
		Update("user_id", other.Id).Error; err != nil {
		t.Fatal(err)
	}
	err := AllService.AddressBookService.Delete(&snapshot)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("delete reassigned row error = %v, want not found", err)
	}
	var loaded model.AddressBook
	if err := f.db.First(&loaded, row.RowId).Error; err != nil {
		t.Fatalf("reassigned row was deleted: %v", err)
	}
	if loaded.UserId != other.Id || loaded.Id != row.Id {
		t.Fatalf("reassigned row = %+v", loaded)
	}
	if err := AllService.AddressBookService.Delete(&loaded); err != nil {
		t.Fatalf("current owner delete: %v", err)
	}
}

func TestDeleteCollectionUsesOwnerPredicateAndRollsBack(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("coll-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	other := f.createUser("coll-other", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	collection := f.createCollection(owner.Id, "owner collection")
	child := &model.AddressBook{Id: "collection-child", UserId: owner.Id, CollectionId: collection.Id}
	rule := &model.AddressBookCollectionRule{
		UserId: owner.Id, CollectionId: collection.Id, Rule: 1,
		Type: model.ShareAddressBookRuleTypePersonal, ToId: other.Id,
	}
	for _, row := range []any{child, rule} {
		if err := f.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	snapshot := *collection
	if err := f.db.Model(&model.AddressBookCollection{}).Where("id = ?", collection.Id).
		Update("user_id", other.Id).Error; err != nil {
		t.Fatal(err)
	}
	err := AllService.AddressBookService.DeleteCollection(&snapshot)
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("delete reassigned collection error = %v, want not found", err)
	}
	var stored model.AddressBookCollection
	if err := f.db.First(&stored, collection.Id).Error; err != nil || stored.UserId != other.Id {
		t.Fatalf("reassigned collection = %+v err=%v", stored, err)
	}
	var childCount int64
	if err := f.db.Model(&model.AddressBook{}).Where("row_id = ?", child.RowId).Count(&childCount).Error; err != nil || childCount != 1 {
		t.Fatalf("reassigned collection child count = %d err=%v", childCount, err)
	}
}

func TestCreateCollectionRejectsExplicitIDFlagOn(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newOrgScopeFixture(t, enabled)
			owner := f.createUser("explicit-coll-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			existing := f.createCollection(owner.Id, "existing")
			explicit := &model.AddressBookCollection{
				IdModel: model.IdModel{Id: existing.Id + 500}, UserId: owner.Id, Name: "explicit",
			}
			err := AllService.AddressBookService.CreateCollection(explicit)
			if enabled {
				if err == nil || err.Error() != "invalid address book collection" {
					t.Fatalf("create explicit id error = %v, want invalid collection", err)
				}
				var count int64
				if err := f.db.Model(&model.AddressBookCollection{}).Where("id = ?", explicit.Id).Count(&count).Error; err != nil || count != 0 {
					t.Fatalf("explicit collection inserted count=%d err=%v", count, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("flag-off explicit id error = %v", err)
			}
			var count int64
			if err := f.db.Model(&model.AddressBookCollection{}).Where("id = ?", explicit.Id).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("flag-off explicit collection count=%d err=%v", count, err)
			}
		})
	}
}

func TestCreateRuleRejectsExplicitID(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newOrgScopeFixture(t, enabled)
			owner := f.createUser("explicit-rule-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			target := f.createUser("explicit-rule-target", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			collection := f.createCollection(owner.Id, "explicit-rule-collection")
			rule := &model.AddressBookCollectionRule{
				IdModel: model.IdModel{Id: 4242}, UserId: owner.Id, CollectionId: collection.Id,
				Rule: 1, Type: model.ShareAddressBookRuleTypePersonal, ToId: target.Id,
			}
			err := AllService.AddressBookService.CreateRule(rule)
			if !errors.Is(err, ErrAddressBookCollectionRuleInvalid) {
				t.Fatalf("create explicit rule id error = %v, want invalid rule", err)
			}
			var count int64
			if err := f.db.Model(&model.AddressBookCollectionRule{}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("explicit rule inserted count=%d err=%v", count, err)
			}
		})
	}
}

func TestRuleDuplicateConflictsAreTypedAndKeepDuplicateKey(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newOrgScopeFixture(t, enabled)
			owner := f.createUser("dup-rule-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			target1 := f.createUser("dup-rule-target-1", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			target2 := f.createUser("dup-rule-target-2", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			collection := f.createCollection(owner.Id, "dup-rule-collection")
			svc := AllService.AddressBookService
			rule := &model.AddressBookCollectionRule{
				UserId: owner.Id, CollectionId: collection.Id, Rule: 1,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: target1.Id,
			}
			if err := svc.CreateRule(rule); err != nil {
				t.Fatalf("seed rule: %v", err)
			}
			duplicate := *rule
			duplicate.Id = 0
			err := svc.CreateRule(&duplicate)
			if err == nil || !isDuplicateKeyError(err) || err.Error() != "address book collection rule exists" {
				t.Fatalf("duplicate create error = %v, want typed duplicate conflict", err)
			}
			other := &model.AddressBookCollectionRule{
				UserId: owner.Id, CollectionId: collection.Id, Rule: 1,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: target2.Id,
			}
			if err := svc.CreateRule(other); err != nil {
				t.Fatalf("seed second rule: %v", err)
			}
			other.ToId = target1.Id
			err = svc.UpdateRule(other)
			if err == nil || !isDuplicateKeyError(err) || err.Error() != "address book collection rule exists" {
				t.Fatalf("duplicate update error = %v, want typed duplicate conflict", err)
			}
		})
	}
}
