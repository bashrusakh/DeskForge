package api

import (
	"fmt"
	"net/http"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func tagMutationTable(tx *gorm.DB) string {
	if tx.Statement.Schema != nil {
		return tx.Statement.Schema.Table
	}
	return tx.Statement.Table
}

func armTagOwnerReassignment(t *testing.T, db *gorm.DB, armed *bool, tagID, newOwnerID uint, update bool) {
	t.Helper()
	name := fmt.Sprintf("test:tag_owner_reassigned_%d", tagID)
	callback := func(tx *gorm.DB) {
		if !*armed || tagMutationTable(tx) != "tags" {
			return
		}
		*armed = false
		if err := tx.Exec("UPDATE tags SET user_id = ? WHERE id = ?", newOwnerID, tagID).Error; err != nil {
			_ = tx.AddError(err)
		}
	}
	if update {
		if err := db.Callback().Update().Before("gorm:update").Register(name, callback); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Callback().Update().Remove(name) })
		return
	}
	if err := db.Callback().Delete().Before("gorm:delete").Register(name, callback); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Delete().Remove(name) })
}

func TestTagAddIgnoresNestedCollectionAssociation(t *testing.T) {
	db, user, principal, other, foreignCollection, ownPersonalGUID := newAbScopeFailureFixture(t)
	ownCollection := &model.AddressBookCollection{UserId: user.Id, Name: "own"}
	if err := db.Create(ownCollection).Error; err != nil {
		t.Fatal(err)
	}
	ownCollectionGUID := fmt.Sprintf("%d-%d-%d", user.GroupId, user.Id, ownCollection.Id)

	for _, tc := range []struct {
		name, guid, tagName, body string
		wantColl                  uint
	}{
		{
			name: "plain tag ignores top-level ownership", guid: ownCollectionGUID, tagName: "plain-tag",
			body:     fmt.Sprintf(`{"name":"plain-tag","color":3,"user_id":%d,"collection_id":%d}`, other.Id, foreignCollection.Id),
			wantColl: ownCollection.Id,
		},
		{
			name: "nested association ignored", guid: ownCollectionGUID, tagName: "assoc-tag",
			body:     fmt.Sprintf(`{"name":"assoc-tag","color":7,"collection":{"id":%d,"user_id":%d}}`, foreignCollection.Id, other.Id),
			wantColl: ownCollection.Id,
		},
		{
			name: "personal guid stays zero", guid: ownPersonalGUID, tagName: "personal-assoc-tag",
			body:     fmt.Sprintf(`{"name":"personal-assoc-tag","color":8,"collection":{"id":%d,"user_id":%d}}`, foreignCollection.Id, other.Id),
			wantColl: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := callAbScopeHandler(t, (&Ab{}).TagAdd, http.MethodPost,
				"/api/ab/tag/add/"+tc.guid, tc.guid, tc.body, user, principal)
			if status != http.StatusOK || body != "" {
				t.Fatalf("tag add status=%d body=%q", status, body)
			}
			var stored model.Tag
			if err := db.Where("user_id = ? AND name = ?", user.Id, tc.tagName).First(&stored).Error; err != nil {
				t.Fatal(err)
			}
			if stored.CollectionId != tc.wantColl {
				t.Fatalf("tag collection_id = %d, want %d", stored.CollectionId, tc.wantColl)
			}
		})
	}

	foreignGUID := fmt.Sprintf("%d-%d-%d", other.GroupId, other.Id, foreignCollection.Id)
	status, body := callAbScopeHandler(t, (&Ab{}).TagAdd, http.MethodPost,
		"/api/ab/tag/add/"+foreignGUID, foreignGUID, `{"name":"foreign-tag","color":9}`, user, principal)
	if status != http.StatusBadRequest || body != `{"error":"No access"}` {
		t.Fatalf("foreign tag add status=%d body=%q, want No access", status, body)
	}
	var foreignCount int64
	if err := db.Model(&model.Tag{}).Where("name = ?", "foreign-tag").Count(&foreignCount).Error; err != nil || foreignCount != 0 {
		t.Fatalf("foreign tag count = %d err=%v, want 0", foreignCount, err)
	}
}

func TestAbTagMutationsEnforceOwnerAtWrite(t *testing.T) {
	db, user, principal, other, _, _ := newAbScopeFailureFixture(t)
	collection := &model.AddressBookCollection{UserId: user.Id, Name: "own"}
	if err := db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	guid := fmt.Sprintf("%d-%d-%d", user.GroupId, user.Id, collection.Id)
	renameTag := &model.Tag{UserId: user.Id, CollectionId: collection.Id, Name: "rename-me", Color: 1}
	deleteTag := &model.Tag{UserId: user.Id, CollectionId: collection.Id, Name: "delete-me", Color: 1}
	for _, tag := range []*model.Tag{renameTag, deleteTag} {
		if err := db.Create(tag).Error; err != nil {
			t.Fatal(err)
		}
	}

	renameArmed := false
	armTagOwnerReassignment(t, db, &renameArmed, renameTag.Id, other.Id, true)
	renameArmed = true
	status, body := callAbScopeHandler(t, (&Ab{}).TagRename, http.MethodPut,
		"/api/ab/tag/rename/"+guid, guid, `{"old":"rename-me","new":"hijacked"}`, user, principal)
	if status != http.StatusBadRequest || body != `{"error":"Item not found"}` {
		t.Fatalf("reassigned tag rename status=%d body=%q, want Item not found", status, body)
	}
	if renameArmed {
		t.Fatal("rename interleaving callback did not run")
	}
	var storedRename model.Tag
	if err := db.First(&storedRename, renameTag.Id).Error; err != nil {
		t.Fatal(err)
	}
	if storedRename.UserId != user.Id || storedRename.Name != "rename-me" {
		t.Fatalf("reassigned tag rename mutated tag: %+v", storedRename)
	}

	deleteArmed := false
	armTagOwnerReassignment(t, db, &deleteArmed, deleteTag.Id, other.Id, false)
	deleteArmed = true
	status, body = callAbScopeHandler(t, (&Ab{}).TagDel, http.MethodDelete,
		"/api/ab/tag/"+guid, guid, `["delete-me"]`, user, principal)
	if status != http.StatusBadRequest || body != `{"error":"Item not found"}` {
		t.Fatalf("reassigned tag delete status=%d body=%q, want Item not found", status, body)
	}
	if deleteArmed {
		t.Fatal("delete interleaving callback did not run")
	}
	var storedDelete model.Tag
	if err := db.First(&storedDelete, deleteTag.Id).Error; err != nil {
		t.Fatalf("reassigned tag delete removed/changed tag: %v", err)
	}
	if storedDelete.UserId != user.Id || storedDelete.Name != "delete-me" {
		t.Fatalf("reassigned tag delete mutated tag: %+v", storedDelete)
	}
}
