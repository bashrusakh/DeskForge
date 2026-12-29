package service

import (
	"errors"
	"fmt"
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

func TestAddressBookUpdateValidatesCollectionForFinalOwner(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newOrgScopeFixture(t, enabled)
			ownerA := f.createUser("update-col-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			ownerB := f.createUser("update-col-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
			colA := f.createCollection(ownerA.Id, "A collection")
			colB := f.createCollection(ownerB.Id, "B collection")
			svc := AllService.AddressBookService
			seed := func(peerID string) *model.AddressBook {
				t.Helper()
				row := &model.AddressBook{Id: peerID, UserId: ownerA.Id, Alias: "before"}
				if err := f.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
				return row
			}
			load := func(rowID uint) model.AddressBook {
				t.Helper()
				var stored model.AddressBook
				if err := f.db.First(&stored, rowID).Error; err != nil {
					t.Fatal(err)
				}
				return stored
			}

			okRow := seed("update-own-collection")
			if err := svc.UpdateAll(&model.AddressBook{
				RowId: okRow.RowId, Id: okRow.Id, CollectionId: colA.Id, Alias: "moved",
			}); err != nil {
				t.Fatalf("UpdateAll own collection: %v", err)
			}
			if stored := load(okRow.RowId); stored.UserId != ownerA.Id || stored.CollectionId != colA.Id || stored.Alias != "moved" {
				t.Fatalf("own collection update stored = %+v", stored)
			}

			foreignRow := seed("update-foreign-collection")
			for _, updated := range []*model.AddressBook{
				{RowId: foreignRow.RowId, Id: foreignRow.Id, CollectionId: colB.Id, Alias: "bad"},
				{RowId: foreignRow.RowId, Id: foreignRow.Id, CollectionId: colA.Id + 1000, Alias: "bad"},
				{RowId: foreignRow.RowId, Id: foreignRow.Id, UserId: ownerB.Id, CollectionId: colA.Id, Alias: "bad"},
			} {
				err := svc.UpdateAll(updated)
				if !errors.Is(err, ErrAddressBookCollectionOwnerInvalid) {
					t.Fatalf("UpdateAll invalid collection %+v error = %v, want ErrAddressBookCollectionOwnerInvalid", updated, err)
				}
				if stored := load(foreignRow.RowId); stored.UserId != ownerA.Id || stored.CollectionId != 0 ||
					stored.Alias != "before" {
					t.Fatalf("rejected UpdateAll modified row: %+v", stored)
				}
			}
			if err := svc.UpdateAll(&model.AddressBook{
				RowId: foreignRow.RowId, Id: foreignRow.Id, UserId: ownerB.Id, CollectionId: colB.Id, Alias: "moved",
			}); err != nil {
				t.Fatalf("UpdateAll explicit owner matching collection: %v", err)
			}
			if stored := load(foreignRow.RowId); stored.UserId != ownerB.Id || stored.CollectionId != colB.Id {
				t.Fatalf("explicit owner transfer stored = %+v", stored)
			}

			ownedRow := seed("update-owned-foreign-collection")
			for _, updated := range []*model.AddressBook{
				{RowId: ownedRow.RowId, Id: ownedRow.Id, UserId: ownerA.Id, CollectionId: colB.Id, Alias: "bad"},
				{RowId: ownedRow.RowId, Id: ownedRow.Id, UserId: ownerA.Id, CollectionId: colA.Id + 1000, Alias: "bad"},
			} {
				err := svc.UpdateOwned(updated, ownerA.Id)
				if !errors.Is(err, ErrAddressBookCollectionOwnerInvalid) {
					t.Fatalf("UpdateOwned invalid collection error = %v, want ErrAddressBookCollectionOwnerInvalid", err)
				}
				if stored := load(ownedRow.RowId); stored.UserId != ownerA.Id || stored.CollectionId != 0 ||
					stored.Alias != "before" {
					t.Fatalf("rejected UpdateOwned modified row: %+v", stored)
				}
			}

			dbErrRow := seed("update-collection-db-error")
			armed := true
			const callbackName = "test:ab_update_collection_query_failure"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if armed && lockTestTable(tx) == "address_book_collections" {
					armed = false
					_ = tx.AddError(fmt.Errorf("injected collection lookup failure"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })
			err := svc.UpdateAll(&model.AddressBook{
				RowId: dbErrRow.RowId, Id: dbErrRow.Id, CollectionId: colA.Id, Alias: "moved",
			})
			if err == nil || errors.Is(err, ErrAddressBookCollectionOwnerInvalid) {
				t.Fatalf("collection lookup DB failure error = %v, want propagated DB error", err)
			}
			if armed {
				t.Fatal("collection lookup DB failure callback did not run")
			}
			if stored := load(dbErrRow.RowId); stored.Alias != "before" || stored.CollectionId != 0 {
				t.Fatalf("failed collection lookup modified row: %+v", stored)
			}
		})
	}
}

func TestAddressBookUpdateLocksCollectionBeforeRow(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("lock-order-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	collection := f.createCollection(owner.Id, "lock order collection")
	row := &model.AddressBook{Id: "lock-order-peer", UserId: owner.Id}
	if err := f.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	var order []string
	recording := true
	const callbackName = "test:ab_update_lock_order"
	if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if !recording || !lockTestLocksUpdate(tx) {
			return
		}
		table := lockTestTable(tx)
		if table == "address_book_collections" || table == "address_books" {
			order = append(order, table)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

	err := AllService.AddressBookService.UpdateAll(&model.AddressBook{
		RowId: row.RowId, Id: row.Id, CollectionId: collection.Id, Alias: "moved",
	})
	recording = false
	if err != nil {
		t.Fatalf("UpdateAll: %v", err)
	}
	if len(order) != 2 || order[0] != "address_book_collections" || order[1] != "address_books" {
		t.Fatalf("locked query order = %v, want collection before address book", order)
	}
}

func TestDeleteInCollectionRequiresDeviceID(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("delete-col-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	collection := f.createCollection(owner.Id, "delete collection")
	svc := AllService.AddressBookService

	renamed := &model.AddressBook{Id: "old-device-id", UserId: owner.Id, CollectionId: collection.Id}
	if err := f.db.Create(renamed).Error; err != nil {
		t.Fatal(err)
	}
	lookup := *renamed
	if err := f.db.Model(&model.AddressBook{}).Where("row_id = ?", renamed.RowId).
		Update("id", "renamed-device-id").Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteInCollection(&lookup, owner.Id, collection.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("DeleteInCollection renamed row error = %v, want gorm.ErrRecordNotFound", err)
	}
	var stored model.AddressBook
	if err := f.db.First(&stored, renamed.RowId).Error; err != nil || stored.Id != "renamed-device-id" {
		t.Fatalf("renamed row retained = %+v err=%v", stored, err)
	}

	live := &model.AddressBook{Id: "live-device-id", UserId: owner.Id, CollectionId: collection.Id}
	if err := f.db.Create(live).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteInCollection(live, owner.Id, collection.Id); err != nil {
		t.Fatalf("DeleteInCollection live row: %v", err)
	}
	var liveCount int64
	if err := f.db.Model(&model.AddressBook{}).Where("row_id = ?", live.RowId).Count(&liveCount).Error; err != nil || liveCount != 0 {
		t.Fatalf("live row count=%d err=%v, want deleted", liveCount, err)
	}

	blank := &model.AddressBook{RowId: 1, Id: "", UserId: owner.Id, CollectionId: collection.Id}
	if err := svc.DeleteInCollection(blank, owner.Id, collection.Id); !errors.Is(err, gorm.ErrInvalidData) {
		t.Fatalf("DeleteInCollection blank id error = %v, want gorm.ErrInvalidData", err)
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
