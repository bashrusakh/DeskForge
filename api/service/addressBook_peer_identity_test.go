package service

import (
	"fmt"
	"os"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/utils"
)

// addressBookTestEngines follows the repository's external-database pattern:
// SQLite always runs, MySQL and PostgreSQL run when their DSN is configured.
func addressBookTestEngines() []struct {
	name string
	env  string
	open func(string) gorm.Dialector
} {
	return []struct {
		name string
		env  string
		open func(string) gorm.Dialector
	}{
		{"sqlite", "", func(string) gorm.Dialector { return sqlite.Open(":memory:") }},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", postgres.Open},
	}
}

// openAddressBookTestDB opens one engine, makes address_books the only table of
// the (disposable) test database, and routes the service package at it.
func openAddressBookTestDB(t *testing.T, engine string, open func(string) gorm.Dialector) *gorm.DB {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db, err := gorm.Open(open(""), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open %s: %v", engine, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get %s handle: %v", engine, err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if engine != "sqlite" {
		if err := db.Migrator().DropTable(&model.AddressBook{}, &model.User{}); err != nil {
			t.Fatalf("drop address book tables on %s: %v", engine, err)
		}
	}
	if err := db.AutoMigrate(&model.User{}, &model.AddressBook{}, &model.AddressBookCollection{}); err != nil {
		t.Fatalf("migrate address book on %s: %v", engine, err)
	}
	for _, id := range []uint{7, 8} {
		if err := db.Create(&model.User{
			IdModel: model.IdModel{Id: id}, Username: fmt.Sprintf("address-book-owner-%d", id),
		}).Error; err != nil {
			t.Fatalf("seed address-book owner %d on %s: %v", id, engine, err)
		}
	}
	for id, owner := range map[uint]uint{3: 7, 4: 7, 5: 8} {
		testNoErr(t, db.Create(&model.AddressBookCollection{IdModel: model.IdModel{Id: id}, UserId: owner, Name: fmt.Sprintf("collection-%d", id)}).Error, "seed address-book collection on "+engine)
	}
	previousDB := DB
	DB = db
	t.Cleanup(func() { DB = previousDB })
	return db
}

// TestAddressBookAddPeerKeepsOneRowPerIdentity is the regression for issue
// 619: the address book is a map keyed by (user_id, collection_id, id), so
// repeated adds must converge on one row instead of appending shadow copies.
// Failure on the pre-fix code: the second add inserts a second row.
func TestAddressBookAddPeerKeepsOneRowPerIdentity(t *testing.T) {
	for _, tc := range addressBookTestEngines() {
		t.Run(tc.name, func(t *testing.T) {
			dsn := ""
			if tc.env != "" {
				dsn = os.Getenv(tc.env)
				if dsn == "" {
					t.Skip("external test database not configured")
				}
			}
			db := openAddressBookTestDB(t, tc.name, func(string) gorm.Dialector { return tc.open(dsn) })
			svc := &AddressBookService{}
			add := func(entry *model.AddressBook) {
				t.Helper()
				if err := svc.AddAddressBook(entry); err != nil {
					t.Fatalf("add %q: %v", entry.Id, err)
				}
			}
			identity := func(alias, hash string) *model.AddressBook {
				return &model.AddressBook{
					Id: "peer-1", UserId: 7, CollectionId: 3, Alias: alias, Hash: hash,
					Tags: custom_types.AutoJson([]byte(`["` + alias + `"]`)),
				}
			}
			add(identity("first", "hash-1"))
			add(identity("second", "hash-2"))
			// A blank credential keeps the stored secret: the stock client
			// omits the credential it is not setting.
			add(identity("third", ""))

			var rows []model.AddressBook
			if err := db.Order("row_id").Find(&rows).Error; err != nil {
				t.Fatalf("list address book: %v", err)
			}
			if len(rows) != 1 {
				t.Fatalf("address_books rows after 3 adds of one peer = %d, want 1", len(rows))
			}
			if rows[0].Alias != "third" || string(rows[0].Tags) != `["third"]` {
				t.Fatalf("last add did not win: alias=%q tags=%s", rows[0].Alias, rows[0].Tags)
			}
			plain, err := utils.DecryptSecret(rows[0].Hash)
			if err != nil || plain != "hash-2" {
				t.Fatalf("stored hash = %q (err %v), want the preserved hash-2", plain, err)
			}

			// The identity is per user and per collection, not per peer id.
			add(&model.AddressBook{Id: "peer-1", UserId: 7, CollectionId: 4})
			add(&model.AddressBook{Id: "peer-1", UserId: 8, CollectionId: 5})
			var count int64
			if err := db.Model(&model.AddressBook{}).Count(&count).Error; err != nil {
				t.Fatalf("count address book: %v", err)
			}
			if count != 3 {
				t.Fatalf("address_books rows across 3 identities = %d, want 3", count)
			}
		})
	}
}

// TestAddressBookCreateRejectsDuplicateIdentity pins the strict create path
// used by the admin endpoints (which pre-check and answer ItemExists): the
// unique index must refuse a second row even when a check-then-insert races.
func TestAddressBookCreateRejectsDuplicateIdentity(t *testing.T) {
	db := openAddressBookTestDB(t, "sqlite", func(string) gorm.Dialector { return sqlite.Open(":memory:") })
	svc := &AddressBookService{}
	if err := svc.Create(&model.AddressBook{Id: "peer-1", UserId: 7}); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := svc.Create(&model.AddressBook{Id: "peer-1", UserId: 7}); err == nil {
		t.Fatal("second create of one identity succeeded, want a unique violation")
	}
	var count int64
	if err := db.Model(&model.AddressBook{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("address_books rows = %d (err %v), want 1", count, err)
	}
}
