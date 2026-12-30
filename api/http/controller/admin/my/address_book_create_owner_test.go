package my

import (
	"fmt"
	"net/http"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func myAssertAddressBookCount(t *testing.T, f *myAddressBookFixture, want int64) {
	t.Helper()
	var rows int64
	if err := f.db.Model(&model.AddressBook{}).Count(&rows).Error; err != nil || rows != want {
		t.Fatalf("address book rows = %d err=%v, want %d", rows, err, want)
	}
}

func TestMyAddressBookCreateMapsRemovedOwner(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			if err := f.db.Delete(f.caller).Error; err != nil {
				t.Fatal(err)
			}
			res := callMyListHandler(t, f.caller, (&AddressBook{}).Create, `{"id":"removed-owner"}`)
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" {
				t.Fatalf("removed owner create = %+v, want bounded Item not found", res)
			}
			myAssertAddressBookCount(t, f, 0)
		})
	}
}

func TestMyAddressBookCreateMapsInvalidData(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			const callbackName = "test:my_ab_create_invalid_data"
			if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if myABTable(tx) == "users" {
					_ = tx.AddError(gorm.ErrInvalidData)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })
			res := callMyListHandler(t, f.caller, (&AddressBook{}).Create, `{"id":"invalid-data"}`)
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
				t.Fatalf("invalid data create = %+v, want bounded Params error", res)
			}
			myAssertAddressBookCount(t, f, 0)
		})
	}
}

func TestMyAddressBookBatchCreateFromPeersMapsRemovedOwner(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		flagName := "flag_off"
		if enabled {
			flagName = "flag_on"
		}
		t.Run(flagName, func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			if err := f.db.AutoMigrate(&model.Peer{}); err != nil {
				t.Fatal(err)
			}
			service.AllService.PeerService = &service.PeerService{}
			peer := &model.Peer{
				Id: "removed-owner-peer", UserId: f.caller.Id,
				MatchState:      model.PeerMatchStateMatched,
				AssignmentState: model.PeerAssignmentStateVerified,
			}
			if err := f.db.Create(peer).Error; err != nil {
				t.Fatal(err)
			}
			if err := f.db.Delete(f.caller).Error; err != nil {
				t.Fatal(err)
			}
			res := callMyListHandler(t, f.caller, (&AddressBook{}).BatchCreateFromPeers,
				fmt.Sprintf(`{"peer_ids":[%d]}`, peer.RowId))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" {
				t.Fatalf("removed owner peer batch = %+v, want bounded Item not found", res)
			}
			myAssertAddressBookCount(t, f, 0)
		})
	}
}
