package service

import (
	"reflect"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestMarkDeletedPeerDevicesRuleAndClearing(t *testing.T) {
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
	if err := db.AutoMigrate(&model.AddressBook{}, &model.Peer{}); err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasColumn(&model.AddressBook{}, "deleted") {
		t.Fatal("computed deleted marker was migrated as a column")
	}
	previousDB := DB
	DB = db
	t.Cleanup(func() { DB = previousDB })

	entries := []*model.AddressBook{
		{Id: "gone-only", UserId: 7, Alias: "gone"},
		{Id: "gone-only", UserId: 8, CollectionId: 3, Alias: "gone shared copy"},
		{Id: "matched", UserId: 7, Alias: "matched"},
		{Id: "matched-then-gone", UserId: 7, Alias: "mtg"},
		{Id: "gone-then-matched", UserId: 7, Alias: "gtm"},
		{Id: "no-peer", UserId: 7, Alias: "none"},
		{Id: "quarantined-only", UserId: 7, Alias: "quar"},
		{Id: "gone-and-quarantined", UserId: 7, Alias: "gq"},
		{Id: "gone-duplicate", UserId: 7, Alias: "gd"},
		{Id: "unreconciled-only", UserId: 7, Alias: "unrec"},
	}
	for _, entry := range entries {
		if err := db.Create(entry).Error; err != nil {
			t.Fatalf("create entry %s: %v", entry.Id, err)
		}
	}
	// Rows are seeded in both orders so a first-row lookup cannot pass.
	peers := []model.Peer{
		{Id: "gone-only", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "matched", MatchState: model.PeerMatchStateMatched},
		{Id: "matched-then-gone", MatchState: model.PeerMatchStateMatched},
		{Id: "matched-then-gone", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-then-matched", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-then-matched", MatchState: model.PeerMatchStateMatched},
		{Id: "quarantined-only", MatchState: model.PeerMatchStateQuarantined},
		{Id: "gone-and-quarantined", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-and-quarantined", MatchState: model.PeerMatchStateQuarantined},
		{Id: "gone-duplicate", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-duplicate", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "unreconciled-only", MatchState: model.PeerMatchStateUnreconciled},
	}
	for i := range peers {
		if err := db.Create(&peers[i]).Error; err != nil {
			t.Fatalf("create peer %s: %v", peers[i].Id, err)
		}
	}
	var storedBefore []model.AddressBook
	if err := db.Order("row_id").Find(&storedBefore).Error; err != nil {
		t.Fatal(err)
	}
	var peersBefore []model.Peer
	if err := db.Order("row_id").Find(&peersBefore).Error; err != nil {
		t.Fatal(err)
	}

	svc := &AddressBookService{}
	if err := svc.MarkDeletedPeerDevices(entries); err != nil {
		t.Fatalf("MarkDeletedPeerDevices: %v", err)
	}
	wantDeleted := map[string]bool{
		"gone-only":            true,
		"matched":              false,
		"matched-then-gone":    false,
		"gone-then-matched":    false,
		"no-peer":              false,
		"quarantined-only":     false,
		"gone-and-quarantined": true,
		"gone-duplicate":       true,
		"unreconciled-only":    false,
	}
	for _, entry := range entries {
		if entry.Deleted != wantDeleted[entry.Id] {
			t.Errorf("entry %s (user %d, collection %d) Deleted = %v, want %v",
				entry.Id, entry.UserId, entry.CollectionId, entry.Deleted, wantDeleted[entry.Id])
		}
		if safe := entry.Safe(); safe == nil || safe.Deleted != entry.Deleted {
			t.Errorf("entry %s Safe().Deleted did not copy %v", entry.Id, entry.Deleted)
		}
	}

	// Marking is response-only: neither table changes.
	var storedAfter []model.AddressBook
	if err := db.Order("row_id").Find(&storedAfter).Error; err != nil {
		t.Fatal(err)
	}
	var peersAfter []model.Peer
	if err := db.Order("row_id").Find(&peersAfter).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(storedBefore, storedAfter) || !reflect.DeepEqual(peersBefore, peersAfter) {
		t.Fatal("MarkDeletedPeerDevices wrote to the database")
	}

	// Re-registering the device as matched clears the marker on the next read.
	if err := db.Model(&model.Peer{}).Where("id = ?", "gone-only").
		Update("match_state", model.PeerMatchStateMatched).Error; err != nil {
		t.Fatal(err)
	}
	wantDeleted["gone-only"] = false
	if err := svc.MarkDeletedPeerDevices(entries); err != nil {
		t.Fatalf("MarkDeletedPeerDevices after re-registration: %v", err)
	}
	for _, entry := range entries {
		if entry.Deleted != wantDeleted[entry.Id] {
			t.Errorf("entry %s after re-registration Deleted = %v, want %v", entry.Id, entry.Deleted, wantDeleted[entry.Id])
		}
	}

	// A peer lookup error is returned and leaves the entries unmarked.
	probe := []*model.AddressBook{{Id: "gone-only"}, {Id: "matched"}}
	if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
		t.Fatal(err)
	}
	if err := svc.MarkDeletedPeerDevices(probe); err == nil {
		t.Fatal("MarkDeletedPeerDevices succeeded with the peers table missing")
	}
	if probe[0].Deleted || probe[1].Deleted {
		t.Fatal("failed marking left partial Deleted state on entries")
	}
	if err := svc.MarkDeletedPeerDevices(nil); err != nil {
		t.Fatalf("empty page lookup failed after table drop: %v", err)
	}
}
