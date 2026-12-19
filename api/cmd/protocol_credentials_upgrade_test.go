package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/utils"
)

// Frozen schema-292 definitions of the affected tables. Do not use the
// current models to seed legacy credentials: that would skip column widening.
type addressBook292 struct {
	RowId            uint                   `gorm:"primaryKey" json:"row_id"`
	Id               string                 `json:"id" gorm:"default:0;not null;index"`
	Username         string                 `json:"username" gorm:"default:'';not null;"`
	Password         string                 `json:"-" gorm:"default:'';not null;"`
	Hostname         string                 `json:"hostname" gorm:"default:'';not null;"`
	Alias            string                 `json:"alias" gorm:"default:'';not null;"`
	Platform         string                 `json:"platform" gorm:"default:'';not null;"`
	Tags             custom_types.AutoJson  `json:"tags" gorm:"not null;" swaggertype:"array,string"`
	Hash             string                 `json:"-" gorm:"default:'';not null;"`
	UserId           uint                   `json:"user_id" gorm:"default:0;not null;index"`
	ForceAlwaysRelay bool                   `json:"forceAlwaysRelay" gorm:"default:0;not null;"`
	RdpPort          string                 `json:"rdpPort" gorm:"default:'';not null;"`
	RdpUsername      string                 `json:"rdpUsername" gorm:"default:'';not null;"`
	Online           bool                   `json:"online" gorm:"default:0;not null;"`
	LoginName        string                 `json:"loginName" gorm:"default:'';not null;"`
	SameServer       bool                   `json:"sameServer" gorm:"default:0;not null;"`
	CollectionId     uint                   `json:"collection_id" gorm:"default:0;not null;index"`
	Collection       *model.AddressBookCollection `json:"collection,omitempty"`
	model.TimeModel
}

func (addressBook292) TableName() string { return "address_books" }

type shareRecord292 struct {
	model.IdModel
	UserId       uint   `json:"user_id" gorm:"default:0;not null;index"`
	PeerId       string `json:"peer_id" gorm:"default:'';not null;index"`
	ShareToken   string `json:"-" gorm:"default:'';not null;index"`
	PasswordType string `json:"password_type" gorm:"default:'';not null;"`
	Password     string `json:"-" gorm:"default:'';not null;"`
	Expire       int64  `json:"expire" gorm:"default:0;not null;"`
	model.TimeModel
}

func (shareRecord292) TableName() string { return "share_records" }

func TestProtocolCredentialUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name string
		env string
		open func(string) gorm.Dialector
	}{
		{"sqlite", "", func(string) gorm.Dialector { return sqlite.Open(":memory:") }},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", postgres.Open},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := ""
			if tc.env != "" {
				dsn = os.Getenv(tc.env)
				if dsn == "" {
					t.Skip("external test database not configured")
				}
			}
			db, err := gorm.Open(tc.open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent), DisableForeignKeyConstraintWhenMigrating: true})
			mustNoError(t, err)
			sqlDB, err := db.DB()
			mustNoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = sqlDB.Close() })
			tables, err := db.Migrator().GetTables()
			mustNoError(t, err)
			if len(tables) != 0 {
				t.Fatal("upgrade fixture requires a disposable empty database")
			}
			verifyProtocolCredentialUpgrade(t, db, tc.name)
		})
	}
}

func verifyProtocolCredentialUpgrade(t *testing.T, db *gorm.DB, engine string) {
	t.Helper()
	previousDB, previousLogger, previousType := global.DB, global.Logger, global.Config.Gorm.Type
	global.DB, global.Logger = db, apilogger.Discard()
	switch engine {
	case "mysql":
		global.Config.Gorm.Type = config.TypeMysql
	case "postgresql":
		global.Config.Gorm.Type = config.TypePostgresql
	default:
		global.Config.Gorm.Type = config.TypeSqlite
	}
	t.Cleanup(func() {
		global.DB, global.Logger, global.Config.Gorm.Type = previousDB, previousLogger, previousType
	})
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	mustNoError(t, db.AutoMigrate(&model.Version{}, &model.DataMigration{}, &model.AddressBookCollection{}, &addressBook292{}, &shareRecord292{}))
	mustNoError(t, db.Create(&model.Version{Version: 292}).Error)
	mustNoError(t, db.Create(&model.DataMigration{Name: "legacy-credentials-v1"}).Error)
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	stamp := model.TimeModel{CreatedAt: custom_types.AutoTime(created), UpdatedAt: custom_types.AutoTime(created.Add(time.Hour))}
	password := strings.Repeat("x", 230) + "  "
	hash := "enc:v1:" + strings.Repeat("h", 230)
	ab := addressBook292{Id: "peer", UserId: 7, CollectionId: 0, Password: password, Hash: hash, Tags: custom_types.AutoJson([]byte("[]")), TimeModel: stamp}
	mustNoError(t, db.Create(&ab).Error)
	shares := []shareRecord292{
		{UserId: 7, PeerId: ab.Id, ShareToken: "finite-token", PasswordType: "once", Password: password, Expire: 1800, TimeModel: stamp},
		{UserId: 7, PeerId: ab.Id, ShareToken: "unlimited-token", PasswordType: "fixed", Password: hash, Expire: 0, TimeModel: stamp},
	}
	for i := range shares {
		mustNoError(t, db.Create(&shares[i]).Error)
	}
	mustNoError(t, db.First(&ab, "row_id = ?", ab.RowId).Error)
	for i := range shares {
		mustNoError(t, db.First(&shares[i], shares[i].Id).Error)
	}
	mustNoError(t, DatabaseAutoUpdate())
	var version model.Version
	mustNoError(t, db.Last(&version).Error)
	if version.Version != DatabaseVersion || countCredentialMigrationMarkers(t, db) != 1 {
		t.Fatal("schema upgrade did not retain the legacy completion marker")
	}
	read := func() (model.AddressBook, []model.ShareRecord) {
		t.Helper()
		var entry model.AddressBook
		var records []model.ShareRecord
		mustNoError(t, db.First(&entry, "row_id = ?", ab.RowId).Error)
		mustNoError(t, db.Order("id").Find(&records).Error)
		if len(records) != len(shares) {
			t.Fatal("share count changed")
		}
		return entry, records
	}
	assertPlain := func() {
		t.Helper()
		entry, records := read()
		if entry.Password != password || entry.Hash != hash || records[0].Password != password || records[1].Password != hash || countCredentialMigrationMarkers(t, db) != 1 {
			t.Fatal("failed migration changed plaintext or completion marker")
		}
	}
	assertPlain()
	t.Setenv(utils.SecretEncryptionKeyEnv, "")
	if err := migrateStartupCredentials(db); err == nil {
		t.Fatal("startup accepted migration without a key")
	}
	assertPlain()
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	// Reject a share update after the address-book writes have run.
	var reject, restore string
	switch engine {
	case "sqlite":
		reject = "CREATE TRIGGER reject_protocol_share BEFORE UPDATE OF password ON share_records BEGIN SELECT RAISE(ABORT, 'fixture failure'); END"
		restore = "DROP TRIGGER reject_protocol_share"
	case "mysql":
		reject = "ALTER TABLE share_records ADD CONSTRAINT reject_protocol_share CHECK (LENGTH(password) <= 256)"
		restore = "ALTER TABLE share_records DROP CHECK reject_protocol_share"
	default:
		reject = "ALTER TABLE share_records ADD CONSTRAINT reject_protocol_share CHECK (LENGTH(password) <= 256)"
		restore = "ALTER TABLE share_records DROP CONSTRAINT reject_protocol_share"
	}
	mustNoError(t, db.Exec(reject).Error)
	if err := migrateStartupCredentials(db); err == nil {
		t.Fatal("startup accepted a failed share credential update")
	}
	assertPlain()
	mustNoError(t, db.Exec(restore).Error)
	mustNoError(t, migrateStartupCredentials(db))
	entry, records := read()
	check := func(stored, original string) {
		t.Helper()
		plain, err := utils.DecryptSecret(stored)
		if err != nil || plain != original || stored == original || len(stored) <= 256 {
			t.Fatal("credential was not losslessly encrypted into widened storage")
		}
	}
	check(entry.Password, password)
	check(entry.Hash, hash)
	if entry.RowId != ab.RowId || entry.Id != ab.Id || entry.UserId != ab.UserId || entry.CollectionId != ab.CollectionId ||
		!time.Time(entry.CreatedAt).Equal(time.Time(ab.CreatedAt)) || !time.Time(entry.UpdatedAt).Equal(time.Time(ab.UpdatedAt)) {
		t.Fatal("address book identity or timestamps changed")
	}
	for i, record := range records {
		before := shares[i]
		check(record.Password, before.Password)
		if record.Id != before.Id || record.PeerId != before.PeerId || record.UserId != before.UserId ||
			record.ShareToken != before.ShareToken || record.PasswordType != before.PasswordType || record.Expire != before.Expire ||
			record.CredentialFormat != model.ShareCredentialHash ||
			!time.Time(record.CreatedAt).Equal(time.Time(before.CreatedAt)) || !time.Time(record.UpdatedAt).Equal(time.Time(before.UpdatedAt)) {
			t.Fatal("share identity, expiry or timestamps changed")
		}
		expiry, valid := record.Expiry()
		if !valid || (record.Expire == 0 && expiry != nil) || (record.Expire != 0 && (expiry == nil || !expiry.Equal(time.Time(before.CreatedAt).Add(time.Duration(before.Expire)*time.Second)))) {
			t.Fatal("share expiration changed")
		}
	}
	markersBeforeRestart := migrationMarkerNames(t, db)
	mustNoError(t, DatabaseAutoUpdate())
	mustNoError(t, migrateStartupCredentials(db))
	repeated, repeatedShares := read()
	if repeated.Password != entry.Password || repeated.Hash != entry.Hash || repeatedShares[0].Password != records[0].Password ||
		repeatedShares[1].Password != records[1].Password || migrationMarkerNames(t, db) != markersBeforeRestart {
		t.Fatal("restart rewrote credentials or migration markers")
	}
	for _, key := range []string{"", "wrong-key"} {
		t.Setenv(utils.SecretEncryptionKeyEnv, key)
		if err := migrateStartupCredentials(db); err == nil {
			t.Fatal("restart accepted an invalid installation key")
		}
	}
}
