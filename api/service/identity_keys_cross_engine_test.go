package service

import (
	"os"
	"path/filepath"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

type identityKeyTestEngine struct {
	name string
	env  string
	open func(t *testing.T, dsn string) gorm.Dialector
}

func identityKeyTestEngines(t *testing.T) []identityKeyTestEngine {
	t.Helper()
	return []identityKeyTestEngine{
		{"sqlite", "", func(t *testing.T, _ string) gorm.Dialector {
			return sqlite.Open(filepath.Join(t.TempDir(), "identity-keys.db"))
		}},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(_ *testing.T, dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", func(_ *testing.T, dsn string) gorm.Dialector {
			return postgres.Open(dsn)
		}},
	}
}

func openIdentityKeyTestDB(t *testing.T, engine identityKeyTestEngine) *gorm.DB {
	t.Helper()
	dsn := ""
	if engine.env != "" {
		dsn = os.Getenv(engine.env)
		if dsn == "" {
			t.Skip("external test database not configured")
		}
	}
	db, err := gorm.Open(engine.open(t, dsn), &gorm.Config{
		Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		t.Fatalf("open %s: %v", engine.name, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get %s handle: %v", engine.name, err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if engine.name != "sqlite" {
		if err := db.Migrator().DropTable(&model.User{}); err != nil {
			t.Fatalf("drop users on %s: %v", engine.name, err)
		}
	}
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("migrate users on %s: %v", engine.name, err)
	}
	return db
}

func seedIdentityKeyUsers(t *testing.T, db *gorm.DB, users []model.User) []model.User {
	t.Helper()
	for i := range users {
		if err := db.Create(&users[i]).Error; err != nil {
			t.Fatalf("seed user %q: %v", users[i].Username, err)
		}
	}
	return users
}

func loadIdentityKeyUser(t *testing.T, db *gorm.DB, id uint) model.User {
	t.Helper()
	var user model.User
	if err := db.First(&user, id).Error; err != nil {
		t.Fatalf("load user %d: %v", id, err)
	}
	return user
}

func requireIdentityKey(t *testing.T, label string, got, want *string) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s key = %q, want NULL", label, *got)
		}
		return
	}
	if got == nil {
		t.Fatalf("%s key = NULL, want %q", label, *want)
	}
	if *got != *want {
		t.Fatalf("%s key = %q, want %q", label, *got, *want)
	}
}

func TestEnsureIdentityKeysCrossPageSwapAcrossEngines(t *testing.T) {
	for _, engine := range identityKeyTestEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openIdentityKeyTestDB(t, engine)
			users := seedIdentityKeyUsers(t, db, []model.User{
				{Username: "swap-alice", Email: "swap-alice@example.com", EmailLinkEligible: true},
				{Username: "swap-bob", Email: "swap-bob@example.com", EmailLinkEligible: true},
			})
			keyAlice := CanonicalIdentityKey("swap-alice")
			keyBob := CanonicalIdentityKey("swap-bob")
			// A per-page clear+write would write Alice's key while Bob still
			// holds it, violating the unique username_key index.
			if err := db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&model.User{}).Where("id = ?", users[0].Id).
					UpdateColumn("username_key", *keyBob).Error; err != nil {
					return err
				}
				return tx.Model(&model.User{}).Where("id = ?", users[1].Id).
					UpdateColumn("username_key", *keyAlice).Error
			}); err != nil {
				t.Fatalf("%s seed swapped keys: %v", engine.name, err)
			}
			for run := 0; run < 2; run++ {
				if err := ensureIdentityKeysWithPageSize(db, 1); err != nil {
					t.Fatalf("%s repair swapped keys run %d: %v", engine.name, run, err)
				}
				alice := loadIdentityKeyUser(t, db, users[0].Id)
				bob := loadIdentityKeyUser(t, db, users[1].Id)
				requireIdentityKey(t, engine.name+" alice username", alice.UsernameKey, keyAlice)
				requireIdentityKey(t, engine.name+" bob username", bob.UsernameKey, keyBob)
				requireIdentityKey(t, engine.name+" alice email", alice.EmailKey, CanonicalIdentityKey("swap-alice@example.com"))
				requireIdentityKey(t, engine.name+" bob email", bob.EmailKey, CanonicalIdentityKey("swap-bob@example.com"))
			}
		})
	}
}

func TestEnsureIdentityKeysCrossPageCollisionsAcrossEngines(t *testing.T) {
	for _, engine := range identityKeyTestEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openIdentityKeyTestDB(t, engine)
			// With page size 2 the filtered NULL-key passes see rows in pairs:
			//   collide is a pre-existing holder, " collide " is its duplicate;
			//   split and " split " have no holder; pair and " pair " share one
			//   page (id8/id9) so phase 2 skips them as an in-page duplicate.
			users := seedIdentityKeyUsers(t, db, []model.User{
				{Username: "collide", UsernameKey: CanonicalIdentityKey("collide")},
				{Username: "filler-a"},
				{Username: "filler-b"},
				{Username: " collide "},
				{Username: "split"},
				{Username: "filler-c"},
				{Username: " split "},
				{Username: "pair"},
				{Username: " pair "},
				{Username: "filler-d"},
			})
			colliding := []int{0, 3, 4, 6, 7, 8}
			fillers := []struct {
				index int
				name  string
			}{{1, "filler-a"}, {2, "filler-b"}, {5, "filler-c"}, {9, "filler-d"}}
			for run := 0; run < 2; run++ {
				if err := ensureIdentityKeysWithPageSize(db, 2); err != nil {
					t.Fatalf("%s repair collisions run %d: %v", engine.name, run, err)
				}
				for _, index := range colliding {
					user := loadIdentityKeyUser(t, db, users[index].Id)
					if user.UsernameKey != nil {
						t.Fatalf("%s collision user %q key = %q, want NULL", engine.name, user.Username, *user.UsernameKey)
					}
				}
				for _, filler := range fillers {
					user := loadIdentityKeyUser(t, db, users[filler.index].Id)
					requireIdentityKey(t, engine.name+" "+filler.name, user.UsernameKey, CanonicalIdentityKey(filler.name))
				}
			}
		})
	}
}

func TestEnsureIdentityKeysEmailEligibilityAcrossEngines(t *testing.T) {
	for _, engine := range identityKeyTestEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openIdentityKeyTestDB(t, engine)
			stale := "v0:deadbeef"
			users := seedIdentityKeyUsers(t, db, []model.User{
				{Username: "email-alice", Email: " Alice@Example.com ", EmailLinkEligible: true},
				{Username: "email-dup-a", Email: "dup@example.com", EmailLinkEligible: true},
				{Username: "email-ineligible", Email: "ineligible@example.com", EmailKey: &stale},
				{Username: "email-empty", Email: "", EmailLinkEligible: true, EmailKey: &stale},
				{Username: "email-dup-b", Email: " DUP@Example.com ", EmailLinkEligible: true},
				{Username: "email-space", Email: "   ", EmailLinkEligible: true, EmailKey: &stale},
				{Username: "email-stale", Email: "stale@example.com", EmailLinkEligible: true, EmailKey: CanonicalIdentityKey("other@example.com")},
			})
			wantDup := CanonicalIdentityKey("dup@example.com")
			checks := []struct {
				index int
				email *string
			}{
				{0, CanonicalIdentityKey("alice@example.com")},
				{1, wantDup},
				{2, nil},
				{3, nil},
				{4, wantDup},
				{5, nil},
				{6, CanonicalIdentityKey("stale@example.com")},
			}
			for run := 0; run < 2; run++ {
				if err := ensureIdentityKeysWithPageSize(db, 2); err != nil {
					t.Fatalf("%s repair emails run %d: %v", engine.name, run, err)
				}
				for _, check := range checks {
					user := loadIdentityKeyUser(t, db, users[check.index].Id)
					requireIdentityKey(t, engine.name+" "+user.Username+" email", user.EmailKey, check.email)
					requireIdentityKey(t, engine.name+" "+user.Username+" username", user.UsernameKey, CanonicalIdentityKey(user.Username))
				}
			}
		})
	}
}

func TestBackfillHistoricalEmailLinkEligibleAcrossEngines(t *testing.T) {
	for _, engine := range identityKeyTestEngines(t) {
		t.Run(engine.name, func(t *testing.T) {
			db := openIdentityKeyTestDB(t, engine)
			sentinel := "sentinel-key"
			keep := "keep-key"
			users := seedIdentityKeyUsers(t, db, []model.User{
				{Username: "bf-eligible-stale", Email: "one@example.com", EmailKey: &sentinel},
				{Username: "bf-eligible-missing", Email: "two@example.com"},
				{Username: "bf-already-eligible", Email: "three@example.com", EmailLinkEligible: true, EmailKey: &keep},
				{Username: "bf-whitespace", Email: "  \t ", EmailLinkEligible: true, EmailKey: &sentinel},
				{Username: "bf-empty", Email: "", EmailLinkEligible: true},
				{Username: "bf-key-only", Email: "", EmailKey: &sentinel},
				{Username: "bf-correct-empty", Email: "   "},
			})
			checks := []struct {
				index    int
				eligible bool
				key      *string
			}{
				{0, true, &sentinel},
				{1, true, nil},
				{2, true, &keep},
				{3, false, nil},
				{4, false, nil},
				{5, false, nil},
				{6, false, nil},
			}
			for run := 0; run < 2; run++ {
				if err := db.Transaction(func(tx *gorm.DB) error {
					return backfillHistoricalEmailLinkEligibleWithPageSize(tx, 2)
				}); err != nil {
					t.Fatalf("%s backfill historical emails run %d: %v", engine.name, run, err)
				}
				for _, check := range checks {
					user := loadIdentityKeyUser(t, db, users[check.index].Id)
					if user.EmailLinkEligible != check.eligible {
						t.Fatalf("%s %q eligible = %v, want %v", engine.name, user.Username, user.EmailLinkEligible, check.eligible)
					}
					requireIdentityKey(t, engine.name+" "+user.Username+" email", user.EmailKey, check.key)
				}
			}
		})
	}
}
