package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func adminAssertAddressBookCount(t *testing.T, f *adminAddressBookFixture, want int64) {
	t.Helper()
	var rows int64
	if err := f.db.Model(&model.AddressBook{}).Count(&rows).Error; err != nil || rows != want {
		t.Fatalf("address book rows = %d err=%v, want %d", rows, err, want)
	}
}

func TestAdminAddressBookCreateMapsRemovedOwner(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			ownerID := f.owner.Id
			if err := f.db.Delete(f.owner).Error; err != nil {
				t.Fatal(err)
			}
			res := callAdminAB(t, (&AddressBook{}).Create, "/admin/address_book/create",
				fmt.Sprintf(`{"id":"removed-owner","user_id":%d}`, ownerID))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" {
				t.Fatalf("removed owner create = %+v, want bounded Item not found", res)
			}
			adminAssertAddressBookCount(t, f, 0)
		})
	}
}

func TestAdminAddressBookCreateMapsInvalidData(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			const callbackName = "test:admin_ab_create_invalid_data"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if adminABTable(tx) == "users" {
					_ = tx.AddError(gorm.ErrInvalidData)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })
			res := callAdminAB(t, (&AddressBook{}).Create, "/admin/address_book/create",
				fmt.Sprintf(`{"id":"invalid-data","user_id":%d}`, f.owner.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
				t.Fatalf("invalid data create = %+v, want bounded Params error", res)
			}
			adminAssertAddressBookCount(t, f, 0)
		})
	}
}

func TestAdminAddressBookFlagOnBatchCreateMapsRemovedOwner(t *testing.T) {
	f := newAdminAddressBookFixture(t, true)
	ownerID := f.owner.Id
	if err := f.db.Delete(f.owner).Error; err != nil {
		t.Fatal(err)
	}
	res := callAdminAB(t, (&AddressBook{}).BatchCreate, "/admin/address_book/batchCreate",
		fmt.Sprintf(`{"id":"removed-owner","user_ids":[%d]}`, ownerID))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" {
		t.Fatalf("removed owner batch create = %+v, want bounded Item not found", res)
	}
	adminAssertAddressBookCount(t, f, 0)
}

func TestAdminAddressBookFlagOffBatchCreateKeepsRemovedOwnerRowFailure(t *testing.T) {
	f := newAdminAddressBookFixture(t, false)
	ownerID := f.owner.Id
	if err := f.db.Delete(f.owner).Error; err != nil {
		t.Fatal(err)
	}
	res := callAdminAB(t, (&AddressBook{}).BatchCreate, "/admin/address_book/batchCreate",
		fmt.Sprintf(`{"id":"removed-owner-legacy","user_ids":[%d]}`, ownerID))
	if res.Status != http.StatusOK || res.Code != 0 {
		t.Fatalf("flag-off removed owner batch = %+v, want success counts", res)
	}
	var data struct {
		Created int `json:"created"`
		Skipped int `json:"skipped"`
		Failed  int `json:"failed"`
	}
	if err := json.Unmarshal(res.Data, &data); err != nil ||
		data.Created != 0 || data.Skipped != 0 || data.Failed != 1 {
		t.Fatalf("flag-off removed owner batch counts = %+v err=%v, want 0/0/1", data, err)
	}
	adminAssertAddressBookCount(t, f, 0)
}

func TestAdminAddressBookFlagOnBatchCreateFromPeersMapsRemovedOwner(t *testing.T) {
	f := newAdminAddressBookFixture(t, true)
	if err := f.db.AutoMigrate(&model.Peer{}); err != nil {
		t.Fatal(err)
	}
	service.AllService.PeerService = &service.PeerService{}
	peer := &model.Peer{Id: "removed-owner-peer", UserId: f.owner.Id}
	if err := f.db.Create(peer).Error; err != nil {
		t.Fatal(err)
	}
	ownerID := f.owner.Id
	if err := f.db.Delete(f.owner).Error; err != nil {
		t.Fatal(err)
	}
	res := callAdminAB(t, (&AddressBook{}).BatchCreateFromPeers, "/admin/address_book/batchCreateFromPeers",
		fmt.Sprintf(`{"user_id":%d,"peer_ids":[%d]}`, ownerID, peer.RowId))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" {
		t.Fatalf("removed owner peer batch = %+v, want bounded Item not found", res)
	}
	adminAssertAddressBookCount(t, f, 0)
}
