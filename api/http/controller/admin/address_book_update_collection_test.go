package admin

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

func adminABLocksUpdate(tx *gorm.DB) bool {
	locking, ok := tx.Statement.Clauses["FOR"].Expression.(clause.Locking)
	return ok && locking.Strength == clause.LockingStrengthUpdate
}

func TestAdminAddressBookUpdateValidatesCollectionForLockedFinalOwner(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName+"/owner transfer race rejects foreign collection", func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			row := &model.AddressBook{Id: "race-peer", UserId: f.owner.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			const callbackName = "test:admin_ab_owner_transfer_before_lock"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if !armed || adminABTable(tx) != "address_books" || !adminABLocksUpdate(tx) {
					return
				}
				armed = false
				if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
					"UPDATE address_books SET user_id = ? WHERE row_id = ?", f.target1.Id, row.RowId); err != nil {
					_ = tx.AddError(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

			armed = true
			res := callAdminAB(t, (&AddressBook{}).Update, "/admin/address_book/update",
				fmt.Sprintf(`{"row_id":%d,"id":"race-peer","collection_id":%d,"alias":"moved"}`,
					row.RowId, f.collection.Id))
			if armed {
				t.Fatal("owner transfer callback did not run")
			}
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
				t.Fatalf("owner-transfer update = %+v, want Params error", res)
			}
			var stored model.AddressBook
			if err := f.db.First(&stored, row.RowId).Error; err != nil {
				t.Fatal(err)
			}
			if stored.UserId != f.owner.Id || stored.CollectionId != 0 || stored.Alias != "before" {
				t.Fatalf("rejected update modified the row: %+v", stored)
			}
			var leaked int64
			if err := f.db.Model(&model.AddressBook{}).
				Where("user_id = ? AND collection_id = ?", f.target1.Id, f.collection.Id).
				Count(&leaked).Error; err != nil || leaked != 0 {
				t.Fatalf("foreign collection attached to new owner count=%d err=%v", leaked, err)
			}
		})

		t.Run(flagName+"/valid collection update succeeds", func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			row := &model.AddressBook{Id: "ok-peer", UserId: f.owner.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			res := callAdminAB(t, (&AddressBook{}).Update, "/admin/address_book/update",
				fmt.Sprintf(`{"row_id":%d,"id":"ok-peer","collection_id":%d,"alias":"moved"}`,
					row.RowId, f.collection.Id))
			if res.Status != http.StatusOK || res.Code != 0 {
				t.Fatalf("valid collection update = %+v, want success", res)
			}
			var stored model.AddressBook
			if err := f.db.First(&stored, row.RowId).Error; err != nil {
				t.Fatal(err)
			}
			if stored.UserId != f.owner.Id || stored.CollectionId != f.collection.Id || stored.Alias != "moved" {
				t.Fatalf("valid collection update stored = %+v", stored)
			}
		})

		t.Run(flagName+"/collection lookup failure maps to existing error policy", func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			row := &model.AddressBook{Id: "db-error-peer", UserId: f.owner.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			const callbackName = "test:admin_ab_collection_lock_failure"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if !armed || adminABTable(tx) != "address_book_collections" || !adminABLocksUpdate(tx) {
					return
				}
				armed = false
				_ = tx.AddError(fmt.Errorf("injected collection lookup failure"))
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

			armed = true
			res := callAdminAB(t, (&AddressBook{}).Update, "/admin/address_book/update",
				fmt.Sprintf(`{"row_id":%d,"id":"db-error-peer","collection_id":%d,"alias":"moved"}`,
					row.RowId, f.collection.Id))
			if armed {
				t.Fatal("collection lookup failure callback did not run")
			}
			if enabled {
				if res.Status != http.StatusServiceUnavailable || res.Code != http.StatusServiceUnavailable ||
					res.Message != "AuthDatabaseUnavailable" {
					t.Fatalf("flag-on collection lookup failure = %+v, want bounded 503", res)
				}
			} else {
				if res.Status != http.StatusOK || res.Code != 101 ||
					!strings.Contains(res.Message, "injected collection lookup failure") {
					t.Fatalf("flag-off collection lookup failure = %+v, want operation failure", res)
				}
			}
			var stored model.AddressBook
			if err := f.db.First(&stored, row.RowId).Error; err != nil {
				t.Fatal(err)
			}
			if stored.UserId != f.owner.Id || stored.CollectionId != 0 || stored.Alias != "before" {
				t.Fatalf("failed collection lookup modified the row: %+v", stored)
			}
		})
	}
}
