package orm

import (
	"io"
	"log"
	"testing"
	"time"

	"rustdesk-server/api/model/custom_types"
)

type autoTimeStampRow struct {
	Id        uint                  `gorm:"primaryKey"`
	Name      string                `gorm:"default:'';not null"`
	CreatedAt custom_types.AutoTime `gorm:"type:timestamp"`
	UpdatedAt custom_types.AutoTime `gorm:"type:timestamp"`
}

func (autoTimeStampRow) TableName() string { return "auto_time_stamp_rows" }

func TestORMAutoTimestampsUseUTC(t *testing.T) {
	t.Chdir(t.TempDir())
	originalLocal := time.Local
	time.Local = time.FixedZone("local-test", 5*60*60+30*60)
	t.Cleanup(func() { time.Local = originalLocal })

	db, err := NewSqlite(&SqliteConfig{
		MaxIdleConns:    1,
		MaxOpenConns:    1,
		ConnMaxLifetime: time.Minute,
		ConnMaxIdleTime: time.Second,
	}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("NewSqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	now := db.NowFunc()
	if now.Location() != time.UTC || now.Format(time.RFC3339) != now.UTC().Format(time.RFC3339) {
		t.Fatalf("NowFunc = %v (%v), want UTC", now, now.Location())
	}
	if err := db.AutoMigrate(&autoTimeStampRow{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}

	before := time.Now().UTC()
	row := &autoTimeStampRow{Name: "first"}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	after := time.Now().UTC()
	for name, stamp := range map[string]time.Time{"created_at": time.Time(row.CreatedAt), "updated_at": time.Time(row.UpdatedAt)} {
		if stamp.Location() != time.UTC || stamp.Before(before.Add(-time.Second)) || stamp.After(after.Add(time.Second)) {
			t.Fatalf("%s = %v (%v), want UTC near now", name, stamp, stamp.Location())
		}
	}

	oldLocal := time.Now().In(time.FixedZone("old-local", 3*60*60)).Add(-time.Hour)
	if err := db.Model(row).UpdateColumn("updated_at", custom_types.AutoTime(oldLocal)).Error; err != nil {
		t.Fatalf("seed updated_at: %v", err)
	}
	var seeded autoTimeStampRow
	if err := db.First(&seeded, row.Id).Error; err != nil {
		t.Fatal(err)
	}
	if got := time.Time(seeded.UpdatedAt); got.Format(time.RFC3339) != oldLocal.UTC().Format(time.RFC3339) {
		t.Fatalf("seeded updated_at = %v, want UTC %s", got, oldLocal.UTC().Format(time.RFC3339))
	}

	if err := db.Model(&autoTimeStampRow{}).Where("id = ?", row.Id).Update("name", "second").Error; err != nil {
		t.Fatalf("Update: %v", err)
	}
	var updated autoTimeStampRow
	if err := db.First(&updated, row.Id).Error; err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Time(updated.UpdatedAt)
	if _, offset := updatedAt.Zone(); offset != 0 || updatedAt.Before(before.Add(-time.Second)) || updatedAt.After(time.Now().UTC().Add(time.Second)) {
		t.Fatalf("updated_at = %v (offset %d), want UTC near now", updatedAt, offset)
	}
}
