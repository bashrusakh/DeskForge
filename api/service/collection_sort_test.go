package service

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/model"
)

func TestCollectionOwnerNameOrder(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.User{}, &model.AddressBookCollection{}); err != nil { t.Fatal(err) }
	owners := []model.User{{Username:"Zulu"}, {Username:"Alpha"}}
	for i := range owners {
		if err := db.Create(&owners[i]).Error; err != nil { t.Fatal(err) }
	}
	for _, collection := range []model.AddressBookCollection{
		{Name:"First", UserId: owners[0].Id},
		{Name:"Second", UserId: owners[1].Id},
		{Name:"Third", UserId: owners[1].Id},
	} {
		if err := db.Create(&collection).Error; err != nil { t.Fatal(err) }
	}
	order, err := (admin.SortQuery{SortBy:"owner", SortOrder:"asc"}).CollectionOrder(true)
	if err != nil { t.Fatal(err) }
	for page, want := range []string{"Second","Third","First"} {
		tx := db.Model(&model.AddressBookCollection{})
		JoinCollectionSortOwner(tx)
		tx.Clauses(order)
		var total int64
		if err := tx.Count(&total).Error; err != nil || total != 3 { t.Fatalf("count=%d error=%v", total,err) }
		var rows []model.AddressBookCollection
		if err := tx.Offset(page).Limit(1).Find(&rows).Error; err != nil { t.Fatal(err) }
		if len(rows) != 1 || rows[0].Name != want { t.Fatalf("page %d = %+v, want %s",page,rows,want) }
	}
}
