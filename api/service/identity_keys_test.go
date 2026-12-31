package service

import (
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

func TestCanonicalIdentityKey(t *testing.T) {
	const aliceHash = "v1:2bd806c97f0e00af1a1fc3328fa763a9269723c8db8fac4f93af71db186d6e90"
	for _, tc := range []struct {
		name        string
		value       string
		want        *string
		sameAsValue string
	}{
		{"canonical ASCII", "alice", ptrString(aliceHash), ""},
		{"case and surrounding whitespace", "  Alice\t", ptrString(aliceHash), "alice"},
		{"case folding sharp s", "STRASSE", ptrString("v1:16d96952087774fee069b7585d3991b24d90c181c09b2129b4908c35baa7f0c0"), "Straße"},
		{"NFC and NFD accents", "Jose\u0301", ptrString(*CanonicalIdentityKey("José")), "José"},
		{"empty", "", nil, ""},
		{"whitespace only", " \t\n ", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CanonicalIdentityKey(tc.value)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("CanonicalIdentityKey(%q) = %q, want nil", tc.value, *got)
				}
				return
			}
			if got == nil || *got != *tc.want {
				t.Fatalf("CanonicalIdentityKey(%q) = %v, want %q", tc.value, got, *tc.want)
			}
			if tc.sameAsValue != "" {
				other := CanonicalIdentityKey(tc.sameAsValue)
				if other == nil || *other != *got {
					t.Fatalf("CanonicalIdentityKey(%q) = %v, want %q", tc.sameAsValue, other, *got)
				}
			}
		})
	}
	if got := CanonicalIdentityKey("alice"); got == nil || len(*got) != 3+64 {
		t.Fatalf("key length = %v, want 67", got)
	}
}

func ptrString(value string) *string { return &value }

func TestEnsureIdentityKeysPhaseAndEligibility(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	users := []model.User{
		{Username: "Alice", Email: " Alice@Example.com ", EmailLinkEligible: true},
		{Username: "alice", Email: "alice@example.com", EmailLinkEligible: true},
		{Username: "bob", Email: "bob@example.com"},
		{Username: "collide", Email: ""},
		{Username: " collide ", Email: "   ", EmailLinkEligible: true},
	}
	for i := range users {
		if err := db.Create(&users[i]).Error; err != nil {
			t.Fatalf("create user %d: %v", i, err)
		}
	}
	if err := EnsureIdentityKeys(db); err != nil {
		t.Fatalf("EnsureIdentityKeys: %v", err)
	}
	loaded := make([]model.User, 0, len(users))
	if err := db.Order("id asc").Find(&loaded).Error; err != nil {
		t.Fatalf("load users: %v", err)
	}
	// "Alice" and "alice" collapse into one collision group (case fold).
	for _, index := range []int{0, 1} {
		if loaded[index].UsernameKey != nil {
			t.Fatalf("colliding user %d key = %q, want NULL", index, *loaded[index].UsernameKey)
		}
	}
	// The duplicate email in the same organization keeps the same key.
	wantEmail := CanonicalIdentityKey("alice@example.com")
	if loaded[0].EmailKey == nil || loaded[1].EmailKey == nil ||
		*loaded[0].EmailKey != *wantEmail || *loaded[1].EmailKey != *wantEmail {
		t.Fatalf("duplicate email keys = %v / %v, want %q", loaded[0].EmailKey, loaded[1].EmailKey, *wantEmail)
	}
	// Ineligible email keeps a NULL key and an empty eligible email stays NULL.
	if loaded[2].EmailKey != nil || loaded[4].EmailKey != nil {
		t.Fatalf("ineligible/empty email keys = %v / %v, want NULL", loaded[2].EmailKey, loaded[4].EmailKey)
	}
	if loaded[3].UsernameKey != nil || loaded[4].UsernameKey != nil {
		t.Fatalf("whitespace collision keys = %v / %v, want NULL", loaded[3].UsernameKey, loaded[4].UsernameKey)
	}

	// Swap stored keys and use a wrong version prefix to prove two-phase repair.
	bobKey := *CanonicalIdentityKey("bob")
	wrong := "v0:deadbeef"
	oldBobKey := ptrString(bobKey)
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.User{}).Where("id = ?", loaded[2].Id).UpdateColumn("username_key", oldBobKey).Error; err != nil {
			return err
		}
		return tx.Model(&model.User{}).Where("id = ?", loaded[2].Id).UpdateColumn("username_key", wrong).Error
	}); err != nil {
		t.Fatalf("seed stale key: %v", err)
	}
	if err := EnsureIdentityKeys(db); err != nil {
		t.Fatalf("repair stale key: %v", err)
	}
	bob := model.User{}
	if err := db.First(&bob, loaded[2].Id).Error; err != nil {
		t.Fatalf("load bob: %v", err)
	}
	if bob.UsernameKey == nil || *bob.UsernameKey != bobKey {
		t.Fatalf("stale key not repaired: %v, want %q", bob.UsernameKey, bobKey)
	}
	if err := EnsureIdentityKeys(db); err != nil {
		t.Fatalf("idempotent EnsureIdentityKeys: %v", err)
	}
	encoded, err := json.Marshal(bob)
	if err != nil {
		t.Fatalf("marshal user: %v", err)
	}
	for _, hidden := range []string{"username_key", "email_key", "email_link_eligible"} {
		if strings.Contains(string(encoded), hidden) {
			t.Fatalf("user JSON exposes %q", hidden)
		}
	}
}
