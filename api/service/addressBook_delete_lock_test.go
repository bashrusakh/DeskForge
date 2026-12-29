package service

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func abLockTestArgMatchesUser(tx *gorm.DB, userID uint) bool {
	want := fmt.Sprint(userID)
	for _, arg := range tx.Statement.Vars {
		if fmt.Sprint(arg) == want {
			return true
		}
	}
	return false
}

type abDeleteLockOrder struct {
	seq                 int
	collectionLockSeq   int
	collectionLockSQL   string
	firstAddressBookSeq int
}

func watchAddressBookDeleteLockOrder(t *testing.T, db *gorm.DB, userID uint) *abDeleteLockOrder {
	t.Helper()
	state := &abDeleteLockOrder{}
	const (
		queryCallback  = "test:ab_delete_lock_order_query"
		deleteCallback = "test:ab_delete_lock_order_delete"
	)
	if err := db.Callback().Query().After("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		if lockTestTable(tx) != "address_book_collections" || !lockTestLocksUpdate(tx) {
			return
		}
		sql := strings.ToLower(tx.Statement.SQL.String())
		if !strings.Contains(sql, "user_id") || !abLockTestArgMatchesUser(tx, userID) {
			return
		}
		state.seq++
		if state.collectionLockSeq == 0 {
			state.collectionLockSeq = state.seq
			state.collectionLockSQL = sql
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Delete().Before("gorm:delete").Register(deleteCallback, func(tx *gorm.DB) {
		if lockTestTable(tx) != "address_books" {
			return
		}
		state.seq++
		if state.firstAddressBookSeq == 0 {
			state.firstAddressBookSeq = state.seq
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Query().Remove(queryCallback)
		_ = db.Callback().Delete().Remove(deleteCallback)
	})
	return state
}

func (s *abDeleteLockOrder) requireCollectionLockBeforeAddressBookDelete(t *testing.T, label string) {
	t.Helper()
	if s.collectionLockSeq == 0 || s.firstAddressBookSeq == 0 ||
		s.collectionLockSeq >= s.firstAddressBookSeq || !strings.Contains(s.collectionLockSQL, "order by") {
		t.Fatalf("%s: collection lock seq=%d sql=%q, first address_books delete seq=%d; want ordered collection lock first",
			label, s.collectionLockSeq, s.collectionLockSQL, s.firstAddressBookSeq)
	}
}

func seedAddressBookDeleteTarget(t *testing.T, db *gorm.DB, userID uint, peerID string) (*model.AddressBookCollection, *model.AddressBook) {
	t.Helper()
	collection := &model.AddressBookCollection{UserId: userID, Name: "delete-lock-" + peerID}
	if err := db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	row := &model.AddressBook{Id: peerID, UserId: userID, CollectionId: collection.Id, Alias: "before"}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	return collection, row
}

func TestAccountDeletionLocksCollectionsBeforeAddressBookDelete(t *testing.T) {
	t.Run("UserService.Delete", func(t *testing.T) {
		env := newOrgUsersFileEnv(t)
		actor := env.createUser("ab-delete-lock-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		target := env.createUser("ab-delete-lock-target", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		seedAddressBookDeleteTarget(t, env.db, target.Id, "ab-delete-lock-peer")
		state := watchAddressBookDeleteLockOrder(t, env.db, target.Id)
		if err := AllService.UserService.Delete(target, actor); err != nil {
			t.Fatalf("UserService.Delete: %v", err)
		}
		state.requireCollectionLockBeforeAddressBookDelete(t, "UserService.Delete")
	})

	t.Run("DeleteOrgUserAudited", func(t *testing.T) {
		env, org := newOrgUsersProvisioningEnv(t, true)
		actor := env.createUser("ab-org-delete-lock-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		target := env.createUser("ab-org-delete-lock-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		seedAddressBookDeleteTarget(t, env.db, target.Id, "ab-org-delete-lock-peer")
		state := watchAddressBookDeleteLockOrder(t, env.db, target.Id)
		if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
			Id: target.Id, Permanent: true,
		}); err != nil {
			t.Fatalf("DeleteOrgUserAudited: %v", err)
		}
		state.requireCollectionLockBeforeAddressBookDelete(t, "DeleteOrgUserAudited")
	})
}

type addressBookCollectionLockPause struct {
	entered, releaseCh chan struct{}
	releaseOnce        sync.Once
}

func pauseAddressBookCollectionLock(t *testing.T, db *gorm.DB, userID uint) *addressBookCollectionLockPause {
	t.Helper()
	pause := &addressBookCollectionLockPause{entered: make(chan struct{}), releaseCh: make(chan struct{})}
	var pauseOnce sync.Once
	const callbackName = "test:ab_delete_collection_lock_pause"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if lockTestTable(tx) == "address_book_collections" && lockTestLocksUpdate(tx) &&
			abLockTestArgMatchesUser(tx, userID) {
			pauseOnce.Do(func() {
				close(pause.entered)
				<-pause.releaseCh
			})
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pause.release()
		_ = db.Callback().Query().Remove(callbackName)
	})
	return pause
}

func (p *addressBookCollectionLockPause) release() {
	p.releaseOnce.Do(func() { close(p.releaseCh) })
}

func waitAddressBookCollectionLockPause(t *testing.T, pause *addressBookCollectionLockPause, deleteDone <-chan error, label string) {
	t.Helper()
	select {
	case <-pause.entered:
	case err := <-deleteDone:
		t.Fatalf("%s completed without locking address_book_collections for the target user: err=%v", label, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s address_book_collections lock", label)
	}
}

func requireBoundedAddressBookUpdateError(t *testing.T, err error) {
	t.Helper()
	if err == nil || (!errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, ErrAddressBookCollectionOwnerInvalid)) {
		t.Fatalf("concurrent address-book update error = %v, want not-found or collection-owner rejection", err)
	}
}

func requireAddressBookAccountDeleted(t *testing.T, db *gorm.DB, userID, collectionID uint) {
	t.Helper()
	var users, collections, books int64
	if err := db.Model(&model.User{}).Where("id = ?", userID).Count(&users).Error; err != nil || users != 0 {
		t.Fatalf("deleted account users=%d err=%v", users, err)
	}
	if err := db.Model(&model.AddressBookCollection{}).Where("id = ?", collectionID).Count(&collections).Error; err != nil || collections != 0 {
		t.Fatalf("deleted account collection rows=%d err=%v", collections, err)
	}
	if err := db.Model(&model.AddressBook{}).Where("user_id = ?", userID).Count(&books).Error; err != nil || books != 0 {
		t.Fatalf("deleted account address-book rows=%d err=%v", books, err)
	}
}

func TestAccountDeleteAddressBookUpdateRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			run := func(t *testing.T, label string, targetID uint, collection *model.AddressBookCollection, deleteFn, updateFn func() error) {
				t.Helper()
				pause := pauseAddressBookCollectionLock(t, db, targetID)
				defer pause.release()
				deleteDone := make(chan error, 1)
				go func() { deleteDone <- deleteFn() }()
				waitAddressBookCollectionLockPause(t, pause, deleteDone, label)
				updateDone := make(chan error, 1)
				go func() { updateDone <- updateFn() }()
				assertRaceDidNotComplete(t, updateDone, label+" update")
				pause.release()
				if err := waitRaceDone(t, deleteDone, label); err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				requireBoundedAddressBookUpdateError(t, waitRaceDone(t, updateDone, label+" update"))
				requireAddressBookAccountDeleted(t, db, targetID, collection.Id)
			}

			t.Run("UserService.Delete vs UpdateOwned", func(t *testing.T) {
				env.cfg.App.OrganizationsEnabled = false
				actor := env.createUser("ab-race-user-actor-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("ab-race-user-target-"+spec.name, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
				collection, row := seedAddressBookDeleteTarget(t, db, target.Id, "ab-race-user-peer-"+spec.name)
				run(t, "UserService.Delete", target.Id, collection,
					func() error { return AllService.UserService.Delete(target, actor) },
					func() error {
						return AllService.AddressBookService.UpdateOwned(&model.AddressBook{
							RowId: row.RowId, Id: row.Id, UserId: target.Id,
							CollectionId: collection.Id, Alias: "raced",
						}, target.Id)
					})
			})

			t.Run("DeleteOrgUserAudited vs UpdateAll", func(t *testing.T) {
				env.cfg.App.OrganizationsEnabled = true
				org := env.createOrg("AB Race Org "+spec.name, 0)
				actor := env.createUser("ab-race-org-actor-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("ab-race-org-target-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				collection, row := seedAddressBookDeleteTarget(t, db, target.Id, "ab-race-org-peer-"+spec.name)
				run(t, "DeleteOrgUserAudited", target.Id, collection,
					func() error {
						return DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
							Id: target.Id, Permanent: true,
						})
					},
					func() error {
						return AllService.AddressBookService.UpdateAll(&model.AddressBook{
							RowId: row.RowId, Id: row.Id, UserId: target.Id,
							CollectionId: collection.Id, Alias: "raced",
						})
					})
			})
		})
	}
}
