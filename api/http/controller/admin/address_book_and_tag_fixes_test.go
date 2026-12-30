package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestAdminAddressBookCreateMapsCollectionOwnerRejection(t *testing.T) {
	f := newAdminAddressBookFixture(t, true)
	armed := true
	const callbackName = "test:admin_ab_collection_removed_after_precheck"
	adminNoErr(t, f.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if !armed || adminABTable(tx) != "address_book_collections" || len(tx.Statement.Vars) == 0 || fmt.Sprint(tx.Statement.Vars[0]) != fmt.Sprint(f.collection.Id) {
			return
		}
		armed = false
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context, "DELETE FROM address_book_collections WHERE id = ?", f.collection.Id); err != nil {
			_ = tx.AddError(err)
		}
	}), "register collection removal")
	res := callAdminAB(t, (&AddressBook{}).Create, "/admin/address_book/create",
		fmt.Sprintf(`{"id":"admin-race-create","user_id":%d,"collection_id":%d}`, f.owner.Id, f.collection.Id))
	adminRequire(t, !armed && res.Status == http.StatusOK && res.Code == 101 && res.Message == "Params error", "collection owner rejection = %+v (armed=%v), want Params error", res, armed)
	var rows int64
	adminNoErr(t, f.db.Model(&model.AddressBook{}).Count(&rows).Error, "count address books")
	adminRequire(t, rows == 0, "collection owner rejection persisted %d rows, want 0", rows)
}

func TestAdminAddressBookUpdatePreservesOwnerAndUsesEffectiveOwner(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			row := &model.AddressBook{Id: "owner-row", UserId: f.owner.Id, Alias: "before"}
			if err := f.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			res := callAdminAB(t, (&AddressBook{}).Update, "/admin/address_book/update",
				fmt.Sprintf(`{"row_id":%d,"id":"owner-row","alias":"updated"}`, row.RowId))
			if res.Status != http.StatusOK || res.Code != 0 {
				t.Fatalf("admin update omitting user_id = %+v, want success", res)
			}
			var stored model.AddressBook
			if err := f.db.First(&stored, row.RowId).Error; err != nil ||
				stored.UserId != f.owner.Id || stored.Alias != "updated" {
				t.Fatalf("admin updated row = %+v err=%v, want owner %d", stored, err, f.owner.Id)
			}
			del := callAdminAB(t, (&AddressBook{}).Delete, "/admin/address_book/delete",
				fmt.Sprintf(`{"row_id":%d}`, row.RowId))
			if del.Status != http.StatusOK || del.Code != 0 {
				t.Fatalf("delete after omitted-user_id update = %+v, want success", del)
			}

			collectionRow := &model.AddressBook{Id: "owner-collection-row", UserId: f.owner.Id}
			if err := f.db.Create(collectionRow).Error; err != nil {
				t.Fatal(err)
			}
			res = callAdminAB(t, (&AddressBook{}).Update, "/admin/address_book/update",
				fmt.Sprintf(`{"row_id":%d,"id":"owner-collection-row","collection_id":%d}`,
					collectionRow.RowId, f.collection.Id))
			if res.Status != http.StatusOK || res.Code != 0 {
				t.Fatalf("admin update omitted user_id with own collection = %+v, want success", res)
			}
			var storedCollection model.AddressBook
			if err := f.db.First(&storedCollection, collectionRow.RowId).Error; err != nil ||
				storedCollection.UserId != f.owner.Id || storedCollection.CollectionId != f.collection.Id {
				t.Fatalf("collection update row = %+v err=%v", storedCollection, err)
			}
		})
	}
}

func TestAdminAddressBookUpdateMapsDuplicateIdentityToItemExists(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			rowA := &model.AddressBook{Id: "dup-peer-a", UserId: f.owner.Id, Alias: "before-a"}
			rowB := &model.AddressBook{Id: "dup-peer-b", UserId: f.owner.Id, Alias: "before-b"}
			for _, row := range []*model.AddressBook{rowA, rowB} {
				if err := f.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			res := callAdminAB(t, (&AddressBook{}).Update, "/admin/address_book/update",
				fmt.Sprintf(`{"row_id":%d,"id":"dup-peer-b","user_id":%d,"alias":"conflict"}`,
					rowA.RowId, f.owner.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item exists" {
				t.Fatalf("duplicate identity update = %+v, want Item exists", res)
			}
			var storedA, storedB model.AddressBook
			if err := f.db.First(&storedA, rowA.RowId).Error; err != nil ||
				storedA.Id != "dup-peer-a" || storedA.Alias != "before-a" {
				t.Fatalf("conflicting row changed = %+v err=%v", storedA, err)
			}
			if err := f.db.First(&storedB, rowB.RowId).Error; err != nil ||
				storedB.Id != "dup-peer-b" || storedB.Alias != "before-b" {
				t.Fatalf("existing target row changed = %+v err=%v", storedB, err)
			}
		})
	}
}

func TestAdminBatchCreateDedupesSingleOwnerBeforeClearingFields(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			res := callAdminAB(t, (&AddressBook{}).BatchCreate, "/admin/address_book/batchCreate",
				fmt.Sprintf(`{"id":"dup-owner-peer","user_ids":[%d,%d],"tags":["keep"],"collection_id":%d}`,
					f.owner.Id, f.owner.Id, f.collection.Id))
			if res.Status != http.StatusOK || res.Code != 0 {
				t.Fatalf("duplicate single-owner batch = %+v", res)
			}
			var data struct {
				Created int `json:"created"`
				Skipped int `json:"skipped"`
				Failed  int `json:"failed"`
			}
			if err := json.Unmarshal(res.Data, &data); err != nil ||
				data.Created != 1 || data.Skipped != 0 || data.Failed != 0 {
				t.Fatalf("duplicate single-owner counts = %+v err=%v, want 1/0/0", data, err)
			}
			var stored model.AddressBook
			if err := f.db.Where("user_id = ? AND id = ?", f.owner.Id, "dup-owner-peer").
				First(&stored).Error; err != nil {
				t.Fatal(err)
			}
			if stored.CollectionId != f.collection.Id || string(stored.Tags) != `["keep"]` {
				t.Fatalf("duplicate single-owner row collection=%d tags=%s, want %d and [\"keep\"]",
					stored.CollectionId, stored.Tags, f.collection.Id)
			}
		})
	}

	t.Run("batch limit still uses original request size", func(t *testing.T) {
		f := newAdminAddressBookFixture(t, true)
		ids := make([]uint, 1001)
		for i := range ids {
			ids[i] = f.owner.Id
		}
		body, err := json.Marshal(map[string]any{"id": "too-many-ids", "user_ids": ids})
		if err != nil {
			t.Fatal(err)
		}
		res := callAdminAB(t, (&AddressBook{}).BatchCreate, "/admin/address_book/batchCreate", string(body))
		if res.Status != http.StatusOK || res.Code != 101 || !strings.Contains(res.Message, "maximum 1000") {
			t.Fatalf("over-limit duplicate batch = %+v, want maximum rejection", res)
		}
	})
}

func TestAdminBatchCreateFromPeersIsAtomicAndMapsErrors(t *testing.T) {
	newFixture := func(t *testing.T) (*adminAddressBookFixture, *model.Peer, *model.Peer) {
		t.Helper()
		f := newAdminAddressBookFixture(t, true)
		if err := f.db.AutoMigrate(&model.Peer{}); err != nil {
			t.Fatal(err)
		}
		service.AllService.PeerService = &service.PeerService{}
		peer1 := &model.Peer{Id: "batch-peer-1", UserId: f.owner.Id}
		peer2 := &model.Peer{Id: "batch-peer-2", UserId: f.owner.Id}
		for _, peer := range []*model.Peer{peer1, peer2} {
			if err := f.db.Create(peer).Error; err != nil {
				t.Fatal(err)
			}
		}
		return f, peer1, peer2
	}

	t.Run("success preserves counts and skip", func(t *testing.T) {
		f, peer1, peer2 := newFixture(t)
		if err := f.db.Create(&model.AddressBook{Id: peer1.Id, UserId: f.owner.Id}).Error; err != nil {
			t.Fatal(err)
		}
		res := callAdminAB(t, (&AddressBook{}).BatchCreateFromPeers, "/admin/address_book/batchCreateFromPeers",
			fmt.Sprintf(`{"user_id":%d,"peer_ids":[%d,%d]}`, f.owner.Id, peer1.RowId, peer2.RowId))
		if res.Status != http.StatusOK || res.Code != 0 {
			t.Fatalf("batch from peers = %+v", res)
		}
		var data struct {
			Created int `json:"created"`
			Skipped int `json:"skipped"`
			Failed  int `json:"failed"`
		}
		if err := json.Unmarshal(res.Data, &data); err != nil ||
			data.Created != 1 || data.Skipped != 1 || data.Failed != 0 {
			t.Fatalf("batch from peers counts = %+v err=%v, want 1/1/0", data, err)
		}
	})

	t.Run("later failure rolls back whole batch", func(t *testing.T) {
		f, peer1, peer2 := newFixture(t)
		armed, creates := true, 0
		const callbackName = "test:admin_batch_peers_rollback"
		if err := f.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if !armed || adminABTable(tx) != "address_books" {
				return
			}
			creates++
			if creates == 2 {
				armed = false
				_ = tx.AddError(errors.New("injected second peer batch failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.db.Callback().Create().Remove(callbackName) })
		res := callAdminAB(t, (&AddressBook{}).BatchCreateFromPeers, "/admin/address_book/batchCreateFromPeers",
			fmt.Sprintf(`{"user_id":%d,"peer_ids":[%d,%d]}`, f.owner.Id, peer1.RowId, peer2.RowId))
		if armed || creates != 2 || res.Status != http.StatusServiceUnavailable ||
			res.Code != http.StatusServiceUnavailable || res.Message != "AuthDatabaseUnavailable" {
			t.Fatalf("rollback batch creates=%d armed=%v response=%+v, want bounded 503", creates, armed, res)
		}
		var count int64
		if err := f.db.Model(&model.AddressBook{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("failed peer batch committed %d rows, want 0", count)
		}
	})

	t.Run("duplicate conflict maps to item exists", func(t *testing.T) {
		f, peer1, _ := newFixture(t)
		const callbackName = "test:admin_batch_peers_duplicate"
		if err := f.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if adminABTable(tx) == "address_books" {
				_ = tx.AddError(gorm.ErrDuplicatedKey)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.db.Callback().Create().Remove(callbackName) })
		res := callAdminAB(t, (&AddressBook{}).BatchCreateFromPeers, "/admin/address_book/batchCreateFromPeers",
			fmt.Sprintf(`{"user_id":%d,"peer_ids":[%d]}`, f.owner.Id, peer1.RowId))
		if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item exists" {
			t.Fatalf("duplicate peer batch = %+v, want Item exists", res)
		}
		var count int64
		if err := f.db.Model(&model.AddressBook{}).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("duplicate peer batch rows = %d err=%v, want 0", count, err)
		}
	})
}

func TestAdminTagCreateRejectsExplicitID(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			service.AllService.TagService = &service.TagService{}
			existing := &model.Tag{UserId: f.owner.Id, Name: "existing-tag", Color: 1}
			if err := f.db.Create(existing).Error; err != nil {
				t.Fatal(err)
			}
			var before int64
			if err := f.db.Model(&model.Tag{}).Count(&before).Error; err != nil {
				t.Fatal(err)
			}
			for _, id := range []uint{existing.Id, existing.Id + 500} {
				res := callAdminAB(t, (&Tag{}).Create, "/admin/tag/create",
					fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"explicit-tag","color":1}`,
						id, f.owner.Id))
				if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
					t.Fatalf("admin tag explicit id %d = %+v, want Params error", id, res)
				}
			}
			var after int64
			if err := f.db.Model(&model.Tag{}).Count(&after).Error; err != nil || after != before {
				t.Fatalf("explicit-id tag create wrote rows: %d -> %d err=%v", before, after, err)
			}
		})
	}
}
