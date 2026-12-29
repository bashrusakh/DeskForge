package service

import (
	"database/sql"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func TestAddressBookUpdateAllPreservesCredentialsOmittedBySafeResponse(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer func(db *sql.DB) { _ = db.Close() }(sqlDB)
	if err := db.AutoMigrate(&model.AddressBook{}, &model.AddressBookCollection{}); err != nil {
		t.Fatalf("migrate address book: %v", err)
	}
	previousDB := DB
	DB = db
	t.Cleanup(func() { DB = previousDB })
	if err := db.Create(&model.AddressBookCollection{
		IdModel: model.IdModel{Id: 5}, UserId: 0, Name: "legacy collection",
	}).Error; err != nil {
		t.Fatalf("seed legacy collection: %v", err)
	}

	stored := &model.AddressBook{Id: "peer-id", Password: "password-secret", Hash: "hash-credential", Alias: "old"}
	if err := (&AddressBookService{}).Create(stored); err != nil {
		t.Fatalf("create address book: %v", err)
	}
	var before model.AddressBook
	if err := db.First(&before, stored.RowId).Error; err != nil {
		t.Fatal(err)
	}
	update := &model.AddressBook{RowId: stored.RowId, Id: stored.Id, Alias: "new"}
	if err := (&AddressBookService{}).UpdateAll(update); err != nil {
		t.Fatalf("UpdateAll() error = %v", err)
	}

	var loaded model.AddressBook
	if err := db.First(&loaded, stored.RowId).Error; err != nil {
		t.Fatalf("reload address book: %v", err)
	}
	if loaded.Alias != "new" || loaded.Password != before.Password || loaded.Hash != before.Hash {
		t.Fatal("public fields were not updated or stored credentials were rewritten")
	}
	if plain, err := utils.DecryptSecret(loaded.Password); err != nil || plain != stored.Password {
		t.Fatal("password was not preserved")
	}
	if plain, err := utils.DecryptSecret(loaded.Hash); err != nil || plain != stored.Hash {
		t.Fatal("hash was not preserved")
	}
	for _, scope := range []model.AddressBook{
		{Id: "another-peer"}, {Id: "peer-id", UserId: 7}, {Id: "peer-id", CollectionId: 5},
	} {
		// A distinct source identity: the unique index forbids seeding a row
		// that already shares the target's (user, collection, peer id).
		entry := &model.AddressBook{Id: "source-peer", Hash: "hash", Password: "password"}
		if err := (&AddressBookService{}).Create(entry); err != nil {
			t.Fatal(err)
		}
		scope.RowId = entry.RowId
		if err := (&AddressBookService{}).UpdateAll(&scope); err != nil {
			t.Fatal(err)
		}
		var moved model.AddressBook
		if err := db.First(&moved, entry.RowId).Error; err != nil || moved.Hash != "" || moved.Password != "" {
			t.Fatal("identity transition transferred credentials")
		}
	}
}
