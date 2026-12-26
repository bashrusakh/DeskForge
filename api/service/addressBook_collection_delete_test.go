package service

import (
	"errors"
	"fmt"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func setupCollectionDeleteTest(t *testing.T) (*gorm.DB, *model.AddressBookCollection, *model.AddressBookCollection) {
	t.Helper()
	db := newPeerProjectionDB(t)
	if err := db.AutoMigrate(&model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.AddressBook{}, &model.Tag{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	previousDB, previousServices := DB, AllService
	DB, AllService = db, &Service{AddressBookService: &AddressBookService{}}
	t.Cleanup(func() { DB, AllService = previousDB, previousServices })
	seed := func(name string) *model.AddressBookCollection {
		collection := &model.AddressBookCollection{UserId: 7, Name: name}
		if err := db.Create(collection).Error; err != nil {
			t.Fatalf("create collection: %v", err)
		}
		for i := 0; i < 2; i++ {
			item := fmt.Sprintf("%s-%d", name, i)
			for _, row := range []any{
				&model.AddressBookCollectionRule{UserId: 7, CollectionId: collection.Id, ToId: uint(i + 1), Rule: 1, Type: 1},
				&model.AddressBook{Id: item, UserId: 7, CollectionId: collection.Id},
				&model.Tag{UserId: 7, CollectionId: collection.Id, Name: item},
			} {
				if err := db.Create(row).Error; err != nil {
					t.Fatalf("create child: %v", err)
				}
			}
		}
		return collection
	}
	return db, seed("target"), seed("other")
}

func assertCollectionRows(t *testing.T, db *gorm.DB, collection *model.AddressBookCollection, present bool, each int64) {
	t.Helper()
	var collections int64
	if err := db.Model(&model.AddressBookCollection{}).Where("id = ?", collection.Id).Count(&collections).Error; err != nil {
		t.Fatalf("count collection: %v", err)
	}
	wantCollection := int64(0)
	if present {
		wantCollection = 1
	}
	if collections != wantCollection {
		t.Fatalf("collection rows = %d, want %d", collections, wantCollection)
	}
	for name, dest := range map[string]any{
		"rules": &model.AddressBookCollectionRule{}, "books": &model.AddressBook{}, "tags": &model.Tag{},
	} {
		var count int64
		if err := db.Model(dest).Where("collection_id = ?", collection.Id).Count(&count).Error; err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		if count != each {
			t.Fatalf("%s rows = %d, want %d", name, count, each)
		}
	}
}

func TestDeleteCollectionRemovesChildrenTagsAndRollsBackFailures(t *testing.T) {
	db, target, other := setupCollectionDeleteTest(t)
	if err := AllService.AddressBookService.DeleteCollection(nil); !errors.Is(err, gorm.ErrInvalidData) {
		t.Fatalf("nil error = %v", err)
	}
	if err := AllService.AddressBookService.DeleteCollection(&model.AddressBookCollection{}); !errors.Is(err, gorm.ErrInvalidData) {
		t.Fatalf("zero-id error = %v", err)
	}
	assertCollectionRows(t, db, target, true, 2)
	if err := AllService.AddressBookService.DeleteCollection(target); err != nil {
		t.Fatalf("delete: %v", err)
	}
	assertCollectionRows(t, db, target, false, 0)
	assertCollectionRows(t, db, other, true, 2)
	for _, table := range []string{
		"address_book_collection_rules", "address_books", "tags", "address_book_collections",
	} {
		t.Run(table, func(t *testing.T) {
			db, target, _ := setupCollectionDeleteTest(t)
			wantErr := errors.New("simulated delete failure")
			callbackName := "test:delete_collection_failure_" + table
			if err := db.Callback().Delete().Before("gorm:delete").Register(callbackName, func(tx *gorm.DB) {
				if tx.Statement.Schema != nil && tx.Statement.Schema.Table == table {
					_ = tx.AddError(wantErr)
				}
			}); err != nil {
				t.Fatalf("register callback: %v", err)
			}
			t.Cleanup(func() { _ = db.Callback().Delete().Remove(callbackName) })
			if err := AllService.AddressBookService.DeleteCollection(target); !errors.Is(err, wantErr) {
				t.Fatalf("error = %v, want %v", err, wantErr)
			}
			assertCollectionRows(t, db, target, true, 2)
		})
	}
}

func TestDeleteCollectionScopesChildrenByOwner(t *testing.T) {
	db, target, _ := setupCollectionDeleteTest(t)
	foreignRows := []any{
		&model.AddressBookCollectionRule{UserId: 8, CollectionId: target.Id, ToId: 9, Rule: 1, Type: 1},
		&model.AddressBook{Id: "foreign-entry", UserId: 8, CollectionId: target.Id},
		&model.Tag{UserId: 8, CollectionId: target.Id, Name: "foreign-tag"},
	}
	for _, row := range foreignRows {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create foreign-owned row: %v", err)
		}
	}
	if err := AllService.AddressBookService.DeleteCollection(target); err != nil {
		t.Fatalf("delete collection: %v", err)
	}
	for name, modelValue := range map[string]any{
		"rules": &model.AddressBookCollectionRule{},
		"books": &model.AddressBook{},
		"tags":  &model.Tag{},
	} {
		var own, foreign int64
		if err := db.Model(modelValue).Where("collection_id = ? AND user_id = ?", target.Id, uint(7)).Count(&own).Error; err != nil {
			t.Fatalf("count own %s: %v", name, err)
		}
		if err := db.Model(modelValue).Where("collection_id = ? AND user_id = ?", target.Id, uint(8)).Count(&foreign).Error; err != nil {
			t.Fatalf("count foreign %s: %v", name, err)
		}
		if own != 0 || foreign != 1 {
			t.Fatalf("%s rows after delete: own=%d foreign=%d, want 0/1", name, own, foreign)
		}
	}
}
