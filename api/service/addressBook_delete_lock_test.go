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

func abLockTestArgMatchesUint(tx *gorm.DB, value uint) bool {
	if len(tx.Statement.Vars) == 0 {
		return false
	}
	// First adds a bound LIMIT placeholder on MySQL/PostgreSQL; the matched
	// primary-key value is the first bound variable before that clause.
	return fmt.Sprint(tx.Statement.Vars[0]) == fmt.Sprint(value)
}

func abLockTestNormalizeSQL(sql string) string {
	sql = strings.ToLower(sql)
	return strings.ReplaceAll(strings.ReplaceAll(sql, "`", ""), `"`, "")
}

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
		state.seq++
		lockedID := uint(0)
		for _, id := range expectedIDs {
			if abLockTestArgMatchesUint(tx, id) {
				lockedID = id
				break
			}
		}
		state.collectionLocks = append(state.collectionLocks, abCollectionLockQuery{
			seq: state.seq, id: lockedID, sql: tx.Statement.SQL.String(),
		})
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

func (s *abDeleteLockOrder) requireCollectionLockBeforeAddressBookDelete(t *testing.T, label string, wantIDs []uint) {
	t.Helper()
	if s.firstAddressBookSeq == 0 {
		t.Fatalf("%s: no address_books delete observed", label)
	}
	for _, query := range s.collectionLocks {
		sql := abLockTestNormalizeSQL(query.sql)
		if strings.Contains(sql, "user_id") {
			t.Errorf("%s: locking address_book_collections query filters secondary-index user_id: %s", label, query.sql)
		}
		if !strings.Contains(sql, "where id =") {
			t.Errorf("%s: locking address_book_collections query is not primary-key anchored: %s", label, query.sql)
		}
		if query.seq >= s.firstAddressBookSeq {
			t.Errorf("%s: collection lock seq=%d is not before first address_books delete seq=%d", label, query.seq, s.firstAddressBookSeq)
		}
	}
	if len(s.collectionLocks) != len(wantIDs) {
		t.Fatalf("%s: collection locks = %+v, want %d primary-key locks for collections %v", label, s.collectionLocks, len(wantIDs), wantIDs)
	}
	for i, query := range s.collectionLocks {
		if query.id != wantIDs[i] {
			t.Errorf("%s: collection lock %d locked id=%d, want ascending id=%d", label, i, query.id, wantIDs[i])
		}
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
		if err := AllService.UserService.Delete(target, actor); err != nil {
			t.Fatalf("UserService.Delete: %v", err)
		}
		state.requireCollectionLockBeforeAddressBookDelete(t, "UserService.Delete", wantIDs)
	})

	t.Run("DeleteOrgUserAudited", func(t *testing.T) {
		env, org := newOrgUsersProvisioningEnv(t, true)
		actor := env.createUser("ab-org-delete-lock-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		target := env.createUser("ab-org-delete-lock-target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		wantIDs := seedTwoAddressBookDeleteTargets(t, env.db, target.Id, "ab-org-delete-lock-peer")
		state := watchAddressBookDeleteLockOrder(t, env.db, wantIDs)
		if err := DeleteOrgUserAudited(env.db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
			Id: target.Id, Permanent: true,
		}); err != nil {
			t.Fatalf("DeleteOrgUserAudited: %v", err)
		}
		state.requireCollectionLockBeforeAddressBookDelete(t, "DeleteOrgUserAudited", wantIDs)
	})
}

func TestOrgUserPermanentDeleteLocksConcurrentCollectionAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("AB Precheck Race Org "+spec.name, 0)
			actor := env.createUser("ab-precheck-race-actor-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			target := env.createUser("ab-precheck-race-target-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			existing, _ := seedAddressBookDeleteTarget(t, db, target.Id, "ab-precheck-race-existing-"+spec.name)

			pause := pauseOrgUserTargetPrecheck(t, db, target.Id)
			defer pause.release()
			deleteDone := make(chan error, 1)
			go func() {
				deleteDone <- DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
					Id: target.Id, Permanent: true,
				})
			}()
			waitOrgUserTargetPrecheckPause(t, pause, deleteDone, "DeleteOrgUserAudited")

			// Commit directly through another pool connection so the writer is
			// not blocked by the paused transaction's admin-row lock; this
			// isolates collection-ID snapshot visibility.
			raced := &model.AddressBookCollection{UserId: target.Id, Name: "raced-collection-" + spec.name}
			child := &model.AddressBook{Id: "raced-child-" + spec.name, UserId: target.Id, CollectionId: raced.Id}
			if err := db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Create(raced).Error; err != nil {
					return err
				}
				child.CollectionId = raced.Id
				return tx.Create(child).Error
			}); err != nil {
				t.Fatalf("commit collection/child during target precheck pause: %v", err)
			}
			wantIDs := []uint{existing.Id, raced.Id}
			sort.Slice(wantIDs, func(i, j int) bool { return wantIDs[i] < wantIDs[j] })
			state := watchAddressBookDeleteLockOrder(t, db, wantIDs)
			pause.release()
			if err := waitRaceDone(t, deleteDone, "DeleteOrgUserAudited"); err != nil {
				t.Fatalf("DeleteOrgUserAudited: %v", err)
			}
			state.requireCollectionLockBeforeAddressBookDelete(t, "DeleteOrgUserAudited target precheck race", wantIDs)
			requireAddressBookAccountDeleted(t, db, target.Id, raced.Id)
			var rules int64
			if err := db.Model(&model.AddressBookCollectionRule{}).Where("user_id = ?", target.Id).Count(&rules).Error; err != nil || rules != 0 {
				t.Fatalf("deleted account collection rules=%d err=%v", rules, err)
			}
		})
	}
}

func pauseOrgUserTargetPrecheck(t *testing.T, db *gorm.DB, targetID uint) *addressBookCollectionLockPause {
	t.Helper()
	pause := &addressBookCollectionLockPause{entered: make(chan struct{}), releaseCh: make(chan struct{})}
	var pauseOnce sync.Once
	const callbackName = "test:org_user_target_precheck_pause"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if lockTestTable(tx) != "users" || lockTestLocksUpdate(tx) || !abLockTestArgMatchesUint(tx, targetID) {
			return
		}
		sql := abLockTestNormalizeSQL(tx.Statement.SQL.String())
		if !strings.Contains(sql, "organization_id") || !strings.Contains(sql, "org_role") {
			return
		}
		pauseOnce.Do(func() {
			close(pause.entered)
			<-pause.releaseCh
		})
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pause.release()
		_ = db.Callback().Query().Remove(callbackName)
	})
	return pause
}

func waitOrgUserTargetPrecheckPause(t *testing.T, pause *addressBookCollectionLockPause, deleteDone <-chan error, label string) {
	t.Helper()
	select {
	case <-pause.entered:
	case err := <-deleteDone:
		t.Fatalf("%s completed without pausing after the target membership precheck: err=%v", label, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s target membership precheck", label)
	}
}

type addressBookCollectionLockPause struct {
	entered, releaseCh chan struct{}
	releaseOnce        sync.Once
}

func pauseAddressBookCollectionLock(t *testing.T, db *gorm.DB, collectionID uint) *addressBookCollectionLockPause {
	t.Helper()
	pause := &addressBookCollectionLockPause{entered: make(chan struct{}), releaseCh: make(chan struct{})}
	var pauseOnce sync.Once
	const callbackName = "test:ab_delete_collection_lock_pause"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if lockTestTable(tx) == "address_book_collections" && lockTestLocksUpdate(tx) &&
			abLockTestArgMatchesUint(tx, collectionID) {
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
		t.Fatalf("%s completed without locking the target address_book_collections row: err=%v", label, err)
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
	if err := db.Model(&model.AddressBookCollection{}).Where("id = ? OR user_id = ?", collectionID, userID).Count(&collections).Error; err != nil || collections != 0 {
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
				pause := pauseAddressBookCollectionLock(t, db, collection.Id)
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
