package service

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

type abCollectionLockQuery struct {
	seq int
	id  uint
	sql string
}

type abDeleteLockOrder struct {
	seq                 int
	collectionLocks     []abCollectionLockQuery
	firstAddressBookSeq int
}

func watchAddressBookDeleteLockOrder(t *testing.T, db *gorm.DB, expectedIDs []uint) *abDeleteLockOrder {
	state := &abDeleteLockOrder{}
	round4QueryAfter(t, db, "test:ab_delete_lock_order_query", func(tx *gorm.DB) {
		if lockTestTable(tx) != "address_book_collections" || !lockTestLocksUpdate(tx) {
			return
		}
		state.seq++
		state.collectionLocks = append(state.collectionLocks, abCollectionLockQuery{seq: state.seq, id: lockTestMatchingID(tx, expectedIDs), sql: tx.Statement.SQL.String()})
	})
	testNoErr(t, db.Callback().Delete().Before("gorm:delete").Register("test:ab_delete_lock_order_delete", func(tx *gorm.DB) {
		if lockTestTable(tx) == "address_books" {
			state.seq++
			if state.firstAddressBookSeq == 0 {
				state.firstAddressBookSeq = state.seq
			}
		}
	}), "register delete lock watcher")
	t.Cleanup(func() { _ = db.Callback().Delete().Remove("test:ab_delete_lock_order_delete") })
	return state
}

func (s *abDeleteLockOrder) requireCollectionLockBeforeAddressBookDelete(t *testing.T, label string, wantIDs []uint) {
	t.Helper()
	testRequire(t, s.firstAddressBookSeq != 0, "%s: no address_books delete observed", label)
	testRequire(t, len(s.collectionLocks) == len(wantIDs), "%s: collection locks = %+v, want %d primary-key locks for collections %v", label, s.collectionLocks, len(wantIDs), wantIDs)
	for i, query := range s.collectionLocks {
		sql := normalizeTestSQL(query.sql)
		testRequire(t, !strings.Contains(sql, "user_id") && strings.Contains(sql, "where id =") && query.seq < s.firstAddressBookSeq && query.id == wantIDs[i], "%s: collection lock %d id=%d seq=%d sql=%s, want primary-key id=%d before delete seq=%d", label, i, query.id, query.seq, query.sql, wantIDs[i], s.firstAddressBookSeq)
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

func seedTwoAddressBookDeleteTargets(t *testing.T, db *gorm.DB, userID uint, prefix string) []uint {
	t.Helper()
	first, _ := seedAddressBookDeleteTarget(t, db, userID, prefix+"-a")
	second, _ := seedAddressBookDeleteTarget(t, db, userID, prefix+"-b")
	ids := []uint{first.Id, second.Id}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func TestAccountDeletionLocksCollectionsBeforeAddressBookDelete(t *testing.T) {
	t.Run("UserService.Delete", func(t *testing.T) {
		env := newOrgUsersFileEnv(t)
		actor := env.createUser("ab-delete-lock-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		target := env.createUser("ab-delete-lock-target", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		wantIDs := seedTwoAddressBookDeleteTargets(t, env.db, target.Id, "ab-delete-lock-peer")
		state := watchAddressBookDeleteLockOrder(t, env.db, wantIDs)
		testNoErr(t, AllService.UserService.Delete(target, actor), "UserService.Delete")
		state.requireCollectionLockBeforeAddressBookDelete(t, "UserService.Delete", wantIDs)
	})

	t.Run("DeleteOrgUserAudited", func(t *testing.T) {
		env, org := newOrgUsersProvisioningEnv(t, true)
		actor := env.createUser("ab-org-delete-lock-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		target := env.createUser("ab-org-delete-lock-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		wantIDs := seedTwoAddressBookDeleteTargets(t, env.db, target.Id, "ab-org-delete-lock-peer")
		state := watchAddressBookDeleteLockOrder(t, env.db, wantIDs)
		testNoErr(t, DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id, Permanent: true}), "DeleteOrgUserAudited")
		state.requireCollectionLockBeforeAddressBookDelete(t, "DeleteOrgUserAudited", wantIDs)
	})
}

func TestOrgUserPermanentDeleteLocksConcurrentCollectionAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		env := newOrgUsersServiceEnv(t, db)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("AB Precheck Race Org "+name, 0)
		actor := env.createUser("ab-precheck-race-actor-"+name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		target := env.createUser("ab-precheck-race-target-"+name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		existing, _ := seedAddressBookDeleteTarget(t, db, target.Id, "ab-precheck-race-existing-"+name)
		pause := pauseOrgUserTargetPrecheck(t, db, target.Id)
		deleteDone := make(chan error, 1)
		go func() {
			deleteDone <- DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id, Permanent: true})
		}()
		waitAbPause(t, pause, deleteDone, "DeleteOrgUserAudited target precheck")
		// Commit through another pool connection so the writer is not blocked by the paused transaction's admin-row lock; isolates snapshot visibility.
		raced := &model.AddressBookCollection{UserId: target.Id, Name: "raced-collection-" + name}
		child := &model.AddressBook{Id: "raced-child-" + name, UserId: target.Id}
		testNoErr(t, db.Create(raced).Error, "create collection during target precheck pause")
		child.CollectionId = raced.Id
		testNoErr(t, db.Create(child).Error, "create child during target precheck pause")
		wantIDs := []uint{existing.Id, raced.Id}
		sort.Slice(wantIDs, func(i, j int) bool { return wantIDs[i] < wantIDs[j] })
		state := watchAddressBookDeleteLockOrder(t, db, wantIDs)
		pause.release()
		testNoErr(t, waitRaceDone(t, deleteDone, "DeleteOrgUserAudited"), "DeleteOrgUserAudited")
		state.requireCollectionLockBeforeAddressBookDelete(t, "DeleteOrgUserAudited target precheck race", wantIDs)
		requireAddressBookAccountDeleted(t, db, target.Id, raced.Id)
		var rules int64
		err := db.Model(&model.AddressBookCollectionRule{}).Where("user_id = ?", target.Id).Count(&rules).Error
		testRequire(t, err == nil && rules == 0, "deleted account collection rules=%d err=%v", rules, err)
	})
}

type abLockPause struct {
	entered, releaseCh     chan struct{}
	releaseOnce, pauseOnce sync.Once
	firstLockedID          uint
}

func pauseAbQuery(t *testing.T, db *gorm.DB, name string, match func(*gorm.DB) uint) *abLockPause {
	t.Helper()
	pause := &abLockPause{entered: make(chan struct{}), releaseCh: make(chan struct{})}
	round4QueryAfter(t, db, name, func(tx *gorm.DB) {
		if id := match(tx); id != 0 {
			pause.pauseOnce.Do(func() { pause.firstLockedID = id; close(pause.entered); <-pause.releaseCh })
		}
	})
	t.Cleanup(pause.release)
	return pause
}

func (p *abLockPause) release() { p.releaseOnce.Do(func() { close(p.releaseCh) }) }

func lockTestMatchingID(tx *gorm.DB, ids []uint) uint {
	for _, id := range ids {
		if len(tx.Statement.Vars) > 0 && fmt.Sprint(tx.Statement.Vars[0]) == fmt.Sprint(id) {
			return id
		}
	}
	return 0
}

func abLockMatcher(table string, ids []uint) func(*gorm.DB) uint {
	return func(tx *gorm.DB) uint {
		if lockTestTable(tx) != table || !lockTestLocksUpdate(tx) {
			return 0
		}
		return lockTestMatchingID(tx, ids)
	}
}

func waitAbPause(t *testing.T, pause *abLockPause, done <-chan error, label string) {
	t.Helper()
	select {
	case <-pause.entered:
	case err := <-done:
		t.Fatalf("%s completed without pausing at %s: err=%v", label, label, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func pauseOrgUserTargetPrecheck(t *testing.T, db *gorm.DB, targetID uint) *abLockPause {
	return pauseAbQuery(t, db, "test:org_user_target_precheck_pause", func(tx *gorm.DB) uint {
		sql := normalizeTestSQL(tx.Statement.SQL.String())
		if lockTestTable(tx) == "users" && !lockTestLocksUpdate(tx) && len(tx.Statement.Vars) > 0 && fmt.Sprint(tx.Statement.Vars[0]) == fmt.Sprint(targetID) && strings.Contains(sql, "organization_id") && strings.Contains(sql, "org_role") {
			return targetID
		}
		return 0
	})
}

func pauseAddressBookCollectionLock(t *testing.T, db *gorm.DB, collectionID uint) *abLockPause {
	return pauseAbQuery(t, db, "test:ab_delete_collection_lock_pause", abLockMatcher("address_book_collections", []uint{collectionID}))
}

func requireAddressBookAccountDeleted(t *testing.T, db *gorm.DB, userID, collectionID uint) {
	t.Helper()
	var users, collections, books int64
	err := db.Model(&model.User{}).Where("id = ?", userID).Count(&users).Error
	testRequire(t, err == nil && users == 0, "deleted account users=%d err=%v", users, err)
	err = db.Model(&model.AddressBookCollection{}).Where("id = ? OR user_id = ?", collectionID, userID).Count(&collections).Error
	testRequire(t, err == nil && collections == 0, "deleted account collection rows=%d err=%v", collections, err)
	err = db.Model(&model.AddressBook{}).Where("user_id = ?", userID).Count(&books).Error
	testRequire(t, err == nil && books == 0, "deleted account address-book rows=%d err=%v", books, err)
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
				pause := pauseAddressBookCollectionLock(t, db, collection.Id)
				defer pause.release()
				deleteDone := make(chan error, 1)
				go func() { deleteDone <- deleteFn() }()
				waitAbPause(t, pause, deleteDone, label+" address_book_collections lock")
				updateDone := make(chan error, 1)
				go func() { updateDone <- updateFn() }()
				assertRaceDidNotComplete(t, updateDone, label+" update")
				pause.release()
				if err := waitRaceDone(t, deleteDone, label); err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				updateErr := waitRaceDone(t, updateDone, label+" update")
				testRequire(t, updateErr != nil && (errors.Is(updateErr, gorm.ErrRecordNotFound) || errors.Is(updateErr, ErrAddressBookCollectionOwnerInvalid)), "concurrent address-book update error = %v, want not-found or collection-owner rejection", updateErr)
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
