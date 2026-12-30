package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

type abCreationLockSeen struct {
	seq int
	id  uint
}

type abCreationWriteOrder struct {
	recording         bool
	seq               int
	userLocks         []abCreationLockSeen
	organizationLocks []abCreationLockSeen
	firstInsertSeq    int
}

func watchAddressBookCreationWrites(t *testing.T, db *gorm.DB, ownerIDs []uint, organizationIDs ...uint) *abCreationWriteOrder {
	state := &abCreationWriteOrder{}
	round4QueryAfter(t, db, "test:ab_creation_lock_order_query", func(tx *gorm.DB) {
		if !state.recording || !lockTestLocksUpdate(tx) {
			return
		}
		if lockTestTable(tx) == "users" && len(tx.Statement.Vars) == 1 &&
			fmt.Sprint(tx.Statement.Vars[0]) == string(model.RoleAdmin) &&
			strings.Contains(normalizeTestSQL(tx.Statement.SQL.String()), "where role = ?") {
			return
		}
		switch lockTestTable(tx) {
		case "organizations":
			state.seq++
			state.organizationLocks = append(state.organizationLocks, abCreationLockSeen{seq: state.seq, id: lockTestMatchingID(tx, organizationIDs)})
		case "users":
			state.seq++
			state.userLocks = append(state.userLocks, abCreationLockSeen{seq: state.seq, id: lockTestMatchingID(tx, ownerIDs)})
		}
	})
	testNoErr(t, db.Callback().Create().Before("gorm:create").Register("test:ab_creation_lock_order_create", func(tx *gorm.DB) {
		if state.recording {
			switch lockTestTable(tx) {
			case "address_books", "address_book_collections", "address_book_collection_rules":
				state.seq++
				if state.firstInsertSeq == 0 {
					state.firstInsertSeq = state.seq
				}
			}
		}
	}), "register ab creation lock order create")
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:ab_creation_lock_order_create") })
	return state
}

func (s *abCreationWriteOrder) reset() { *s = abCreationWriteOrder{recording: true} }

func (s *abCreationWriteOrder) require(t *testing.T, label string, wantOrgs, wantOwners []uint) {
	t.Helper()
	if wantOrgs != nil {
		testRequire(t, len(s.organizationLocks) == len(wantOrgs), "%s: locking organizations queries = %+v, want ids %v", label, s.organizationLocks, wantOrgs)
		for i, id := range wantOrgs {
			testRequire(t, s.organizationLocks[i].id == id, "%s: locking organizations query %d id=%d, want %d", label, i, s.organizationLocks[i].id, id)
		}
		if len(s.organizationLocks) > 0 {
			last := s.organizationLocks[len(s.organizationLocks)-1].seq
			testRequire(t, len(s.userLocks) > 0 && last < s.userLocks[0].seq && s.firstInsertSeq != 0 && last < s.firstInsertSeq, "%s: organization locks %+v not before owner locks %+v / insert %d", label, s.organizationLocks, s.userLocks, s.firstInsertSeq)
		}
	}
	testRequire(t, len(s.userLocks) == len(wantOwners), "%s: locking users queries = %+v, want ids %v", label, s.userLocks, wantOwners)
	for i, id := range wantOwners {
		testRequire(t, s.userLocks[i].id == id, "%s: locking users query %d id=%d, want %d", label, i, s.userLocks[i].id, id)
	}
	testRequire(t, s.firstInsertSeq != 0 && s.userLocks[len(s.userLocks)-1].seq < s.firstInsertSeq, "%s: user locks %+v not before first insert seq %d", label, s.userLocks, s.firstInsertSeq)
}

func TestAddressBookCreationLocksOwnerBeforeInsert(t *testing.T) {
	rule := func(owner, target *model.User, collection *model.AddressBookCollection) *model.AddressBookCollectionRule {
		return &model.AddressBookCollectionRule{UserId: owner.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead, Type: model.ShareAddressBookRuleTypePersonal, ToId: target.Id}
	}
	for _, tc := range []struct {
		name    string
		enabled bool
		op      string
	}{
		{"Create", true, "create"}, {"CreateBatch", true, "batch"}, {"AddAddressBook", true, "add"},
		{"CreateCollection", true, "collection"}, {"CreateRule flag on", true, "rule"}, {"CreateRule flag off", false, "rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, tc.enabled)
			owner := f.createUser("creation-lock-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			target := f.createUser("creation-lock-target", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			collection := f.createCollection(owner.Id, "creation-lock-collection")
			order := watchAddressBookCreationWrites(t, f.db, []uint{owner.Id, target.Id})
			order.reset()
			var err error
			switch tc.op {
			case "create":
				err = AllService.AddressBookService.Create(&model.AddressBook{Id: "lock-create", UserId: owner.Id})
			case "batch":
				err = AllService.AddressBookService.CreateBatch([]*model.AddressBook{{Id: "lock-batch-target", UserId: target.Id}, {Id: "lock-batch-owner", UserId: owner.Id}})
			case "add":
				err = AllService.AddressBookService.AddAddressBook(&model.AddressBook{Id: "lock-add", UserId: owner.Id})
			case "collection":
				err = AllService.AddressBookService.CreateCollection(&model.AddressBookCollection{UserId: owner.Id, Name: "lock-collection"})
			case "rule":
				err = AllService.AddressBookService.CreateRule(rule(owner, target, collection))
			}
			order.recording = false
			testNoErr(t, err, tc.name)
			wantOwners := []uint{owner.Id}
			if tc.op == "batch" {
				wantOwners = append(wantOwners, target.Id)
				slices.Sort(wantOwners)
			}
			order.require(t, tc.name, nil, wantOwners)
		})
	}
}

func TestAddressBookCreateBatchLocksOwnersAndOrganizationsInOrder(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *orgScopeFixture) (entries []*model.AddressBook, wantOrgs, wantOwners []uint)
	}{
		{"global admin before non-admin", func(f *orgScopeFixture) ([]*model.AddressBook, []uint, []uint) {
			member := f.createUser("creation-lock-order-member", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			elevated := f.createUser("creation-lock-order-elevated", model.RoleAdmin, 0, "", 0)
			return []*model.AddressBook{{Id: "canonical-member", UserId: member.Id}, {Id: "canonical-elevated", UserId: elevated.Id}}, []uint{f.orgA.Id}, []uint{elevated.Id, member.Id}
		}},
		{"organization admin before member", func(f *orgScopeFixture) ([]*model.AddressBook, []uint, []uint) {
			member := f.createUser("creation-lock-order-member", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			elevated := f.createUser("creation-lock-order-elevated", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
			return []*model.AddressBook{{Id: "canonical-member", UserId: member.Id}, {Id: "canonical-elevated", UserId: elevated.Id}}, []uint{f.orgA.Id}, []uint{elevated.Id, member.Id}
		}},
		{"owner organizations before owners", func(f *orgScopeFixture) ([]*model.AddressBook, []uint, []uint) {
			memberB := f.createUser("ab-org-lock-member-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
			adminA := f.createUser("ab-org-lock-admin-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
			return []*model.AddressBook{{Id: "org-lock-member", UserId: memberB.Id}, {Id: "org-lock-admin", UserId: adminA.Id}}, []uint{f.orgA.Id, f.orgB.Id}, []uint{adminA.Id, memberB.Id}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, true)
			entries, wantOrgs, wantOwners := tc.setup(f)
			order := watchAddressBookCreationWrites(t, f.db, wantOwners, wantOrgs...)
			order.reset()
			err := AllService.AddressBookService.CreateBatch(entries)
			order.recording = false
			testNoErr(t, err, tc.name)
			order.require(t, tc.name, wantOrgs, wantOwners)
		})
	}
}

func TestAddressBookCreateBatchSkipsMissingOwnerOrganizationRow(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	stale := f.createUser("ab-missing-org-stale", model.RoleSelfService, 999999, model.OrgRoleMember, f.groupA.Id)
	testNoErr(t, AllService.AddressBookService.CreateBatch([]*model.AddressBook{{Id: "missing-org-stale", UserId: stale.Id}}), "CreateBatch with missing owner organization")
}

func runCreateBatchMutationRace(t *testing.T, db *gorm.DB, name string, lockIDs []uint, entries []*model.AddressBook, label string, mutate func() error) uint {
	pause := pauseAbQuery(t, db, name, abLockMatcher("users", lockIDs))
	batchDone := make(chan error, 1)
	go func() { batchDone <- AllService.AddressBookService.CreateBatch(entries) }()
	waitRaceClosed(t, pause.entered, label+" CreateBatch first owner lock")
	mutationDone := make(chan error, 1)
	go func() { mutationDone <- mutate() }()
	assertRaceDidNotComplete(t, mutationDone, label+" mutation during CreateBatch")
	pause.release()
	batchErr := waitRaceDone(t, batchDone, label+" CreateBatch")
	mutationErr := waitRaceDone(t, mutationDone, label+" mutation")
	testRequire(t, batchErr == nil && mutationErr == nil, "CreateBatch err=%v mutation err=%v, want both nil", batchErr, mutationErr)
	return pause.firstLockedID
}

func TestAddressBookCreateBatchAccountMutationRaceAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		env := newOrgUsersServiceEnv(t, db)
		env.cfg.App.OrganizationsEnabled = false
		member := env.createUser("ab-batch-race-member-"+name, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		admin := env.createUser("ab-batch-race-admin-"+name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		testRequire(t, admin.Id > member.Id, "fixture ids: admin=%d must be above member=%d", admin.Id, member.Id)
		firstLocked := runCreateBatchMutationRace(t, db, "test:ab_batch_race_first_user_lock", []uint{member.Id, admin.Id}, []*model.AddressBook{{Id: "batch-race-member", UserId: member.Id}, {Id: "batch-race-admin", UserId: admin.Id}}, "UpdateStatus", func() error { return AllService.UserService.UpdateStatus(member.Id, model.COMMON_STATUS_DISABLED) })
		testRequire(t, firstLocked == admin.Id, "CreateBatch first lock=%d, want admin %d", firstLocked, admin.Id)
		var stored model.User
		testRequire(t, db.First(&stored, member.Id).Error == nil && stored.Status == model.COMMON_STATUS_DISABLED, "member after race = %+v, want disabled", stored)
		var books int64
		testRequire(t, db.Model(&model.AddressBook{}).Where("user_id IN ?", []uint{admin.Id, member.Id}).Count(&books).Error == nil && books == 2, "address books after race = %d, want 2", books)
	})
}

func TestAddressBookCreateBatchOrgMutationActorRaceAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		env := newOrgUsersServiceEnv(t, db)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("AB Batch Org Race "+name, 0)
		adminLow := env.createUser("ab-batch-org-admin-low-"+name, model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		adminHigh := env.createUser("ab-batch-org-admin-high-"+name, model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		member := env.createUser("ab-batch-org-member-"+name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		testRequire(t, adminLow.Id < adminHigh.Id, "fixture ids: adminLow=%d must be below adminHigh=%d", adminLow.Id, adminHigh.Id)
		firstLocked := runCreateBatchMutationRace(t, db, "test:ab_batch_org_race_first_owner_lock", []uint{adminLow.Id, adminHigh.Id, member.Id}, []*model.AddressBook{{Id: "batch-org-admin-low", UserId: adminLow.Id}, {Id: "batch-org-admin-high", UserId: adminHigh.Id}, {Id: "batch-org-member", UserId: member.Id}}, "DeleteOrgUserAudited", func() error {
			return DeleteOrgUserAudited(db, adminHigh.Id, env.scope(org.Id), OrgUserDeleteInput{Id: member.Id})
		})
		testRequire(t, firstLocked == adminLow.Id, "CreateBatch first owner lock=%d, want org admin %d", firstLocked, adminLow.Id)
		var stored model.User
		testRequire(t, db.First(&stored, member.Id).Error == nil && stored.Status == model.COMMON_STATUS_DISABLED, "member after race = %+v, want disabled", stored)
	})
}

func TestAddressBookCreateBatchPromotionRaceAcrossEngines(t *testing.T) {
	forEachExternalOrgUsersEngine(t, "SQLite serializes writers; promotion race requires MySQL/PostgreSQL", func(t *testing.T, name string, db *gorm.DB) {
		env := newOrgUsersServiceEnv(t, db)
		env.cfg.App.OrganizationsEnabled = true
		org := env.createOrg("Batch Promotion "+name, 0)
		ownerA := env.createUser("batch-promotion-a-"+name, model.RoleOperator, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		ownerB := env.createUser("batch-promotion-b-"+name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		testRequire(t, ownerA.Id < ownerB.Id, "fixture ids ownerA=%d must be below ownerB=%d", ownerA.Id, ownerB.Id)
		entries := []*model.AddressBook{{Id: "batch-promotion-a-peer-" + name, UserId: ownerA.Id}, {Id: "batch-promotion-b-peer-" + name, UserId: ownerB.Id}}
		pause := pauseAbQuery(t, db, "test:ab_batch_promotion_org_"+name, abLockMatcher("organizations", []uint{org.Id}))
		t.Cleanup(pause.release)
		batchDone := make(chan error, 1)
		go func() { batchDone <- AllService.AddressBookService.CreateBatch(entries) }()
		waitAbPause(t, pause, batchDone, "batch owner organization lock")
		empty := ""
		testNoErr(t, AllService.UserService.UpdateAdmin(&model.User{IdModel: ownerA.IdModel, Role: model.RoleAdmin}, &empty, &empty, &empty), "promotion while batch paused at organization lock")
		var order []string
		round4QueryAfter(t, db, "test:ab_batch_promotion_order_"+name, func(tx *gorm.DB) {
			if lockTestTable(tx) != "users" {
				return
			}
			if !lockTestLocksUpdate(tx) {
				if strings.Contains(normalizeTestSQL(tx.Statement.SQL.String()), "org_role") {
					order = append(order, "role")
				}
				return
			}
			if len(tx.Statement.Vars) == 1 && fmt.Sprint(tx.Statement.Vars[0]) == string(model.RoleAdmin) && strings.Contains(normalizeTestSQL(tx.Statement.SQL.String()), "where role = ?") {
				order = append(order, "admin")
				return
			}
			order = append(order, fmt.Sprint(lockTestMatchingID(tx, []uint{ownerA.Id, ownerB.Id})))
		})
		pause.release()
		testNoErr(t, waitRaceDone(t, batchDone, "CreateBatch"), "CreateBatch after owner promotion")
		want := []string{"admin", "role", fmt.Sprint(ownerA.Id), fmt.Sprint(ownerB.Id)}
		testRequire(t, slices.Equal(order, want), "batch lock order = %v, want %v", order, want)
	})
}

func TestAddressBookWritesValidateLockedCollections(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	ownerA := f.createUser("ab-col-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerB := f.createUser("ab-col-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	colA := f.createCollection(ownerA.Id, "owner-a-collection")
	colB := f.createCollection(ownerB.Id, "owner-b-collection")
	svc := AllService.AddressBookService
	err := svc.Create(&model.AddressBook{Id: "create-foreign", UserId: ownerA.Id, CollectionId: colB.Id})
	testRequire(t, errors.Is(err, ErrAddressBookCollectionOwnerInvalid), "create foreign error = %v, want ErrAddressBookCollectionOwnerInvalid", err)
	missing := colA.Id + 100000
	err = svc.AddAddressBook(&model.AddressBook{Id: "add-missing", UserId: ownerA.Id, CollectionId: missing})
	testRequire(t, errors.Is(err, ErrAddressBookCollectionOwnerInvalid), "add missing error = %v, want ErrAddressBookCollectionOwnerInvalid", err)
	err = svc.CreateBatch([]*model.AddressBook{
		{Id: "batch-own", UserId: ownerA.Id, CollectionId: colA.Id},
		{Id: "batch-foreign", UserId: ownerA.Id, CollectionId: colB.Id},
	})
	testRequire(t, errors.Is(err, ErrAddressBookCollectionOwnerInvalid), "batch rollback error = %v, want ErrAddressBookCollectionOwnerInvalid", err)
	var rows int64
	err = f.db.Model(&model.AddressBook{}).Count(&rows).Error
	testRequire(t, err == nil && rows == 0, "rejected collection writes persisted rows = %d err=%v, want 0", rows, err)
}

func TestAddressBookCollectionDeleteWriteRaceAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		env := newOrgUsersServiceEnv(t, db)
		testNoErr(t, db.AutoMigrate(&model.Tag{}), "migrate tags")
		for _, operation := range []string{"create", "add", "batch"} {
			t.Run(operation, func(t *testing.T) {
				owner := env.createUser("ab-col-race-"+operation+"-"+name, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
				collection := &model.AddressBookCollection{UserId: owner.Id, Name: "race-" + operation + "-" + name}
				testNoErr(t, db.Create(collection).Error, "create collection")
				entered, releaseCh := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
				defer release()
				callbackName := "test:ab_collection_delete_pause_" + operation + "_" + name
				testNoErr(t, db.Callback().Delete().Before("gorm:delete").Register(callbackName, func(tx *gorm.DB) {
					if lockTestTable(tx) == "address_book_collections" {
						close(entered)
						<-releaseCh
					}
				}), "register delete pause")
				t.Cleanup(func() { _ = db.Callback().Delete().Remove(callbackName) })
				deleteDone := make(chan error, 1)
				go func() {
					deleteDone <- AllService.AddressBookService.DeleteCollection(&model.AddressBookCollection{
						IdModel: model.IdModel{Id: collection.Id}, UserId: owner.Id,
					})
				}()
				waitRaceClosed(t, entered, "DeleteCollection final collection delete")
				entry := &model.AddressBook{Id: "race-entry-" + operation + "-" + name, UserId: owner.Id, CollectionId: collection.Id}
				writeDone := make(chan error, 1)
				go func() {
					switch operation {
					case "create":
						writeDone <- AllService.AddressBookService.Create(entry)
					case "add":
						writeDone <- AllService.AddressBookService.AddAddressBook(entry)
					default:
						writeDone <- AllService.AddressBookService.CreateBatch([]*model.AddressBook{entry})
					}
				}()
				release()
				deleteErr := waitRaceDone(t, deleteDone, "DeleteCollection")
				writeErr := waitRaceDone(t, writeDone, operation+" write")
				testRequire(t, deleteErr == nil && errors.Is(writeErr, ErrAddressBookCollectionOwnerInvalid), "%s collection delete race delete=%v write=%v", operation, deleteErr, writeErr)
				var rows int64
				err := db.Model(&model.AddressBook{}).Where("user_id = ? AND collection_id = ?", owner.Id, collection.Id).Count(&rows).Error
				testRequire(t, err == nil && rows == 0, "%s orphan rows = %d err=%v, want 0", operation, rows, err)
			})
		}
	})
}

func TestAddressBookCreateRacesAccountDeleteAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		env := newOrgUsersServiceEnv(t, db)
		run := func(t *testing.T, label string, targetID uint, collection *model.AddressBookCollection, deleteFn, createFn func() error) {
			t.Helper()
			pause := pauseAddressBookCollectionLock(t, db, collection.Id)
			deleteDone := make(chan error, 1)
			go func() { deleteDone <- deleteFn() }()
			waitAbPause(t, pause, deleteDone, label+" collection lock")
			createDone := make(chan error, 1)
			go func() { createDone <- createFn() }()
			assertRaceDidNotComplete(t, createDone, label+" create")
			pause.release()
			testNoErr(t, waitRaceDone(t, deleteDone, label), label)
			err := waitRaceDone(t, createDone, label+" create")
			testRequire(t, errors.Is(err, gorm.ErrRecordNotFound), "%s create error = %v, want gorm.ErrRecordNotFound", label, err)
			requireAddressBookAccountDeleted(t, db, targetID, collection.Id)
		}
		t.Run("UserService.Delete vs CreateCollection", func(t *testing.T) {
			env.cfg.App.OrganizationsEnabled = false
			actor := env.createUser("ab-create-race-user-actor-"+name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			target := env.createUser("ab-create-race-user-target-"+name, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
			collection, _ := seedAddressBookDeleteTarget(t, db, target.Id, "ab-create-race-user-peer-"+name)
			run(t, "UserService.Delete", target.Id, collection, func() error { return AllService.UserService.Delete(target, actor) }, func() error {
				return AllService.AddressBookService.CreateCollection(&model.AddressBookCollection{UserId: target.Id, Name: "raced-collection"})
			})
		})
		t.Run("DeleteOrgUserAudited vs Create", func(t *testing.T) {
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("AB Create Race Org "+name, 0)
			actor := env.createUser("ab-create-race-org-actor-"+name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			target := env.createUser("ab-create-race-org-target-"+name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			collection, _ := seedAddressBookDeleteTarget(t, db, target.Id, "ab-create-race-org-peer-"+name)
			run(t, "DeleteOrgUserAudited", target.Id, collection,
				func() error {
					return DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{Id: target.Id, Permanent: true})
				},
				func() error {
					return AllService.AddressBookService.Create(&model.AddressBook{Id: "raced-child", UserId: target.Id, CollectionId: collection.Id})
				})
		})
	})
}
