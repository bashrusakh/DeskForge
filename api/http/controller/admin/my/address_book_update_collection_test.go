package my

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

func myABLocksUpdate(tx *gorm.DB) bool {
	locking, ok := tx.Statement.Clauses["FOR"].Expression.(clause.Locking)
	return ok && locking.Strength == clause.LockingStrengthUpdate
}

func TestMyAddressBookUpdateMapsCollectionOwnershipSentinel(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName+"/collection ownership transfer race maps to Params error", func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			collection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "own collection"}
			if err := f.db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
			row := &model.AddressBook{Id: "my-race-peer", UserId: f.caller.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			const callbackName = "test:my_ab_collection_transfer_before_lock"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if !armed || myABTable(tx) != "address_book_collections" || !myABLocksUpdate(tx) {
					return
				}
				armed = false
				if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
					"UPDATE address_book_collections SET user_id = ? WHERE id = ?", f.other.Id, collection.Id); err != nil {
					_ = tx.AddError(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

			armed = true
			res := callMyListHandler(t, f.caller, (&AddressBook{}).Update,
				fmt.Sprintf(`{"row_id":%d,"id":"my-race-peer","user_id":%d,"collection_id":%d,"alias":"moved"}`,
					row.RowId, f.caller.Id, collection.Id))
			if armed {
				t.Fatal("collection ownership callback did not run")
			}
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
				t.Fatalf("collection-transfer update = %+v, want Params error", res)
			}
			var stored model.AddressBook
			if err := f.db.First(&stored, row.RowId).Error; err != nil {
				t.Fatal(err)
			}
			if stored.UserId != f.caller.Id || stored.CollectionId != 0 || stored.Alias != "before" {
				t.Fatalf("rejected update modified the row: %+v", stored)
			}
			var storedCollection model.AddressBookCollection
			if err := f.db.First(&storedCollection, collection.Id).Error; err != nil ||
				storedCollection.UserId != f.caller.Id {
				t.Fatalf("rejected update left collection = %+v err=%v", storedCollection, err)
			}
		})

		t.Run(flagName+"/valid collection update succeeds", func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			collection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "own collection"}
			if err := f.db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
			row := &model.AddressBook{Id: "my-ok-peer", UserId: f.caller.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			res := callMyListHandler(t, f.caller, (&AddressBook{}).Update,
				fmt.Sprintf(`{"row_id":%d,"id":"my-ok-peer","user_id":%d,"collection_id":%d,"alias":"moved"}`,
					row.RowId, f.caller.Id, collection.Id))
			if res.Status != http.StatusOK || res.Code != 0 {
				t.Fatalf("valid collection update = %+v, want success", res)
			}
			var stored model.AddressBook
			if err := f.db.First(&stored, row.RowId).Error; err != nil {
				t.Fatal(err)
			}
			if stored.UserId != f.caller.Id || stored.CollectionId != collection.Id || stored.Alias != "moved" {
				t.Fatalf("valid collection update stored = %+v", stored)
			}
		})

		t.Run(flagName+"/collection lookup failure maps to existing error policy", func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			collection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "own collection"}
			if err := f.db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
			row := &model.AddressBook{Id: "my-db-error-peer", UserId: f.caller.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			const callbackName = "test:my_ab_collection_lock_failure"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if !armed || myABTable(tx) != "address_book_collections" || !myABLocksUpdate(tx) {
					return
				}
				armed = false
				_ = tx.AddError(fmt.Errorf("injected collection lookup failure"))
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

			armed = true
			res := callMyListHandler(t, f.caller, (&AddressBook{}).Update,
				fmt.Sprintf(`{"row_id":%d,"id":"my-db-error-peer","user_id":%d,"collection_id":%d,"alias":"moved"}`,
					row.RowId, f.caller.Id, collection.Id))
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
			if stored.UserId != f.caller.Id || stored.CollectionId != 0 || stored.Alias != "before" {
				t.Fatalf("failed collection lookup modified the row: %+v", stored)
			}
		})
	}
}
