package main

import (
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// legacyAuditFile is the pre-307 (originally 295, before that 288) audit_files schema with the real MySQL-ish
// shape: untagged strings map to varchar(256) through the ORM's
// DefaultStringSize, so the fixture declares that width explicitly. SQLite
// keeps the declared type verbatim, so the widening to text is observable on
// every engine instead of passing trivially where the legacy type was text.
type legacyAuditFile struct {
	Id        uint      `gorm:"primaryKey"`
	FromPeer  string    `gorm:"default:'';not null;index"`
	Info      string    `gorm:"type:varchar(256);default:'';not null;"`
	IsFile    bool      `gorm:"default:0;not null;"`
	Path      string    `gorm:"type:varchar(256);default:'';not null;"`
	PeerId    string    `gorm:"default:'';not null;index"`
	Type      int       `gorm:"default:0;not null;"`
	Uuid      string    `gorm:"default:'';not null;"`
	Ip        string    `gorm:"default:'';not null;"`
	Num       int       `gorm:"default:0;not null;"`
	FromName  string    `gorm:"default:'';not null;"`
	CreatedAt time.Time `gorm:"type:timestamp;"`
	UpdatedAt time.Time `gorm:"type:timestamp;"`
}

func (legacyAuditFile) TableName() string { return "audit_files" }

// auditColumnTypes maps a table's declared column types to lower case.
func auditColumnTypes(t *testing.T, db *gorm.DB, dest any) map[string]string {
	t.Helper()
	columnTypes, err := db.Migrator().ColumnTypes(dest)
	if err != nil {
		t.Fatalf("read column types: %v", err)
	}
	types := make(map[string]string, len(columnTypes))
	for _, column := range columnTypes {
		types[column.Name()] = strings.ToLower(column.DatabaseTypeName())
	}
	return types
}

// TestAuditFileColumnsMigrateAndPreserveRows runs the real startup migration
// gate over a pre-307 (originally 295, before that 288) SQLite install: the audit file columns become text,
// existing rows survive the SQLite table rebuild, and a row at the request-side
// bounds (Path 1024, Info 4096 bytes) round-trips.
func TestAuditFileColumnsMigrateAndPreserveRows(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &legacyAuditFile{}); err != nil {
		t.Fatalf("create legacy audit table: %v", err)
	}
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	legacy := &legacyAuditFile{
		FromPeer: "from-peer", Info: `{"files":[]}`, Path: "/legacy/path",
		PeerId: "peer", Uuid: "uuid", Ip: "192.0.2.1", FromName: "from-name",
		CreatedAt: created, UpdatedAt: created,
	}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatalf("seed legacy audit row: %v", err)
	}
	// The fixture must really be the narrow pre-307 (originally 295) shape, or the text
	// assertion after migration would pass even without a migration.
	for _, name := range []string{"info", "path"} {
		if got := auditColumnTypes(t, db, &legacyAuditFile{})[name]; got == "text" {
			t.Fatalf("legacy %s column is already text (%q); the widening assertion would not discriminate", name, got)
		}
	}

	if err := migrateSchemaAndRecordVersion(db, DatabaseVersion, func(db *gorm.DB) error {
		return db.AutoMigrate(&model.AuditFile{})
	}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var versions []model.Version
	if err := db.Find(&versions).Error; err != nil {
		t.Fatalf("read database versions: %v", err)
	}
	if len(versions) != 1 || versions[0].Version != DatabaseVersion {
		t.Fatalf("database versions = %#v, want one version %d", versions, DatabaseVersion)
	}

	// The pre-migration row must survive the SQLite table rebuild intact.
	var got model.AuditFile
	if err := db.First(&got, legacy.Id).Error; err != nil {
		t.Fatalf("migrated row lost: %v", err)
	}
	if got.PeerId != legacy.PeerId || got.FromPeer != legacy.FromPeer ||
		got.Info != legacy.Info || got.Path != legacy.Path || got.FromName != legacy.FromName {
		t.Fatalf("migrated row = %+v, want fields of %+v", got, legacy)
	}
	if createdTime := time.Time(got.CreatedAt); !createdTime.Equal(created) {
		t.Fatalf("created_at = %v, want %v preserved", createdTime, created)
	}

	// The storage type itself is widened, not just the Go field.
	types := auditColumnTypes(t, db, &model.AuditFile{})
	for _, name := range []string{"info", "path"} {
		if types[name] != "text" {
			t.Fatalf("%s column type = %q, want text (got %#v)", name, types[name], types)
		}
	}

	// A row at the request-side bounds must fit the new storage.
	atBounds := &model.AuditFile{
		PeerId: "peer", FromPeer: "from-peer", FromName: "from-name",
		Ip: "192.0.2.1", Uuid: "uuid",
		Info: `{"files":[{"name":"` + strings.Repeat("i", 4000) + `"}]}`,
		Path: strings.Repeat("p", 1024),
	}
	if err := db.Create(atBounds).Error; err != nil {
		t.Fatalf("insert row at request bounds: %v", err)
	}
	var reread model.AuditFile
	if err := db.First(&reread, atBounds.Id).Error; err != nil {
		t.Fatalf("re-read row at request bounds: %v", err)
	}
	if len(reread.Info) != len(atBounds.Info) || len(reread.Path) != len(atBounds.Path) {
		t.Fatalf("stored lengths = info %d, path %d; want %d, %d",
			len(reread.Info), len(reread.Path), len(atBounds.Info), len(atBounds.Path))
	}
}
