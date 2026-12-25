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
