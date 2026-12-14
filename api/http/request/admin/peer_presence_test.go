package admin

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestPeerPresenceFiltersPartitionHeartbeatsWithinOwnerScope(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.Peer{}); err != nil { t.Fatal(err) }
	for _, peer := range []model.Peer{
		{Id: "boundary", UserId: 1, LastOnlineTime: 940},
		{Id: "recent", UserId: 1, LastOnlineTime: 941},
		{Id: "now", UserId: 1, LastOnlineTime: 1000},
		{Id: "future", UserId: 1, LastOnlineTime: 1001},
		{Id: "missing", UserId: 1, LastOnlineTime: 0},
		{Id: "negative", UserId: 1, LastOnlineTime: -1},
		{Id: "foreign", UserId: 2, LastOnlineTime: 999},
	} {
		if err := db.Create(&peer).Error; err != nil { t.Fatal(err) }
	}
	for _, tc := range []struct { status string; want []string }{
		{"online", []string{"now", "recent"}},
		{"offline", []string{"boundary"}},
		{"unknown", []string{"future", "missing", "negative"}},
	} {
		tx := db.Model(&model.Peer{}).Where("user_id = ?", 1)
		(PeerQuery{Presence: tc.status}).ApplyPresence(tx, 1000)
		var total int64
		if err := tx.Count(&total).Error; err != nil || total != int64(len(tc.want)) { t.Fatalf("%s count=%d err=%v", tc.status, total, err) }
		var ids []string
		if err := tx.Order("id asc").Pluck("id", &ids).Error; err != nil { t.Fatal(err) }
		for i, id := range tc.want {
			if ids[i] != id { t.Fatalf("%s got %v want %v", tc.status, ids, tc.want) }
		}
	}
}
