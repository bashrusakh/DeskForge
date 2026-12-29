package service

import (
	"errors"
	"sort"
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
	t.Helper()
	state := &abCreationWriteOrder{}
	const (
		queryCallback  = "test:ab_creation_lock_order_query"
		createCallback = "test:ab_creation_lock_order_create"
	)
	if err := db.Callback().Query().After("gorm:query").Register(queryCallback, func(tx *gorm.DB) {
		if !state.recording || !lockTestLocksUpdate(tx) {
			return
		}
		switch lockTestTable(tx) {
		case "organizations":
			state.seq++
			lockedID := uint(0)
			for _, id := range organizationIDs {
				if abLockTestArgMatchesUint(tx, id) {
					lockedID = id
					break
				}
			}
			state.organizationLocks = append(state.organizationLocks, abCreationLockSeen{seq: state.seq, id: lockedID})
		case "users":
			state.seq++
			lockedID := uint(0)
			for _, id := range ownerIDs {
				if abLockTestArgMatchesUint(tx, id) {
					lockedID = id
					break
				}
			}
			state.userLocks = append(state.userLocks, abCreationLockSeen{seq: state.seq, id: lockedID})
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
		if !state.recording {
			return
		}
		switch lockTestTable(tx) {
		case "address_books", "address_book_collections", "address_book_collection_rules":
			state.seq++
			if state.firstInsertSeq == 0 {
				state.firstInsertSeq = state.seq
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Query().Remove(queryCallback)
		_ = db.Callback().Create().Remove(createCallback)
	})
	return state
}

func (s *abCreationWriteOrder) reset() {
	s.recording = true
	s.seq = 0
	s.userLocks = nil
	s.organizationLocks = nil
	s.firstInsertSeq = 0
}

func (s *abCreationWriteOrder) requireOrganizationLocksBeforeOwnerLocks(t *testing.T, label string, wantOrgs []uint) {
	t.Helper()
	if len(s.organizationLocks) != len(wantOrgs) {
		t.Fatalf("%s: locking organizations queries = %+v, want %v", label, s.organizationLocks, wantOrgs)
	}
	for i, want := range wantOrgs {
		if s.organizationLocks[i].id != want {
			t.Fatalf("%s: locking organizations query %d id=%d, want %d", label, i, s.organizationLocks[i].id, want)
		}
	}
	if len(s.organizationLocks) == 0 {
		return
	}
	lastOrg := s.organizationLocks[len(s.organizationLocks)-1].seq
	if len(s.userLocks) == 0 || lastOrg >= s.userLocks[0].seq {
		t.Fatalf("%s: organization locks %+v not before first owner lock %+v", label, s.organizationLocks, s.userLocks)
	}
	if s.firstInsertSeq == 0 || lastOrg >= s.firstInsertSeq {
		t.Fatalf("%s: organization locks %+v not before first insert seq %d", label, s.organizationLocks, s.firstInsertSeq)
	}
}

func (s *abCreationWriteOrder) requireOwnerLocksBeforeInsert(t *testing.T, label string, wantOwners []uint) {
	t.Helper()
	if len(s.userLocks) != len(wantOwners) {
		t.Fatalf("%s: locking users queries = %+v, want owners %v", label, s.userLocks, wantOwners)
	}
	for i, want := range wantOwners {
		if s.userLocks[i].id != want {
			t.Fatalf("%s: locking users query %d id=%d, want %d", label, i, s.userLocks[i].id, want)
		}
	}
	if s.firstInsertSeq == 0 {
		t.Fatalf("%s: no address-book insert observed", label)
	}
	if s.userLocks[len(s.userLocks)-1].seq >= s.firstInsertSeq {
		t.Fatalf("%s: user locks %+v not before first insert seq %d", label, s.userLocks, s.firstInsertSeq)
	}
}

func TestAddressBookCreationLocksOwnerBeforeInsert(t *testing.T) {
	rule := func(owner, target *model.User, collection *model.AddressBookCollection) *model.AddressBookCollectionRule {
		return &model.AddressBookCollectionRule{
			UserId: owner.Id, CollectionId: collection.Id, Rule: model.ShareAddressBookRuleRuleRead,
			Type: model.ShareAddressBookRuleTypePersonal, ToId: target.Id,
		}
	}
	cases := []struct {
		name       string
		enabled    bool
		multiOwner bool
		run        func(owner, target *model.User, collection *model.AddressBookCollection) error
	}{
		{
			name: "Create", enabled: true,
			run: func(owner, _ *model.User, _ *model.AddressBookCollection) error {
				return AllService.AddressBookService.Create(&model.AddressBook{Id: "lock-create", UserId: owner.Id})
			},
		},
		{
			name: "CreateBatch", enabled: true, multiOwner: true,
			run: func(owner, target *model.User, _ *model.AddressBookCollection) error {
				return AllService.AddressBookService.CreateBatch([]*model.AddressBook{
					{Id: "lock-batch-target", UserId: target.Id},
					{Id: "lock-batch-owner", UserId: owner.Id},
				})
			},
		},
		{
			name: "AddAddressBook", enabled: true,
			run: func(owner, _ *model.User, _ *model.AddressBookCollection) error {
				return AllService.AddressBookService.AddAddressBook(&model.AddressBook{Id: "lock-add", UserId: owner.Id})
			},
		},
		{
			name: "CreateCollection", enabled: true,
			run: func(owner, _ *model.User, _ *model.AddressBookCollection) error {
				return AllService.AddressBookService.CreateCollection(&model.AddressBookCollection{UserId: owner.Id, Name: "lock-collection"})
			},
		},
		{
			name: "CreateRule flag on", enabled: true,
			run: func(owner, target *model.User, collection *model.AddressBookCollection) error {
				return AllService.AddressBookService.CreateRule(rule(owner, target, collection))
			},
		},
		{
			name: "CreateRule flag off", enabled: false,
			run: func(owner, target *model.User, collection *model.AddressBookCollection) error {
				return AllService.AddressBookService.CreateRule(rule(owner, target, collection))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, tc.enabled)
			owner := f.createUser("creation-lock-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			target := f.createUser("creation-lock-target", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			collection := f.createCollection(owner.Id, "creation-lock-collection")
			order := watchAddressBookCreationWrites(t, f.db, []uint{owner.Id, target.Id})
			order.reset()
			err := tc.run(owner, target, collection)
			order.recording = false
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			wantOwners := []uint{owner.Id}
			if tc.multiOwner {
				wantOwners = append(wantOwners, target.Id)
				sort.Slice(wantOwners, func(i, j int) bool { return wantOwners[i] < wantOwners[j] })
			}
			order.requireOwnerLocksBeforeInsert(t, tc.name, wantOwners)
		})
	}
}

func TestAddressBookCreateBatchLocksAdministrativeOwnersFirst(t *testing.T) {
	for _, tc := range []struct {
		name     string
		orgAdmin bool
	}{
		{"global admin before non-admin", false},
		{"organization admin before member", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, true)
			member := f.createUser("creation-lock-order-member", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			var elevated *model.User
			if tc.orgAdmin {
				elevated = f.createUser("creation-lock-order-elevated", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
			} else {
				elevated = f.createUser("creation-lock-order-elevated", model.RoleAdmin, 0, "", 0)
			}
			order := watchAddressBookCreationWrites(t, f.db, []uint{member.Id, elevated.Id})
			order.reset()
			err := AllService.AddressBookService.CreateBatch([]*model.AddressBook{
				{Id: "canonical-member", UserId: member.Id},
				{Id: "canonical-elevated", UserId: elevated.Id},
			})
			order.recording = false
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			order.requireOwnerLocksBeforeInsert(t, tc.name, []uint{elevated.Id, member.Id})
		})
	}
}

func TestAddressBookCreateBatchLocksOwnerOrganizationsBeforeOwners(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	memberB := f.createUser("ab-org-lock-member-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	adminA := f.createUser("ab-org-lock-admin-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin, f.groupA.Id)
	order := watchAddressBookCreationWrites(t, f.db, []uint{memberB.Id, adminA.Id}, f.orgB.Id, f.orgA.Id)
	order.reset()
	err := AllService.AddressBookService.CreateBatch([]*model.AddressBook{
		{Id: "org-lock-member", UserId: memberB.Id},
		{Id: "org-lock-admin", UserId: adminA.Id},
	})
	order.recording = false
	if err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	order.requireOrganizationLocksBeforeOwnerLocks(t, "CreateBatch", []uint{f.orgA.Id, f.orgB.Id})
	order.requireOwnerLocksBeforeInsert(t, "CreateBatch", []uint{adminA.Id, memberB.Id})
}

func TestAddressBookCreateBatchSkipsMissingOwnerOrganizationRow(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	stale := f.createUser("ab-missing-org-stale", model.RoleSelfService, 999999, model.OrgRoleMember, f.groupA.Id)
	if err := AllService.AddressBookService.CreateBatch([]*model.AddressBook{
		{Id: "missing-org-stale", UserId: stale.Id},
	}); err != nil {
		t.Fatalf("CreateBatch with missing owner organization: %v", err)
	}
}

type addressBookOwnerLockPause struct {
	entered       chan struct{}
	releaseCh     chan struct{}
	releaseOnce   sync.Once
	pauseOnce     sync.Once
	firstLockedID uint
}

func pauseAddressBookOwnerLock(t *testing.T, db *gorm.DB, callbackName string, ownerIDs []uint) *addressBookOwnerLockPause {
	t.Helper()
	pause := &addressBookOwnerLockPause{entered: make(chan struct{}), releaseCh: make(chan struct{})}
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if lockTestTable(tx) != "users" || !lockTestLocksUpdate(tx) {
			return
		}
		matched := uint(0)
		for _, id := range ownerIDs {
			if abLockTestArgMatchesUint(tx, id) {
				matched = id
				break
			}
		}
		if matched == 0 {
			return
		}
		pause.pauseOnce.Do(func() {
			pause.firstLockedID = matched
			close(pause.entered)
			<-pause.releaseCh
		})
	}); err != nil {
		t.Fatalf("register owner-lock pause callback: %v", err)
	}
	t.Cleanup(func() {
		pause.release()
		_ = db.Callback().Query().Remove(callbackName)
	})
	return pause
}

func (p *addressBookOwnerLockPause) release() {
	p.releaseOnce.Do(func() { close(p.releaseCh) })
}

func TestAddressBookCreateBatchAccountMutationRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = false
			member := env.createUser("ab-batch-race-member-"+spec.name, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
			admin := env.createUser("ab-batch-race-admin-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			if admin.Id <= member.Id {
				t.Fatalf("fixture ids: admin=%d must be above member=%d", admin.Id, member.Id)
			}

			pause := pauseAddressBookOwnerLock(t, db, "test:ab_batch_race_first_user_lock", []uint{member.Id, admin.Id})
			batchDone := make(chan error, 1)
			go func() {
				batchDone <- AllService.AddressBookService.CreateBatch([]*model.AddressBook{
					{Id: "batch-race-member", UserId: member.Id},
					{Id: "batch-race-admin", UserId: admin.Id},
				})
			}()
			waitRaceClosed(t, pause.entered, "CreateBatch first owner lock")

			mutationDone := make(chan error, 1)
			go func() {
				mutationDone <- AllService.UserService.UpdateStatus(member.Id, model.COMMON_STATUS_DISABLED)
			}()
			assertRaceDidNotComplete(t, mutationDone, "UpdateStatus during CreateBatch")
			pause.release()
			batchErr := waitRaceDone(t, batchDone, "CreateBatch")
			mutationErr := waitRaceDone(t, mutationDone, "UpdateStatus")
			if pause.firstLockedID != admin.Id || batchErr != nil || mutationErr != nil {
				t.Fatalf("CreateBatch first lock=%d (want admin %d), batchErr=%v, mutationErr=%v",
					pause.firstLockedID, admin.Id, batchErr, mutationErr)
			}
			var stored model.User
			if err := db.First(&stored, member.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_DISABLED {
				t.Fatalf("member after race = %+v err=%v, want disabled", stored, err)
			}
			var books int64
			if err := db.Model(&model.AddressBook{}).
				Where("user_id IN ?", []uint{admin.Id, member.Id}).Count(&books).Error; err != nil || books != 2 {
				t.Fatalf("address books after race = %d err=%v, want 2", books, err)
			}
		})
	}
}

func TestAddressBookCreateBatchOrgMutationActorRaceAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("AB Batch Org Race "+spec.name, 0)
			adminLow := env.createUser("ab-batch-org-admin-low-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
			adminHigh := env.createUser("ab-batch-org-admin-high-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
			member := env.createUser("ab-batch-org-member-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			if adminLow.Id >= adminHigh.Id {
				t.Fatalf("fixture ids: adminLow=%d must be below adminHigh=%d", adminLow.Id, adminHigh.Id)
			}
			pause := pauseAddressBookOwnerLock(t, db, "test:ab_batch_org_race_first_owner_lock",
				[]uint{adminLow.Id, adminHigh.Id, member.Id})
			batchDone := make(chan error, 1)
			go func() {
				batchDone <- AllService.AddressBookService.CreateBatch([]*model.AddressBook{
					{Id: "batch-org-admin-low", UserId: adminLow.Id},
					{Id: "batch-org-admin-high", UserId: adminHigh.Id},
					{Id: "batch-org-member", UserId: member.Id},
				})
			}()
			waitRaceClosed(t, pause.entered, "CreateBatch first owner lock")

			deleteDone := make(chan error, 1)
			go func() {
				deleteDone <- DeleteOrgUserAudited(db, adminHigh.Id, env.scope(org.Id), OrgUserDeleteInput{Id: member.Id})
			}()
			assertRaceDidNotComplete(t, deleteDone, "DeleteOrgUserAudited during CreateBatch")
			pause.release()
			batchErr := waitRaceDone(t, batchDone, "CreateBatch")
			deleteErr := waitRaceDone(t, deleteDone, "DeleteOrgUserAudited")
			if batchErr != nil || deleteErr != nil {
				t.Fatalf("batchErr=%v deleteErr=%v, want both nil", batchErr, deleteErr)
			}
			if pause.firstLockedID != adminLow.Id {
				t.Fatalf("CreateBatch first owner lock=%d, want org admin %d", pause.firstLockedID, adminLow.Id)
			}
			var stored model.User
			if err := db.First(&stored, member.Id).Error; err != nil || stored.Status != model.COMMON_STATUS_DISABLED {
				t.Fatalf("member after race = %+v err=%v, want disabled", stored, err)
			}
		})
	}
}

func TestAddressBookCreateRacesAccountDeleteAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			run := func(t *testing.T, label string, targetID uint, collection *model.AddressBookCollection, deleteFn, createFn func() error) {
				t.Helper()
				pause := pauseAddressBookCollectionLock(t, db, collection.Id)
				defer pause.release()
				deleteDone := make(chan error, 1)
				go func() { deleteDone <- deleteFn() }()
				waitAddressBookCollectionLockPause(t, pause, deleteDone, label)
				createDone := make(chan error, 1)
				go func() { createDone <- createFn() }()
				assertRaceDidNotComplete(t, createDone, label+" create")
				pause.release()
				if err := waitRaceDone(t, deleteDone, label); err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				if err := waitRaceDone(t, createDone, label+" create"); !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("%s create error = %v, want gorm.ErrRecordNotFound", label, err)
				}
				requireAddressBookAccountDeleted(t, db, targetID, collection.Id)
			}

			t.Run("UserService.Delete vs CreateCollection", func(t *testing.T) {
				env.cfg.App.OrganizationsEnabled = false
				actor := env.createUser("ab-create-race-user-actor-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("ab-create-race-user-target-"+spec.name, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
				collection, _ := seedAddressBookDeleteTarget(t, db, target.Id, "ab-create-race-user-peer-"+spec.name)
				run(t, "UserService.Delete", target.Id, collection,
					func() error { return AllService.UserService.Delete(target, actor) },
					func() error {
						return AllService.AddressBookService.CreateCollection(&model.AddressBookCollection{
							UserId: target.Id, Name: "raced-collection",
						})
					})
			})

			t.Run("DeleteOrgUserAudited vs Create", func(t *testing.T) {
				env.cfg.App.OrganizationsEnabled = true
				org := env.createOrg("AB Create Race Org "+spec.name, 0)
				actor := env.createUser("ab-create-race-org-actor-"+spec.name, model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
				target := env.createUser("ab-create-race-org-target-"+spec.name, model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				collection, _ := seedAddressBookDeleteTarget(t, db, target.Id, "ab-create-race-org-peer-"+spec.name)
				run(t, "DeleteOrgUserAudited", target.Id, collection,
					func() error {
						return DeleteOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserDeleteInput{
							Id: target.Id, Permanent: true,
						})
					},
					func() error {
						return AllService.AddressBookService.Create(&model.AddressBook{
							Id: "raced-child", UserId: target.Id, CollectionId: collection.Id,
						})
					})
			})
		})
	}
}
