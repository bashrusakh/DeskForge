package service

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestShareCreationValidatesDuration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ShareRecord{}); err != nil {
		t.Fatal(err)
	}
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
	svc := &AddressBookService{}
	for _, seconds := range []int64{-1, model.MaxShareExpirySeconds+1, 1<<63-1} {
		record := &model.ShareRecord{Expire: seconds}
		if err := svc.ShareByWebClient(record); err == nil || record.ShareToken != "" {
			t.Fatal("invalid duration accepted")
		}
	}
	for _, seconds := range []int64{0, 3600, model.MaxShareExpirySeconds} {
		record := &model.ShareRecord{Expire: seconds}
		if err := svc.ShareByWebClient(record); err != nil || record.ShareToken == "" {
			t.Fatalf("valid duration rejected: %v", err)
		}
	}
	var count int64
	if err := db.Model(&model.ShareRecord{}).Count(&count).Error; err != nil || count != 3 {
		t.Fatalf("unexpected persisted count: %d (%v)", count, err)
	}
}
