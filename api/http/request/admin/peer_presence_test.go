package admin

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestPeerPresenceFiltersPartitionHbbsSnapshotWithinOwnerScope(t *testing.T) {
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
	if err := db.AutoMigrate(&model.Peer{}); err != nil {
		t.Fatal(err)
	}
	const now int64 = 1000
	for _, peer := range []model.Peer{
		{Id: "online", UserId: 1, HbbsOnline: true},
		{Id: "offline", UserId: 1},
		{Id: "heartbeat-only", UserId: 1, LastOnlineTime: now},
		{Id: "foreign", UserId: 2, HbbsOnline: true},
	} {
		if err := db.Create(&peer).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		syncedAt int64
		status   string
		want     []string
	}{
		{now, "online", []string{"online"}},
		{now, "offline", []string{"heartbeat-only", "offline"}},
		{now, "unknown", nil},
		// One window later the snapshot is stale: every row is unknown, and
		// an online flag cannot outlive the snapshot.
		{now - model.PeerPresenceWindowSeconds, "online", nil},
		{now - model.PeerPresenceWindowSeconds, "offline", nil},
		{now - model.PeerPresenceWindowSeconds, "unknown", []string{"heartbeat-only", "offline", "online"}},
	} {
		tx := db.Model(&model.Peer{}).Where("user_id = ?", 1)
		(PeerQuery{Presence: tc.status}).ApplyPresence(tx, tc.syncedAt, now)
		var total int64
		if err := tx.Count(&total).Error; err != nil || total != int64(len(tc.want)) {
			t.Fatalf("%s at %d count=%d err=%v", tc.status, tc.syncedAt, total, err)
		}
		var ids []string
		if err := tx.Order("id asc").Pluck("id", &ids).Error; err != nil {
			t.Fatal(err)
		}
		for i, id := range tc.want {
			if ids[i] != id {
				t.Fatalf("%s at %d got %v want %v", tc.status, tc.syncedAt, ids, tc.want)
			}
		}
	}
}
