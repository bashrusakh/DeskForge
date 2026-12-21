package service

import (
	"math"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestPaginateBounds(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		if err := db.Create(&model.User{Username: "user-" + string(rune('a'+i))}).Error; err != nil {
			t.Fatal(err)
		}
	}
	oldDB := DB
	t.Cleanup(func() { DB = oldDB })
	DB = db
	us := &UserService{}

	// A request above the cap is served at the cap, not rejected and not
	// honored in full.
	res, err := us.ListChecked(1, model.MaxPageSize+1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.PageSize != int64(model.MaxPageSize) {
		t.Fatalf("page size = %d, want %d", res.PageSize, model.MaxPageSize)
	}
	if len(res.Users) != 25 || res.Total != 25 {
		t.Fatalf("rows = %d total = %d, want 25/25", len(res.Users), res.Total)
	}

	// An enormously large page must neither overflow nor panic; it simply
	// serves an empty page.
	huge, err := us.ListChecked(math.MaxUint, model.MaxPageSize, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(huge.Users) != 0 {
		t.Fatalf("huge page returned %d rows", len(huge.Users))
	}
	if huge.Page <= 0 {
		t.Fatalf("huge page metadata overflowed: %d", huge.Page)
	}

	// Second page is offset by exactly one page.
	second, err := us.ListChecked(2, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Users) != 10 {
		t.Fatalf("second page rows = %d, want 10", len(second.Users))
	}
}
