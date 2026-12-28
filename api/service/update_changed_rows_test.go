package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// forceZeroRowsAffectedOnUpdate emulates MySQL's changed-rows RowsAffected
// semantics, where an unchanged UPDATE affects zero rows.
func forceZeroRowsAffectedOnUpdate(t *testing.T, db *gorm.DB, table string) {
	t.Helper()
	name := "test:mysql_changed_rows_" + table
	if err := db.Callback().Update().After("gorm:update").Register(name, func(tx *gorm.DB) {
		current := tx.Statement.Table
		if tx.Statement.Schema != nil {
			current = tx.Statement.Schema.Table
		}
		if current == table {
			tx.RowsAffected = 0
		}
	}); err != nil {
		t.Fatalf("register update callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(name) })
}

func TestTagUpdateSurvivesMySQLChangedRows(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	ownerA := f.createUser("mysql-tag-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("mysql-tag-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	colA := f.createCollection(ownerA.Id, "Tag A")
	colB := f.createCollection(ownerB.Id, "Tag B")
	forceZeroRowsAffectedOnUpdate(t, f.db, "tags")
	svc := AllService.TagService
	seed := func(name string, ownerID, colID uint) *model.Tag {
		t.Helper()
		tag := &model.Tag{UserId: ownerID, CollectionId: colID, Name: name, Color: 1}
		if err := f.db.Create(tag).Error; err != nil {
			t.Fatal(err)
		}
		return tag
	}
	input := func(id, owner, col uint, name string, color uint) *model.Tag {
		return &model.Tag{IdModel: model.IdModel{Id: id}, UserId: owner, CollectionId: col, Name: name, Color: color}
	}
	methods := []struct {
		name string
		call func(id, owner, col uint, name string, color uint) error
	}{
		{"admin", func(id, owner, col uint, name string, color uint) error {
			return svc.Update(input(id, owner, col, name, color))
		}},
		{"owned", func(id, owner, col uint, name string, color uint) error {
			return svc.UpdateOwned(input(id, owner, col, name, color), owner)
		}},
		{"owned in collection", func(id, owner, col uint, name string, color uint) error {
			return svc.UpdateOwnedInCollection(input(id, owner, col, name, color), owner, col)
		}},
	}
	for _, tc := range methods {
		t.Run(tc.name+" no-op and mutation", func(t *testing.T) {
			tag := seed("stable-"+tc.name, ownerA.Id, colA.Id)
			if err := tc.call(tag.Id, ownerA.Id, colA.Id, tag.Name, tag.Color); err != nil {
				t.Fatalf("no-op update: %v", err)
			}
			assertTagRow(t, f, tag.Id, tag.Name, tag.Color, ownerA.Id, colA.Id)
			if err := tc.call(tag.Id, ownerA.Id, colA.Id, "changed-"+tc.name, 2); err != nil {
				t.Fatalf("mutation update: %v", err)
			}
			assertTagRow(t, f, tag.Id, "changed-"+tc.name, 2, ownerA.Id, colA.Id)
		})
	}

	t.Run("missing and foreign stay untouched", func(t *testing.T) {
		if err := svc.Update(input(999999, ownerA.Id, 0, "missing", 1)); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("admin missing update error = %v, want not found", err)
		}
		foreign := seed("foreign-stable", ownerB.Id, colB.Id)
		for _, tc := range methods[1:] {
			if err := tc.call(999999, ownerA.Id, colA.Id, "missing", 1); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("%s missing update error = %v, want not found", tc.name, err)
			}
			if err := tc.call(foreign.Id, ownerA.Id, colA.Id, "hijacked", 9); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("%s foreign update error = %v, want not found", tc.name, err)
			}
		}
		assertTagRow(t, f, foreign.Id, "foreign-stable", 1, ownerB.Id, colB.Id)
	})

	t.Run("admin ownership change is not success", func(t *testing.T) {
		tag := seed("race-stable", ownerA.Id, colA.Id)
		const callbackName = "test:tag_admin_zero_with_owner_change"
		if err := f.db.Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Schema == nil || tx.Statement.Schema.Table != "tags" {
				return
			}
			if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
				"UPDATE tags SET user_id = ?, collection_id = ? WHERE id = ?",
				ownerB.Id, colB.Id, tag.Id); err != nil {
				_ = tx.AddError(err)
			}
			tx.RowsAffected = 0
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.db.Callback().Update().Remove(callbackName) })
		err := svc.Update(input(tag.Id, ownerA.Id, colA.Id, tag.Name, tag.Color))
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("ownership-changed update error = %v, want not found", err)
		}
		assertTagRow(t, f, tag.Id, "race-stable", 1, ownerA.Id, colA.Id)
	})
}

func TestAddressBookUpdateSurvivesMySQLChangedRows(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	ownerA := f.createUser("mysql-ab-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("mysql-ab-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	colA := f.createCollection(ownerA.Id, "AB A")
	colB := f.createCollection(ownerB.Id, "AB B")
	forceZeroRowsAffectedOnUpdate(t, f.db, "address_books")
	svc := AllService.AddressBookService
	seed := func(peerID string, ownerID, colID uint) model.AddressBook {
		t.Helper()
		row := &model.AddressBook{Id: peerID, UserId: ownerID, CollectionId: colID, Alias: "stable", Username: "owner-name"}
		if err := f.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		return *row
	}
	input := func(row model.AddressBook, alias string) *model.AddressBook {
		copy := row
		copy.Password, copy.Hash, copy.Alias = "", "", alias
		return &copy
	}
	assertRow := func(t *testing.T, row model.AddressBook, alias string, ownerID, colID uint) {
		t.Helper()
		var stored model.AddressBook
		if err := f.db.First(&stored, row.RowId).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Id != row.Id || stored.Alias != alias || stored.UserId != ownerID ||
			stored.CollectionId != colID || stored.Username != "owner-name" {
			t.Fatalf("stored address book = %+v, want alias=%q owner=%d collection=%d id=%q",
				stored, alias, ownerID, colID, row.Id)
		}
	}
	methods := []struct {
		name string
		call func(row model.AddressBook, alias string) error
	}{
		{"update by map", func(row model.AddressBook, alias string) error {
			return svc.UpdateByMap(&row, map[string]interface{}{"alias": alias})
		}},
		{"update owned", func(row model.AddressBook, alias string) error {
			return svc.UpdateOwned(input(row, alias), ownerA.Id)
		}},
		{"update all", func(row model.AddressBook, alias string) error {
			return svc.UpdateAll(input(row, alias))
		}},
	}
	for _, tc := range methods {
		t.Run(tc.name+" no-op and mutation", func(t *testing.T) {
			row := seed("peer-"+tc.name, ownerA.Id, colA.Id)
			if err := tc.call(row, row.Alias); err != nil {
				t.Fatalf("no-op update: %v", err)
			}
			assertRow(t, row, "stable", ownerA.Id, colA.Id)
			if err := tc.call(row, "changed-"+tc.name); err != nil {
				t.Fatalf("mutation update: %v", err)
			}
			assertRow(t, row, "changed-"+tc.name, ownerA.Id, colA.Id)
		})
	}

	t.Run("missing and foreign stay untouched", func(t *testing.T) {
		if err := svc.UpdateByMap(&model.AddressBook{RowId: 999999, Id: "missing", UserId: ownerA.Id, CollectionId: colA.Id}, map[string]interface{}{"alias": "x"}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateByMap missing error = %v, want not found", err)
		}
		if err := svc.UpdateOwned(&model.AddressBook{RowId: 999999, Id: "missing", UserId: ownerA.Id, CollectionId: colA.Id}, ownerA.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateOwned missing error = %v, want not found", err)
		}
		if err := svc.UpdateAll(&model.AddressBook{RowId: 999999, Id: "missing", UserId: ownerA.Id, CollectionId: colA.Id}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateAll missing error = %v, want not found", err)
		}
		foreign := seed("foreign-peer", ownerB.Id, colB.Id)
		hijack := model.AddressBook{RowId: foreign.RowId, Id: foreign.Id, UserId: ownerA.Id, CollectionId: colA.Id}
		if err := svc.UpdateByMap(&hijack, map[string]interface{}{"alias": "hijacked"}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateByMap foreign error = %v, want not found", err)
		}
		if err := svc.UpdateOwned(input(hijack, "hijacked"), ownerA.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateOwned foreign error = %v, want not found", err)
		}
		assertRow(t, foreign, "stable", ownerB.Id, colB.Id)
	})
}

func TestCollectionUpdateSurvivesMySQLChangedRows(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	ownerA := f.createUser("mysql-coll-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("mysql-coll-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	colB := f.createCollection(ownerB.Id, "foreign-collection")
	forceZeroRowsAffectedOnUpdate(t, f.db, "address_book_collections")
	svc := AllService.AddressBookService
	assertRow := func(t *testing.T, id uint, name string, ownerID uint) {
		t.Helper()
		var stored model.AddressBookCollection
		if err := f.db.First(&stored, id).Error; err != nil {
			t.Fatal(err)
		}
		if stored.Name != name || stored.UserId != ownerID {
			t.Fatalf("stored collection = %+v, want name=%q owner=%d", stored, name, ownerID)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(id uint, name string) error
	}{
		{"owned", func(id uint, name string) error {
			return svc.UpdateCollectionOwned(&model.AddressBookCollection{IdModel: model.IdModel{Id: id}, UserId: ownerA.Id, Name: name}, ownerA.Id)
		}},
		{"admin", func(id uint, name string) error {
			return svc.UpdateCollection(&model.AddressBookCollection{IdModel: model.IdModel{Id: id}, Name: name})
		}},
	} {
		t.Run(tc.name+" no-op and mutation", func(t *testing.T) {
			col := f.createCollection(ownerA.Id, tc.name+"-collection")
			if err := tc.mutate(col.Id, col.Name); err != nil {
				t.Fatalf("no-op update: %v", err)
			}
			assertRow(t, col.Id, col.Name, ownerA.Id)
			if err := tc.mutate(col.Id, tc.name+"-renamed"); err != nil {
				t.Fatalf("mutation update: %v", err)
			}
			assertRow(t, col.Id, tc.name+"-renamed", ownerA.Id)
		})
	}
	t.Run("missing and foreign stay untouched", func(t *testing.T) {
		if err := svc.UpdateCollectionOwned(&model.AddressBookCollection{IdModel: model.IdModel{Id: 999999}, UserId: ownerA.Id, Name: "missing"}, ownerA.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateCollectionOwned missing error = %v, want not found", err)
		}
		if err := svc.UpdateCollection(&model.AddressBookCollection{IdModel: model.IdModel{Id: 999999}, Name: "missing"}); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateCollection missing error = %v, want not found", err)
		}
		if err := svc.UpdateCollectionOwned(&model.AddressBookCollection{IdModel: model.IdModel{Id: colB.Id}, UserId: ownerA.Id, Name: "hijacked"}, ownerA.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("UpdateCollectionOwned foreign error = %v, want not found", err)
		}
		assertRow(t, colB.Id, "foreign-collection", ownerB.Id)
	})
}
