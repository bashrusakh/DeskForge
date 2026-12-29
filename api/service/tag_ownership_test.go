package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestTagServiceCreateCollectionOwnership(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	ownerA := f.createUser("tag-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("tag-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	collectionA := f.createCollection(ownerA.Id, "Tag Collection A")
	collectionB := f.createCollection(ownerB.Id, "Tag Collection B")
	count := func() int64 {
		t.Helper()
		var total int64
		if err := f.db.Model(&model.Tag{}).Count(&total).Error; err != nil {
			t.Fatal(err)
		}
		return total
	}
	for _, tc := range []struct {
		name string
		tag  *model.Tag
		want error
	}{
		{"matching owner", &model.Tag{UserId: ownerA.Id, CollectionId: collectionA.Id, Name: "own"}, nil},
		{"foreign owner", &model.Tag{UserId: ownerA.Id, CollectionId: collectionB.Id, Name: "foreign"}, ErrTagCollectionOwnerInvalid},
		{"missing collection", &model.Tag{UserId: ownerA.Id, CollectionId: 999999, Name: "missing"}, ErrTagCollectionOwnerInvalid},
		{"zero user", &model.Tag{UserId: 0, CollectionId: collectionA.Id, Name: "zero-user"}, ErrTagCollectionOwnerInvalid},
		{"legacy without collection", &model.Tag{UserId: ownerA.Id, Name: "legacy"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := count()
			err := AllService.TagService.Create(tc.tag)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Create(%+v) = %v", tc.tag, err)
				}
				if got := count(); got != before+1 {
					t.Fatalf("tag count = %d, want %d", got, before+1)
				}
				var stored model.Tag
				if err := f.db.First(&stored, tc.tag.Id).Error; err != nil {
					t.Fatal(err)
				}
				if stored.UserId != tc.tag.UserId || stored.CollectionId != tc.tag.CollectionId {
					t.Fatalf("stored tag = %+v, want user %d collection %d", stored, tc.tag.UserId, tc.tag.CollectionId)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("Create(%+v) error = %v, want %v", tc.tag, err, tc.want)
			}
			if got := count(); got != before {
				t.Fatalf("rejected tag wrote a row: count %d -> %d", before, got)
			}
		})
	}

	t.Run("nil tag and database", func(t *testing.T) {
		if err := AllService.TagService.Create(nil); !errors.Is(err, gorm.ErrInvalidData) {
			t.Fatalf("Create(nil) error = %v, want ErrInvalidData", err)
		}
		oldDB := DB
		DB = nil
		defer func() { DB = oldDB }()
		if err := AllService.TagService.Create(&model.Tag{UserId: ownerA.Id, Name: "no-db"}); err == nil {
			t.Fatal("Create without database succeeded")
		}
	})

	t.Run("database error propagates", func(t *testing.T) {
		dbFixture := newOrgScopeFixture(t, false)
		owner := dbFixture.createUser("tag-db-owner", model.RoleSelfService, dbFixture.orgA.Id, model.OrgRoleMember, dbFixture.groupA.Id)
		if err := dbFixture.db.Migrator().DropTable(&model.AddressBookCollection{}); err != nil {
			t.Fatal(err)
		}
		err := AllService.TagService.Create(&model.Tag{UserId: owner.Id, CollectionId: 42, Name: "db-error"})
		if err == nil || errors.Is(err, ErrTagCollectionOwnerInvalid) {
			t.Fatalf("Create database error = %v, want propagated database error", err)
		}
	})
}

func tagCount(t *testing.T, f *orgScopeFixture) int64 {
	t.Helper()
	var total int64
	if err := f.db.Model(&model.Tag{}).Count(&total).Error; err != nil {
		t.Fatal(err)
	}
	return total
}

func assertTagRow(t *testing.T, f *orgScopeFixture, id uint, name string, color, userId, collectionId uint) {
	t.Helper()
	var stored model.Tag
	if err := f.db.First(&stored, id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Name != name || stored.Color != color || stored.UserId != userId || stored.CollectionId != collectionId {
		t.Fatalf("stored tag = %+v, want name=%q color=%d user=%d collection=%d", stored, name, color, userId, collectionId)
	}
}

func TestTagServiceAssociationCannotOverrideCollection(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	ownerA := f.createUser("assoc-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("assoc-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	collectionA := f.createCollection(ownerA.Id, "Assoc Collection A")
	collectionB := f.createCollection(ownerB.Id, "Assoc Collection B")
	foreign := func() *model.AddressBookCollection {
		return &model.AddressBookCollection{IdModel: model.IdModel{Id: collectionB.Id}, UserId: ownerB.Id}
	}
	for _, tc := range []struct {
		name       string
		tag        *model.Tag
		wantErr    error
		wantCollID uint
	}{
		{"own collection ignores foreign association", &model.Tag{UserId: ownerA.Id, CollectionId: collectionA.Id, Name: "assoc-own", Collection: foreign()}, nil, collectionA.Id},
		{"legacy zero ignores foreign association", &model.Tag{UserId: ownerA.Id, Name: "assoc-legacy", Collection: foreign()}, nil, 0},
		{"foreign collection rejected despite own association", &model.Tag{UserId: ownerA.Id, CollectionId: collectionB.Id, Name: "assoc-rejected", Collection: &model.AddressBookCollection{IdModel: model.IdModel{Id: collectionA.Id}, UserId: ownerA.Id}}, ErrTagCollectionOwnerInvalid, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tagCount(t, f)
			err := AllService.TagService.Create(tc.tag)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Create(%+v) error = %v, want %v", tc.tag, err, tc.wantErr)
				}
				if got := tagCount(t, f); got != before {
					t.Fatalf("rejected association tag wrote a row: %d -> %d", before, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Create(%+v) error = %v", tc.tag, err)
			}
			assertTagRow(t, f, tc.tag.Id, tc.tag.Name, 0, ownerA.Id, tc.wantCollID)
		})
	}
}

func TestTagServiceUpdateOwnershipAndAssociation(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	ownerA := f.createUser("update-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("update-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	collectionA := f.createCollection(ownerA.Id, "Update Collection A")
	collectionB := f.createCollection(ownerB.Id, "Update Collection B")
	seed := func(name string) *model.Tag {
		t.Helper()
		tag := &model.Tag{UserId: ownerA.Id, CollectionId: collectionA.Id, Name: name, Color: 1}
		if err := f.db.Create(tag).Error; err != nil {
			t.Fatal(err)
		}
		return tag
	}

	t.Run("association cannot overwrite collection", func(t *testing.T) {
		tag := seed("assoc-update")
		err := AllService.TagService.Update(&model.Tag{
			IdModel: model.IdModel{Id: tag.Id}, UserId: ownerA.Id, Name: "assoc-renamed", Color: 2,
			CollectionId: collectionA.Id,
			Collection:   &model.AddressBookCollection{IdModel: model.IdModel{Id: collectionB.Id}, UserId: ownerB.Id},
		})
		if err != nil {
			t.Fatalf("Update association error = %v", err)
		}
		assertTagRow(t, f, tag.Id, "assoc-renamed", 2, ownerA.Id, collectionA.Id)
	})

	t.Run("foreign collection rejected without mutation", func(t *testing.T) {
		tag := seed("foreign-update")
		for _, tc := range []struct{ userId, collectionId uint }{
			{ownerA.Id, collectionB.Id},
			{ownerB.Id, collectionA.Id},
		} {
			err := AllService.TagService.Update(&model.Tag{
				IdModel: model.IdModel{Id: tag.Id}, UserId: tc.userId, Name: "hijacked", Color: 3,
				CollectionId: tc.collectionId,
			})
			if !errors.Is(err, ErrTagCollectionOwnerInvalid) {
				t.Fatalf("Update(%d,%d) error = %v, want ErrTagCollectionOwnerInvalid", tc.userId, tc.collectionId, err)
			}
		}
		assertTagRow(t, f, tag.Id, "foreign-update", 1, ownerA.Id, collectionA.Id)
	})

	t.Run("owner and collection move consistent", func(t *testing.T) {
		tag := seed("move-update")
		err := AllService.TagService.Update(&model.Tag{
			IdModel: model.IdModel{Id: tag.Id}, UserId: ownerB.Id, Name: "moved", Color: 4,
			CollectionId: collectionB.Id,
		})
		if err != nil {
			t.Fatalf("Update move error = %v", err)
		}
		assertTagRow(t, f, tag.Id, "moved", 4, ownerB.Id, collectionB.Id)
	})

	t.Run("vanished row reports not found", func(t *testing.T) {
		err := AllService.TagService.Update(&model.Tag{
			IdModel: model.IdModel{Id: 999999}, UserId: ownerA.Id, Name: "missing",
		})
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("Update missing row error = %v, want gorm.ErrRecordNotFound", err)
		}
		err = AllService.TagService.Delete(&model.Tag{IdModel: model.IdModel{Id: 999999}})
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("Delete missing row error = %v, want gorm.ErrRecordNotFound", err)
		}
	})

	t.Run("missing or foreign tag with invalid collection stays not found", func(t *testing.T) {
		owned := seed("classification-owned")
		foreign := &model.Tag{UserId: ownerB.Id, CollectionId: collectionB.Id, Name: "classification-foreign", Color: 1}
		if err := f.db.Create(foreign).Error; err != nil {
			t.Fatal(err)
		}
		for _, collectionID := range []uint{999999, collectionB.Id} {
			if err := AllService.TagService.Update(&model.Tag{
				IdModel: model.IdModel{Id: 999999}, UserId: ownerA.Id, Name: "missing", Color: 2,
				CollectionId: collectionID,
			}); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("Update missing tag collection=%d error = %v, want gorm.ErrRecordNotFound", collectionID, err)
			}
			if err := AllService.TagService.UpdateOwned(&model.Tag{
				IdModel: model.IdModel{Id: 999999}, UserId: ownerA.Id, Name: "missing", Color: 2,
				CollectionId: collectionID,
			}, ownerA.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("UpdateOwned missing tag collection=%d error = %v, want gorm.ErrRecordNotFound", collectionID, err)
			}
			if err := AllService.TagService.UpdateOwned(&model.Tag{
				IdModel: model.IdModel{Id: foreign.Id}, UserId: ownerA.Id, Name: "hijacked", Color: 2,
				CollectionId: collectionID,
			}, ownerA.Id); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("UpdateOwned foreign tag collection=%d error = %v, want gorm.ErrRecordNotFound", collectionID, err)
			}
			if err := AllService.TagService.UpdateOwnedInCollection(&model.Tag{
				IdModel: model.IdModel{Id: owned.Id}, UserId: ownerA.Id, Name: "hijacked", Color: 2,
				CollectionId: collectionID,
			}, ownerA.Id, collectionID); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("UpdateOwnedInCollection out-of-scope tag collection=%d error = %v, want gorm.ErrRecordNotFound", collectionID, err)
			}
		}
		assertTagRow(t, f, owned.Id, "classification-owned", 1, ownerA.Id, collectionA.Id)
		assertTagRow(t, f, foreign.Id, "classification-foreign", 1, ownerB.Id, collectionB.Id)
	})

	t.Run("admin delete removes existing row", func(t *testing.T) {
		tag := seed("delete-update")
		if err := AllService.TagService.Delete(tag); err != nil {
			t.Fatalf("Delete existing row error = %v", err)
		}
		var count int64
		if err := f.db.Model(&model.Tag{}).Where("id = ?", tag.Id).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("deleted tag count = %d err=%v, want 0", count, err)
		}
	})
}
