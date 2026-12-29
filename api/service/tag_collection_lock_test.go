package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newTagLockFixture(t *testing.T, enabled bool) (*orgScopeFixture, *model.User, *model.AddressBookCollection) {
	t.Helper()
	f := newOrgScopeFixture(t, enabled)
	owner := f.createUser("tag-lock-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	collection := f.createCollection(owner.Id, "tag-lock-collection")
	return f, owner, collection
}

func TestTagWritesLockCollectionBeforeTagMutation(t *testing.T) {
	f, owner, collection := newTagLockFixture(t, false)
	svc := AllService.TagService

	var (
		recording             bool
		seq                   int
		collectionQueries     int
		lockedCollectionQuery int
		firstCollectionLock   int
		firstTagEvent         int
	)
	reset := func() {
		recording = true
		seq, collectionQueries, lockedCollectionQuery = 0, 0, 0
		firstCollectionLock, firstTagEvent = 0, 0
	}
	const (
		queryCallback  = "test:tag_write_lock_query"
		createCallback = "test:tag_write_lock_create"
		updateCallback = "test:tag_write_lock_update"
	)
	if err := f.db.Callback().Query().Before("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		if !recording {
			return
		}
		switch lockTestTable(tx) {
		case "address_book_collections":
			seq++
			collectionQueries++
			if lockTestLocksUpdate(tx) {
				lockedCollectionQuery++
				if firstCollectionLock == 0 {
					firstCollectionLock = seq
				}
			}
		case "tags":
			// The non-locking classification precheck may run before the
			// collection lock; only locked tag reads and tag writes must follow it.
			if !lockTestLocksUpdate(tx) {
				return
			}
			seq++
			if firstTagEvent == 0 {
				firstTagEvent = seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
		if recording && lockTestTable(tx) == "tags" {
			seq++
			if firstTagEvent == 0 {
				firstTagEvent = seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
		if recording && lockTestTable(tx) == "tags" {
			seq++
			if firstTagEvent == 0 {
				firstTagEvent = seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = f.db.Callback().Query().Remove(queryCallback)
		_ = f.db.Callback().Create().Remove(createCallback)
		_ = f.db.Callback().Update().Remove(updateCallback)
	})

	assertLockedFirst := func(t *testing.T, label string) {
		t.Helper()
		if collectionQueries == 0 || lockedCollectionQuery != collectionQueries || firstCollectionLock == 0 {
			t.Fatalf("%s collection queries=%d locked=%d firstLock=%d, want all locked",
				label, collectionQueries, lockedCollectionQuery, firstCollectionLock)
		}
		if firstTagEvent == 0 || firstTagEvent <= firstCollectionLock {
			t.Fatalf("%s first tag event seq=%d collection lock seq=%d, want collection lock first",
				label, firstTagEvent, firstCollectionLock)
		}
	}

	t.Run("create", func(t *testing.T) {
		reset()
		tag := &model.Tag{UserId: owner.Id, CollectionId: collection.Id, Name: "create-lock", Color: 1}
		err := svc.Create(tag)
		recording = false
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		assertLockedFirst(t, "create")
	})

	seed := func(name string) *model.Tag {
		t.Helper()
		tag := &model.Tag{UserId: owner.Id, CollectionId: collection.Id, Name: name, Color: 1}
		if err := f.db.Create(tag).Error; err != nil {
			t.Fatal(err)
		}
		return tag
	}

	t.Run("admin update", func(t *testing.T) {
		tag := seed("admin-update-lock")
		reset()
		err := svc.Update(&model.Tag{
			IdModel: model.IdModel{Id: tag.Id}, UserId: owner.Id, CollectionId: collection.Id,
			Name: "admin-updated", Color: 2,
		})
		recording = false
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		assertLockedFirst(t, "admin update")
	})

	t.Run("owned update", func(t *testing.T) {
		tag := seed("owned-update-lock")
		reset()
		err := svc.UpdateOwned(&model.Tag{
			IdModel: model.IdModel{Id: tag.Id}, UserId: owner.Id, CollectionId: collection.Id,
			Name: "owned-updated", Color: 2,
		}, owner.Id)
		recording = false
		if err != nil {
			t.Fatalf("UpdateOwned: %v", err)
		}
		assertLockedFirst(t, "owned update")
	})

	t.Run("owned in collection update", func(t *testing.T) {
		tag := seed("owned-collection-update-lock")
		reset()
		err := svc.UpdateOwnedInCollection(&model.Tag{
			IdModel: model.IdModel{Id: tag.Id}, UserId: owner.Id, CollectionId: collection.Id,
			Name: "owned-collection-updated", Color: 2,
		}, owner.Id, collection.Id)
		recording = false
		if err != nil {
			t.Fatalf("UpdateOwnedInCollection: %v", err)
		}
		assertLockedFirst(t, "owned in collection update")
	})
}

func TestTagCreateLocksAgainstConcurrentCollectionDelete(t *testing.T) {
	f, owner, collection := newTagLockFixture(t, false)
	svc := AllService.TagService

	lastCollectionLocked := false
	const (
		beforeCallback = "test:tag_orphan_query_before"
		afterCallback  = "test:tag_orphan_query_after"
	)
	if err := f.db.Callback().Query().Before("gorm:query").Register(beforeCallback, func(tx *gorm.DB) {
		if lockTestTable(tx) == "address_book_collections" {
			lastCollectionLocked = lockTestLocksUpdate(tx)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Callback().Query().After("gorm:query").Register(afterCallback, func(tx *gorm.DB) {
		if lockTestTable(tx) != "address_book_collections" || lastCollectionLocked {
			return
		}
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"DELETE FROM address_book_collections WHERE id = ?", collection.Id); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = f.db.Callback().Query().Remove(beforeCallback)
		_ = f.db.Callback().Query().Remove(afterCallback)
	})

	tag := &model.Tag{UserId: owner.Id, CollectionId: collection.Id, Name: "locked-tag", Color: 1}
	if err := svc.Create(tag); err != nil {
		t.Fatalf("Create with locked collection: %v", err)
	}
	if err := AllService.AddressBookService.DeleteCollection(collection); err != nil {
		t.Fatalf("DeleteCollection after locked create: %v", err)
	}
	var count int64
	if err := f.db.Model(&model.Tag{}).Where("collection_id = ?", collection.Id).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("orphan tags after collection delete = %d err=%v", count, err)
	}
}

func TestAdminTagUpdateUsesLockedNoOpVerificationRead(t *testing.T) {
	f, owner, collection := newTagLockFixture(t, false)
	svc := AllService.TagService
	tag := &model.Tag{UserId: owner.Id, CollectionId: collection.Id, Name: "locked-noop", Color: 1}
	if err := f.db.Create(tag).Error; err != nil {
		t.Fatal(err)
	}
	forceZeroRowsAffectedOnUpdate(t, f.db, "tags")

	armed := true
	updated := false
	plainReads := 0
	const (
		callbackName       = "test:tag_noop_verification_read"
		updateCallbackName = "test:tag_noop_verification_updated"
	)
	if err := f.db.Callback().Update().After("gorm:update").Register(updateCallbackName, func(tx *gorm.DB) {
		if armed && lockTestTable(tx) == "tags" {
			updated = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if armed && updated && lockTestTable(tx) == "tags" && !lockTestLocksUpdate(tx) {
			plainReads++
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = f.db.Callback().Query().Remove(callbackName)
		_ = f.db.Callback().Update().Remove(updateCallbackName)
	})

	err := svc.Update(&model.Tag{
		IdModel: model.IdModel{Id: tag.Id}, UserId: owner.Id, CollectionId: collection.Id,
		Name: tag.Name, Color: tag.Color,
	})
	armed = false
	if err != nil {
		t.Fatalf("no-op admin tag Update with forced zero rows: %v", err)
	}
	if !updated {
		t.Fatal("no-op admin tag Update did not reach the update callback")
	}
	if plainReads != 0 {
		t.Fatalf("no-op verification used %d plain snapshot reads, want locking reads only", plainReads)
	}
	assertTagRow(t, f, tag.Id, tag.Name, tag.Color, owner.Id, collection.Id)
}

func TestTagCreateRejectsExplicitIDService(t *testing.T) {
	f, owner, collection := newTagLockFixture(t, false)
	svc := AllService.TagService
	existing := &model.Tag{UserId: owner.Id, CollectionId: collection.Id, Name: "existing-tag", Color: 1}
	if err := f.db.Create(existing).Error; err != nil {
		t.Fatal(err)
	}
	before := tagCount(t, f)
	for _, id := range []uint{existing.Id, existing.Id + 500} {
		err := svc.Create(&model.Tag{
			IdModel: model.IdModel{Id: id}, UserId: owner.Id, CollectionId: collection.Id,
			Name: "explicit-id-tag", Color: 1,
		})
		if !errors.Is(err, gorm.ErrInvalidData) {
			t.Fatalf("Create explicit id %d error = %v, want gorm.ErrInvalidData", id, err)
		}
	}
	if after := tagCount(t, f); after != before {
		t.Fatalf("explicit-id create wrote rows: %d -> %d", before, after)
	}
}
