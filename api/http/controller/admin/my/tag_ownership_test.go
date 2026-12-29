package my

import (
	"fmt"
	"testing"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func newMyTagTest(t *testing.T, enabled bool) (*gorm.DB, *model.User, *model.User) {
	t.Helper()
	db, caller := newMyPeerTest(t)
	if err := db.AutoMigrate(&model.AddressBookCollection{}, &model.Tag{}); err != nil {
		t.Fatal(err)
	}
	service.AllService.TagService = &service.TagService{}
	global.ApiInitValidator()
	if enabled {
		enableMyPeerOrgFlag(t)
	}
	previousLocalizer := global.Localizer
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	t.Cleanup(func() { global.Localizer = previousLocalizer })
	return db, &model.User{IdModel: model.IdModel{Id: caller.Id}, Username: "tag-owner"},
		&model.User{IdModel: model.IdModel{Id: 2}, Username: "tag-other"}
}

func myTagTable(tx *gorm.DB) string {
	if tx.Statement.Schema != nil {
		return tx.Statement.Schema.Table
	}
	return tx.Statement.Table
}

func armMyTagOwnerReassignment(t *testing.T, db *gorm.DB, armed *bool, tagID, newOwnerID uint, update bool) {
	t.Helper()
	name := fmt.Sprintf("test:my_tag_owner_reassigned_%d", tagID)
	callback := func(tx *gorm.DB) {
		if !*armed || myTagTable(tx) != "tags" {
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

func TestMyTagUpdateAndDeleteOwnerPredicateInterleavings(t *testing.T) {
	db, caller, other := newMyTagTest(t, true)
	collection := &model.AddressBookCollection{UserId: caller.Id, Name: "own"}
	if err := db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	updateTag := &model.Tag{UserId: caller.Id, CollectionId: collection.Id, Name: "update-me", Color: 1}
	deleteTag := &model.Tag{UserId: caller.Id, CollectionId: collection.Id, Name: "delete-me", Color: 1}
	for _, tag := range []*model.Tag{updateTag, deleteTag} {
		if err := db.Create(tag).Error; err != nil {
			t.Fatal(err)
		}
	}

	updateArmed := false
	armMyTagOwnerReassignment(t, db, &updateArmed, updateTag.Id, other.Id, true)
	updateArmed = true
	res := callMyListHandler(t, caller, (&Tag{}).Update,
		fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"hijacked","color":9,"collection_id":%d}`,
			updateTag.Id, caller.Id, collection.Id))
	if res.Status != 200 || res.Code != 101 || res.Message != "Item not found" {
		t.Fatalf("reassigned tag update response = %+v, want Item not found", res)
	}
	if updateArmed {
		t.Fatal("update interleaving callback did not run")
	}
	var storedUpdate model.Tag
	if err := db.First(&storedUpdate, updateTag.Id).Error; err != nil {
		t.Fatal(err)
	}
	if storedUpdate.UserId != caller.Id || storedUpdate.Name != "update-me" ||
		storedUpdate.Color != 1 || storedUpdate.CollectionId != collection.Id {
		t.Fatalf("reassigned tag update mutated tag: %+v", storedUpdate)
	}

	deleteArmed := false
	armMyTagOwnerReassignment(t, db, &deleteArmed, deleteTag.Id, other.Id, false)
	deleteArmed = true
	res = callMyListHandler(t, caller, (&Tag{}).Delete, fmt.Sprintf(`{"id":%d}`, deleteTag.Id))
	if res.Status != 200 || res.Code != 101 || res.Message != "Item not found" {
		t.Fatalf("reassigned tag delete response = %+v, want Item not found", res)
	}
	if deleteArmed {
		t.Fatal("delete interleaving callback did not run")
	}
	var storedDelete model.Tag
	if err := db.First(&storedDelete, deleteTag.Id).Error; err != nil {
		t.Fatalf("reassigned tag delete removed tag: %v", err)
	}
	if storedDelete.UserId != caller.Id || storedDelete.Name != "delete-me" {
		t.Fatalf("reassigned tag delete mutated tag: %+v", storedDelete)
	}
}

func TestMyTagUpdateInvalidCollectionPreservesDenialClassification(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			db, caller, other := newMyTagTest(t, enabled)
			foreignColl := &model.AddressBookCollection{UserId: other.Id, Name: "foreign"}
			if err := db.Create(foreignColl).Error; err != nil {
				t.Fatal(err)
			}
			foreignTag := &model.Tag{UserId: other.Id, Name: "foreign-tag", Color: 1}
			if err := db.Create(foreignTag).Error; err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name     string
				id       uint
				collID   uint
				wantFlag bool
			}{
				{"missing tag invalid collection", 999999, 999999, false},
				{"missing tag foreign collection", 999999, foreignColl.Id, false},
				{"foreign tag invalid collection", foreignTag.Id, 999999, true},
				{"foreign tag foreign collection", foreignTag.Id, foreignColl.Id, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					res := callMyListHandler(t, caller, (&Tag{}).Update,
						fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"hijacked","color":9,"collection_id":%d}`,
							tc.id, caller.Id, tc.collID))
					want := "Item not found"
					if !enabled && tc.wantFlag {
						want = "No access"
					}
					if res.Status != 200 || res.Code != 101 || res.Message != want {
						t.Fatalf("tag update response = %+v, want code 101 message %q", res, want)
					}
				})
			}
			var stored model.Tag
			if err := db.First(&stored, foreignTag.Id).Error; err != nil ||
				stored.UserId != other.Id || stored.Name != "foreign-tag" || stored.Color != 1 {
				t.Fatalf("foreign tag changed: %+v err=%v", stored, err)
			}
		})
	}
}

func TestMyTagValidMutationsAndLegacyDenials(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			db, caller, _ := newMyTagTest(t, enabled)
			collection := &model.AddressBookCollection{UserId: caller.Id, Name: "own"}
			if err := db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
			tag := &model.Tag{UserId: caller.Id, CollectionId: collection.Id, Name: "editable", Color: 1}
			if err := db.Create(tag).Error; err != nil {
				t.Fatal(err)
			}

			res := callMyListHandler(t, caller, (&Tag{}).Update,
				fmt.Sprintf(`{"id":%d,"user_id":%d,"name":"updated","color":5,"collection_id":%d}`,
					tag.Id, caller.Id, collection.Id))
			if res.Code != 0 || res.Message != "success" {
				t.Fatalf("valid update response = %+v", res)
			}
			var stored model.Tag
			if err := db.First(&stored, tag.Id).Error; err != nil {
				t.Fatal(err)
			}
			if stored.Name != "updated" || stored.Color != 5 || stored.CollectionId != collection.Id || stored.UserId != caller.Id {
				t.Fatalf("valid update stored = %+v", stored)
			}
			deleteRes := callMyListHandler(t, caller, (&Tag{}).Delete, fmt.Sprintf(`{"id":%d}`, tag.Id))
			if deleteRes.Code != 0 || deleteRes.Message != "success" {
				t.Fatalf("valid delete response = %+v", deleteRes)
			}
			var count int64
			if err := db.Model(&model.Tag{}).Where("id = ?", tag.Id).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("valid delete count = %d err=%v, want 0", count, err)
			}
		})
	}
}
