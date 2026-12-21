package service

import (
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func protocolRaw(t *testing.T, db *gorm.DB, table, pk, column string, id uint) string {
	t.Helper()
	var value string
	if err := db.Table(table).Select(column).Where(pk+" = ?", id).Row().Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func assertProtocolCiphertext(t *testing.T, stored, want string) {
	t.Helper()
	got, err := utils.DecryptSecret(stored)
	if err != nil || got != want || (want != "" && (!utils.IsEncryptedSecret(stored) || stored == want)) {
		t.Fatal("protocol credential did not round-trip through authenticated storage")
	}
}

func TestProtocolCredentialServiceWrites(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db := newSecretPersistenceDB(t, &model.AddressBook{}, &model.ShareRecord{})
	svc := &AddressBookService{}
	// Wire strings are opaque, including an envelope-looking password.
	plain := "enc:v1:literal-password"
	hash := strings.Repeat("a", 256)
	ab := &model.AddressBook{Id: "peer", Alias: "before", Password: plain, Hash: hash}
	if err := svc.AddAddressBook(ab); err != nil {
		t.Fatal(err)
	}
	password := func() string { return protocolRaw(t, db, "address_books", "row_id", "password", ab.RowId) }
	rawHash := func() string { return protocolRaw(t, db, "address_books", "row_id", "hash", ab.RowId) }
	assertProtocolCiphertext(t, password(), plain)
	assertProtocolCiphertext(t, rawHash(), hash)
	beforePassword, beforeHash := password(), rawHash()
	for _, data := range []map[string]interface{}{
		{"password": 42, "alias": "rejected"},
		{"hash": nil, "alias": "rejected"},
		{"username": 42, "alias": "rejected"},
		{"tags": "not-json", "alias": "rejected"},
		{"Password": "bypass"},
	} {
		if err := svc.UpdateByMap(ab, data); err == nil {
			t.Fatal("invalid credential update accepted")
		}
	}
	t.Setenv(utils.SecretEncryptionKeyEnv, "")
	if err := svc.UpdateByMap(ab, map[string]interface{}{"password": "replacement", "alias": "rejected"}); err == nil {
		t.Fatal("credential update succeeded without key")
	}
	if err := svc.UpdateAll(&model.AddressBook{RowId: ab.RowId, Id: ab.Id, Hash: "replacement"}); err == nil {
		t.Fatal("struct update succeeded without key")
	}
	if err := svc.Create(&model.AddressBook{Id: "new", Password: "secret"}); err == nil {
		t.Fatal("credential create succeeded without key")
	}
	if err := svc.ShareByWebClient(&model.ShareRecord{Password: "secret"}); err == nil {
		t.Fatal("share creation succeeded without key")
	}
	assertRowCount(t, db, &model.AddressBook{}, 1)
	assertRowCount(t, db, &model.ShareRecord{}, 0)
	if password() != beforePassword || rawHash() != beforeHash ||
		protocolRaw(t, db, "address_books", "row_id", "alias", ab.RowId) != "before" {
		t.Fatal("failed writes changed stored row")
	}
	if err := svc.BatchUpdateTags([]*model.AddressBook{ab}, []string{"tag"}); err != nil {
		t.Fatal(err)
	}
	if password() != beforePassword || rawHash() != beforeHash {
		t.Fatal("tag update changed credentials")
	}
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	if err := svc.UpdateByMap(ab, map[string]interface{}{"password": "new-password", "hash": ""}); err != nil {
		t.Fatal(err)
	}
	assertProtocolCiphertext(t, password(), "new-password")
	if rawHash() != "" {
		t.Fatal("explicit native forget-password update did not clear hash")
	}
	if err := svc.UpdateAll(&model.AddressBook{RowId: ab.RowId, Id: ab.Id, Hash: "new-hash"}); err != nil {
		t.Fatal(err)
	}
	assertProtocolCiphertext(t, password(), "new-password")
	assertProtocolCiphertext(t, rawHash(), "new-hash")
	share := &model.ShareRecord{PeerId: ab.Id, Password: plain, Expire: 0}
	if err := svc.ShareByWebClient(share); err != nil {
		t.Fatal(err)
	}
	assertProtocolCiphertext(t, protocolRaw(t, db, "share_records", "id", "password", share.Id), plain)
	loaded := svc.SharedPeer(share.ShareToken)
	if loaded == nil || loaded.Expire != 0 || loaded.PeerId != ab.Id || loaded.ShareToken != share.ShareToken {
		t.Fatal("share identity or unlimited duration changed")
	}
}

func TestProtocolCredentialMigration(t *testing.T) {
	for _, name := range []string{"success", "missing key", "wrong key", "rollback"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
			db := newCredentialMigrationDB(t)
			if err := db.AutoMigrate(&model.AddressBook{}, &model.ShareRecord{}); err != nil {
				t.Fatal(err)
			}
			// A prior installation ciphertext authenticates the original key.
			previous, err := utils.EncryptSecret("existing-oauth-secret")
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Session(&gorm.Session{SkipHooks: true}).Create(&model.Oauth{ClientSecret: previous}).Error; err != nil {
				t.Fatal(err)
			}
			ab := &model.AddressBook{Id: "legacy", Password: "enc:v1:literal", Hash: "legacy-hash"}
			share := &model.ShareRecord{PeerId: ab.Id, Password: "legacy-share-password", ShareToken: "unchanged-token", Expire: 0}
			for _, row := range []interface{}{ab, share} {
				if err := db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			abPassword := func() string { return protocolRaw(t, db, "address_books", "row_id", "password", ab.RowId) }
			abHash := func() string { return protocolRaw(t, db, "address_books", "row_id", "hash", ab.RowId) }
			sharePassword := func() string { return protocolRaw(t, db, "share_records", "id", "password", share.Id) }
			switch name {
			case "missing key":
				t.Setenv(utils.SecretEncryptionKeyEnv, "")
			case "wrong key":
				t.Setenv(utils.SecretEncryptionKeyEnv, "wrong-key")
			case "rollback":
				if err := db.Exec("CREATE TRIGGER reject_share_update BEFORE UPDATE OF password ON share_records BEGIN SELECT RAISE(ABORT, 'test failure'); END").Error; err != nil {
					t.Fatal(err)
				}
			}
			if name != "success" {
				err := MigrateProtocolCredentials(db)
				if err == nil || strings.Contains(err.Error(), ab.Password) || strings.Contains(err.Error(), share.Password) {
					t.Fatal("migration failure not reported safely")
				}
				if credentialMigrationMarkerCount(t, db) != 0 || abPassword() != ab.Password || abHash() != ab.Hash || sharePassword() != share.Password {
					t.Fatal("failed migration did not roll back all data")
				}
				t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
				if name == "rollback" {
					if err := db.Exec("DROP TRIGGER reject_share_update").Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := MigrateProtocolCredentials(db); err != nil {
				t.Fatal(err)
			}
			pw, hash, shared := abPassword(), abHash(), sharePassword()
			assertProtocolCiphertext(t, pw, ab.Password)
			assertProtocolCiphertext(t, hash, ab.Hash)
			assertProtocolCiphertext(t, shared, share.Password)
			if err := MigrateProtocolCredentials(db); err != nil {
				t.Fatal(err)
			}
			if credentialMigrationMarkerCount(t, db) != 1 || abPassword() != pw || abHash() != hash || sharePassword() != shared {
				t.Fatal("completed migration was not idempotent")
			}
			var loaded model.ShareRecord
			if err := db.First(&loaded, share.Id).Error; err != nil || loaded.ShareToken != share.ShareToken || loaded.Expire != share.Expire || loaded.PeerId != share.PeerId {
				t.Fatal("migration modified share identity")
			}
			for _, key := range []string{"", "wrong-key"} {
				t.Setenv(utils.SecretEncryptionKeyEnv, key)
				if err := MigrateProtocolCredentials(db); err == nil {
					t.Fatal("completed migration permitted startup with wrong or missing key")
				}
			}
		})
	}
}

func TestEmptyProtocolCredentialMigrationWithoutKey(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "")
	db := newSecretPersistenceDB(t, &model.AddressBook{}, &model.ShareRecord{}, &model.DataMigration{})
	if err := MigrateProtocolCredentials(db); err != nil {
		t.Fatal(err)
	}
	if credentialMigrationMarkerCount(t, db) != 1 {
		t.Fatal("empty migration did not record completion")
	}
}

// An empty protocol migration must not permit the first credential write
// under a different key from the installation's existing encrypted data.
func TestProtocolCredentialStartupChecksExistingInstallationKey(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db := newCredentialMigrationDB(t)
	if err := db.AutoMigrate(&model.AddressBook{}, &model.ShareRecord{}); err != nil {
		t.Fatal(err)
	}
	if err := MigrateProtocolCredentials(db); err != nil {
		t.Fatal(err)
	}
	existing, err := utils.EncryptSecret("existing-oauth-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Session(&gorm.Session{SkipHooks: true}).Create(&model.Oauth{ClientSecret: existing}).Error; err != nil {
		t.Fatal(err)
	}
	t.Setenv(utils.SecretEncryptionKeyEnv, "wrong-key")
	if err := MigrateProtocolCredentials(db); err == nil {
		t.Fatal("startup accepted an incorrect installation key with an empty protocol store")
	}
}
