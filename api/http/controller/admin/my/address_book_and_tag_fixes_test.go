package my

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestMyAddressBookCreateMapsCollectionOwnerRejection(t *testing.T) {
	f := newMyAddressBookFixture(t, true)
	collection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "my-race"}
	if err := f.db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	armed := true
	const callbackName = "test:my_ab_collection_removed_after_precheck"
	if err := f.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if !armed || myABTable(tx) != "address_book_collections" || len(tx.Statement.Vars) == 0 || fmt.Sprint(tx.Statement.Vars[0]) != fmt.Sprint(collection.Id) {
			return
		}
		armed = false
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context, "DELETE FROM address_book_collections WHERE id = ?", collection.Id); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	res := callMyListHandler(t, f.caller, (&AddressBook{}).Create, fmt.Sprintf(`{"id":"my-race-create","collection_id":%d}`, collection.Id))
	if armed || res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
		t.Fatalf("my collection owner rejection = %+v (armed=%v), want Params error", res, armed)
	}
	var rows int64
	if err := f.db.Model(&model.AddressBook{}).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatalf("my collection owner rejection rows = %d err=%v, want 0", rows, err)
	}
}

func TestMyAddressBookUpdateMapsDuplicateIdentityToItemExists(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			rowA := &model.AddressBook{Id: "my-dup-a", UserId: f.caller.Id, Alias: "before-a"}
			rowB := &model.AddressBook{Id: "my-dup-b", UserId: f.caller.Id, Alias: "before-b"}
			for _, row := range []*model.AddressBook{rowA, rowB} {
				if err := f.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			res := callMyListHandler(t, f.caller, (&AddressBook{}).Update,
				fmt.Sprintf(`{"row_id":%d,"id":"my-dup-b","user_id":%d,"alias":"conflict"}`,
					rowA.RowId, f.caller.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item exists" {
				t.Fatalf("my duplicate identity update = %+v, want Item exists", res)
			}
			var storedA model.AddressBook
			if err := f.db.First(&storedA, rowA.RowId).Error; err != nil ||
				storedA.Id != "my-dup-a" || storedA.Alias != "before-a" {
				t.Fatalf("my conflicting row changed = %+v err=%v", storedA, err)
			}
		})
	}
}

func TestMyBatchCreateFromPeersIsAtomicAndMapsErrors(t *testing.T) {
	newFixture := func(t *testing.T) (*gorm.DB, *model.User, *model.Peer, *model.Peer) {
		t.Helper()
		db, caller := newMyBatchCreatePeersTest(t)
		enableMyPeerOrgFlag(t)
		peer1 := &model.Peer{
			Id: "my-batch-peer-1", UserId: caller.Id, MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified,
		}
		peer2 := &model.Peer{
			Id: "my-batch-peer-2", UserId: caller.Id, MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified,
		}
		for _, peer := range []*model.Peer{peer1, peer2} {
			if err := db.Create(peer).Error; err != nil {
				t.Fatal(err)
			}
		}
		return db, caller, peer1, peer2
	}

	t.Run("success creates all candidates", func(t *testing.T) {
		db, caller, peer1, peer2 := newFixture(t)
		body, err := json.Marshal(map[string]any{"peer_ids": []uint{peer1.RowId, peer2.RowId}})
		if err != nil {
			t.Fatal(err)
		}
		status, code := callMyBatchCreateFromPeers(t, caller, string(body))
		if status != http.StatusOK || code != 0 {
			t.Fatalf("flag-on my batch status=%d code=%d, want 200/0", status, code)
		}
		var count int64
		if err := db.Model(&model.AddressBook{}).Where("user_id = ?", caller.Id).Count(&count).Error; err != nil || count != 2 {
			t.Fatalf("flag-on my batch rows=%d err=%v, want 2", count, err)
		}
	})

	t.Run("later failure rolls back whole batch", func(t *testing.T) {
		db, caller, peer1, peer2 := newFixture(t)
		armed, creates := true, 0
		const callbackName = "test:my_batch_peers_rollback"
		if err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if !armed || myABTable(tx) != "address_books" {
				return
			}
			creates++
			if creates == 2 {
				armed = false
				_ = tx.AddError(errors.New("injected second my peer batch failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })
		body, err := json.Marshal(map[string]any{"peer_ids": []uint{peer1.RowId, peer2.RowId}})
		if err != nil {
			t.Fatal(err)
		}
		status, code := callMyBatchCreateFromPeers(t, caller, string(body))
		if armed || creates != 2 || status != http.StatusServiceUnavailable || code != http.StatusServiceUnavailable {
			t.Fatalf("my rollback batch creates=%d armed=%v status=%d code=%d, want bounded 503",
				creates, armed, status, code)
		}
		var count int64
		if err := db.Model(&model.AddressBook{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("failed my peer batch committed %d rows, want 0", count)
		}
	})

	t.Run("duplicate conflict maps to item exists", func(t *testing.T) {
		db, caller, peer1, _ := newFixture(t)
		const callbackName = "test:my_batch_peers_duplicate"
		if err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if myABTable(tx) == "address_books" {
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })
		body, err := json.Marshal(map[string]any{"peer_ids": []uint{peer1.RowId}})
		if err != nil {
			t.Fatal(err)
		}
		status, code := callMyBatchCreateFromPeers(t, caller, string(body))
		if status != http.StatusOK || code != 101 {
			t.Fatalf("my duplicate peer batch status=%d code=%d, want 200/101", status, code)
		}
	})
}

func TestMyTagCreateRejectsExplicitID(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			db, caller, _ := newMyTagTest(t, enabled)
			existing := &model.Tag{UserId: caller.Id, Name: "existing-tag", Color: 1}
			if err := db.Create(existing).Error; err != nil {
				t.Fatal(err)
			}
			var before int64
			if err := db.Model(&model.Tag{}).Count(&before).Error; err != nil {
				t.Fatal(err)
			}
			for _, id := range []uint{existing.Id, existing.Id + 500} {
				res := callMyListHandler(t, caller, (&Tag{}).Create,
					fmt.Sprintf(`{"id":%d,"name":"explicit-tag","color":1}`, id))
				if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
					t.Fatalf("my tag explicit id %d = %+v, want Params error", id, res)
				}
			}
			var after int64
			if err := db.Model(&model.Tag{}).Count(&after).Error; err != nil || after != before {
				t.Fatalf("my explicit-id tag create wrote rows: %d -> %d err=%v", before, after, err)
			}
		})
	}
}

func TestMyTagFlagOffLookupFailurePreservesOriginalError(t *testing.T) {
	db, caller, _ := newMyTagTest(t, false)
	tag := &model.Tag{UserId: caller.Id, Name: "error-mask", Color: 1}
	if err := db.Create(tag).Error; err != nil {
		t.Fatal(err)
	}
	armed := false
	lookupFailing := false
	const (
		updateName = "test:my_tag_error_mask_update"
		queryName  = "test:my_tag_error_mask_query"
	)
	if err := db.Callback().Update().Before("gorm:update").Register(updateName, func(tx *gorm.DB) {
		if !armed || myTagTable(tx) != "tags" {
			return
		}
		armed = false
		lookupFailing = true
		_ = tx.AddError(errors.New("injected update failure"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Query().Before("gorm:query").Register(queryName, func(tx *gorm.DB) {
		if lookupFailing && myTagTable(tx) == "tags" {
			_ = tx.AddError(errors.New("injected lookup failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Update().Remove(updateName)
		_ = db.Callback().Query().Remove(queryName)
	})

	armed = true
	res := callMyListHandler(t, caller, (&Tag{}).Update,
		fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"changed","color":2}`, tag.Id, caller.Id))
	if armed || !lookupFailing {
		t.Fatalf("tag error-mask callbacks armed=%v lookupFailing=%v", armed, lookupFailing)
	}
	if res.Status != http.StatusOK || res.Code != 101 ||
		!strings.Contains(res.Message, "Operation failed") ||
		!strings.Contains(res.Message, "injected update failure") ||
		strings.Contains(res.Message, "Item not found") {
		t.Fatalf("flag-off lookup failure response = %+v, want original operation failure", res)
	}
}
