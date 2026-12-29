package api

import (
	"net/http"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestPeerDelRejectsCollectionMoveAfterLookup(t *testing.T) {
	db, user, principal, _, otherCollection, ownGuid := newAbScopeFailureFixture(t)
	row := &model.AddressBook{Id: "peer-move", UserId: user.Id}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	armed := false
	const callbackName = "test:ab_peer_del_collection_move"
	if err := db.Callback().Delete().Before("gorm:delete").Register(callbackName, func(tx *gorm.DB) {
		if !armed || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "address_books" {
			return
		}
		armed = false
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"UPDATE address_books SET collection_id = ? WHERE row_id = ?", otherCollection.Id, row.RowId); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Delete().Remove(callbackName) })

	armed = true
	status, body := callAbScopeHandler(t, (&Ab{}).PeerDel, http.MethodDelete,
		"/api/ab/peer/"+ownGuid, ownGuid, `["peer-move"]`, user, principal)
	if armed {
		t.Fatal("collection move callback did not run")
	}
	if status != http.StatusBadRequest || body != `{"error":"Item not found"}` {
		t.Fatalf("collection-moved delete status=%d body=%q, want Item not found", status, body)
	}
	var stored model.AddressBook
	if err := db.First(&stored, row.RowId).Error; err != nil || stored.CollectionId != 0 || stored.UserId != user.Id {
		t.Fatalf("row after rejected delete = %+v err=%v", stored, err)
	}
}

func TestPeerDelRejectsDeviceRenameAfterLookup(t *testing.T) {
	db, user, principal, _, _, ownGuid := newAbScopeFailureFixture(t)
	row := &model.AddressBook{Id: "peer-rename", UserId: user.Id}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	armed := true
	const callbackName = "test:ab_peer_del_device_rename"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if !armed || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "address_books" {
			return
		}
		armed = false
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"UPDATE address_books SET id = ? WHERE row_id = ?", "peer-renamed", row.RowId); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	status, body := callAbScopeHandler(t, (&Ab{}).PeerDel, http.MethodDelete,
		"/api/ab/peer/"+ownGuid, ownGuid, `["peer-rename"]`, user, principal)
	if armed {
		t.Fatal("device rename callback did not run")
	}
	if status != http.StatusBadRequest || body != `{"error":"Item not found"}` {
		t.Fatalf("renamed delete status=%d body=%q, want Item not found", status, body)
	}
	var stored model.AddressBook
	if err := db.First(&stored, row.RowId).Error; err != nil || stored.Id != "peer-renamed" || stored.UserId != user.Id {
		t.Fatalf("renamed row retained = %+v err=%v", stored, err)
	}
}

func TestPeerUpdateMapsVanishedRowToNotFound(t *testing.T) {
	db, user, principal, _, _, ownGuid := newAbScopeFailureFixture(t)
	row := &model.AddressBook{Id: "peer-vanish", UserId: user.Id}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	armed := false
	const callbackName = "test:ab_peer_update_row_vanish"
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if !armed || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "address_books" {
			return
		}
		armed = false
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"DELETE FROM address_books WHERE row_id = ?", row.RowId); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

	armed = true
	status, body := callAbScopeHandler(t, (&Ab{}).PeerUpdate, http.MethodPut,
		"/api/ab/peer/update/"+ownGuid, ownGuid, `{"id":"peer-vanish","alias":"changed"}`, user, principal)
	if armed {
		t.Fatal("row vanish callback did not run")
	}
	if status != http.StatusBadRequest || body != `{"error":"Item not found"}` {
		t.Fatalf("vanished update status=%d body=%q, want Item not found", status, body)
	}
}
