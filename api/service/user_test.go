package service

import (
	"database/sql"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func TestUserServiceLogout(t *testing.T) {
	tests := []struct {
		name      string
		closeDB   bool
		wantError bool
	}{
		{name: "revokes token", wantError: false},
		{name: "returns database error", closeDB: true, wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			if err != nil {
				t.Fatalf("open sqlite: %v", err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatalf("get sqlite handle: %v", err)
			}
			sqlDB.SetMaxOpenConns(1)
			defer func(db *sql.DB) { _ = db.Close() }(sqlDB)
			if err := db.AutoMigrate(&model.UserToken{}, &model.Peer{}); err != nil {
				t.Fatalf("migrate user token: %v", err)
			}

			previousDB, previousServices := DB, AllService
			DB = db
			AllService = &Service{UserService: &UserService{}, PeerService: &PeerService{}}
			t.Cleanup(func() {
				DB = previousDB
				AllService = previousServices
			})

			const token = "logout-service-token"
			const deviceUuid = "logout-device-uuid"
			user := &model.User{IdModel: model.IdModel{Id: 1}}
			if err := db.Create(&model.UserToken{
				UserId:     user.Id,
				Token:      token,
				DeviceUuid: deviceUuid,
				ExpiredAt:  time.Now().Add(time.Hour).Unix(),
			}).Error; err != nil {
				t.Fatalf("create user token: %v", err)
			}
			peer := &model.Peer{Uuid: deviceUuid, UserId: user.Id}
			if err := db.Create(peer).Error; err != nil {
				t.Fatalf("create peer: %v", err)
			}
			if tt.closeDB {
				if err := sqlDB.Close(); err != nil {
					t.Fatalf("close sqlite: %v", err)
				}
			}

			err = AllService.UserService.Logout(user, token)
			if (err != nil) != tt.wantError {
				t.Fatalf("Logout() error = %v, want error: %t", err, tt.wantError)
			}
			if tt.wantError {
				return
			}

			var remaining int64
			if err := db.Model(&model.UserToken{}).Where("token = ?", token).Count(&remaining).Error; err != nil {
				t.Fatalf("count revoked token: %v", err)
			}
			if remaining != 0 {
				t.Fatalf("Logout() left token stored: %d row(s)", remaining)
			}
			var saved model.Peer
			if err := db.First(&saved, peer.RowId).Error; err != nil {
				t.Fatalf("peer row removed by Logout(): %v", err)
			}
			if saved.UserId != user.Id {
				t.Fatalf("Logout() unbound peer ownership: user_id = %d, want %d", saved.UserId, user.Id)
			}
		})
	}
}

func TestDeleteUserDeviceAssignments(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.MFAChallenge{}, &model.UserThird{},
		&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.Peer{}, &model.ServerAudit{}, &model.DeviceGroupGrant{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := DB, AllService
	t.Cleanup(func() { DB, AllService = oldDB, oldServices })
	DB = db
	us := &UserService{}
	AllService = &Service{UserService: us, PeerService: &PeerService{}}

	target := &model.User{Username: "target"}
	other := &model.User{Username: "other"}
	for _, u := range []*model.User{target, other} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	verified := &model.Peer{Id: "verified", Uuid: projectionBase64Uuid(90), UserId: target.Id, GroupId: 3,
		AssignmentState: model.PeerAssignmentStateVerified}
	unverified := &model.Peer{Id: "unverified", Uuid: projectionBase64Uuid(91), UserId: target.Id,
		AssignmentState: model.PeerAssignmentStateUnverified}
	none := &model.Peer{Id: "none", Uuid: projectionBase64Uuid(92), UserId: target.Id,
		AssignmentState: model.PeerAssignmentStateNone}
	foreign := &model.Peer{Id: "foreign", Uuid: projectionBase64Uuid(93), UserId: other.Id,
		AssignmentState: model.PeerAssignmentStateVerified}
	for _, peer := range []*model.Peer{verified, unverified, none, foreign} {
		mustCreatePeer(t, db, peer)
	}

	if err := us.Delete(target, nil); err == nil {
		t.Fatal("deleted an account with a verified device assignment")
	}
	if us.InfoById(target.Id).Id == 0 {
		t.Fatal("failed delete removed the account")
	}
	for _, peer := range []*model.Peer{verified, unverified, none, foreign} {
		saved := loadPeer(t, db, peer.RowId)
		if saved.UserId != peer.UserId || saved.AssignmentState != peer.AssignmentState {
			t.Fatalf("failed delete changed peer %d: %+v", peer.RowId, saved)
		}
	}

	// Reassign (here: drop) the verified assignment, then the account can go.
	if err := db.Delete(verified).Error; err != nil {
		t.Fatal(err)
	}
	if err := us.Delete(target, nil); err != nil {
		t.Fatalf("delete after reassignment: %v", err)
	}
	if us.InfoById(target.Id).Id != 0 {
		t.Fatal("account survived delete")
	}
	savedUnverified := loadPeer(t, db, unverified.RowId)
	if savedUnverified.UserId != 0 || savedUnverified.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("unverified assignment not preserved: %+v", savedUnverified)
	}
	savedNone := loadPeer(t, db, none.RowId)
	if savedNone.UserId != 0 || savedNone.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("none assignment not preserved: %+v", savedNone)
	}
	savedForeign := loadPeer(t, db, foreign.RowId)
	if savedForeign.UserId != other.Id || savedForeign.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("another user's assignment changed: %+v", savedForeign)
	}
}

// A verified assignment that appears after Delete's pre-clear count must fail
// the deletion closed instead of being cleared to user_id = 0.
func TestDeleteUserFailsClosedOnConcurrentVerifiedAssignment(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.MFAChallenge{}, &model.UserThird{},
		&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.Peer{}, &model.ServerAudit{}, &model.DeviceGroupGrant{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := DB, AllService
	t.Cleanup(func() { DB, AllService = oldDB, oldServices })
	DB = db
	us := &UserService{}
	AllService = &Service{UserService: us, PeerService: &PeerService{}}

	target := &model.User{Username: "target"}
	if err := db.Create(target).Error; err != nil {
		t.Fatal(err)
	}
	unverified := &model.Peer{Id: "unverified", Uuid: projectionBase64Uuid(95), UserId: target.Id,
		AssignmentState: model.PeerAssignmentStateUnverified}
	none := &model.Peer{Id: "none", Uuid: projectionBase64Uuid(96), UserId: target.Id,
		AssignmentState: model.PeerAssignmentStateNone}
	for _, peer := range []*model.Peer{unverified, none} {
		mustCreatePeer(t, db, peer)
	}

	// Simulate a concurrent assignment committed between the count and the
	// owner clear: the callback inserts a verified row for the same user just
	// before the clear update runs, inside the deletion transaction.
	const callbackName = "test:seed_concurrent_verified_assignment"
	seedConcurrent, seeded := true, false
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if !seedConcurrent || seeded || tx.Statement.Table != "peers" {
			return
		}
		seeded = true
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"INSERT INTO peers (id, uuid, user_id, assignment_state) VALUES (?, ?, ?, ?)",
			"raced", projectionBase64Uuid(97), target.Id, model.PeerAssignmentStateVerified,
		); err != nil {
			t.Errorf("seed concurrent verified assignment: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

	if err := us.Delete(target, nil); err == nil {
		t.Fatal("deleted an account whose verified assignment appeared concurrently")
	}
	if us.InfoById(target.Id).Id == 0 {
		t.Fatal("failed delete removed the account")
	}
	// The deletion rolled back: the seeded row is gone and pre-existing rows
	// keep their owner and assignment state.
	var raced int64
	if err := db.Model(&model.Peer{}).Where("id = ?", "raced").Count(&raced).Error; err != nil {
		t.Fatal(err)
	}
	if raced != 0 {
		t.Fatal("seeded assignment survived the rolled-back deletion")
	}
	for _, peer := range []*model.Peer{unverified, none} {
		saved := loadPeer(t, db, peer.RowId)
		if saved.UserId != target.Id || saved.AssignmentState != peer.AssignmentState {
			t.Fatalf("rolled-back delete changed peer %d: %+v", peer.RowId, saved)
		}
	}
	// The clear must never leave a verified assignment ownerless.
	var orphaned int64
	if err := db.Model(&model.Peer{}).
		Where("user_id = 0 AND assignment_state = ?", model.PeerAssignmentStateVerified).
		Count(&orphaned).Error; err != nil {
		t.Fatal(err)
	}
	if orphaned != 0 {
		t.Fatalf("verified assignment cleared to user_id = 0: %d row(s)", orphaned)
	}

	// Without the concurrent assignment, the account is deletable again.
	seedConcurrent = false
	if err := us.Delete(target, nil); err != nil {
		t.Fatalf("delete without a verified assignment: %v", err)
	}
	for _, peer := range []*model.Peer{unverified, none} {
		saved := loadPeer(t, db, peer.RowId)
		if saved.UserId != 0 || saved.AssignmentState != peer.AssignmentState {
			t.Fatalf("cleared peer %d not preserved: %+v", peer.RowId, saved)
		}
	}
}

func TestUserServiceCreateInitialPassword(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices, previousConfig := DB, AllService, Config
	DB, Config = db, &config.Config{}
	AllService = &Service{UserService: &UserService{}, LdapService: &LdapService{}}
	t.Cleanup(func() { DB, AllService, Config = previousDB, previousServices, previousConfig })

	user := &model.User{Username: "local-user", Password: "initial-secret", Status: model.COMMON_STATUS_ENABLE}
	if err := AllService.UserService.Create(user); err != nil {
		t.Fatal(err)
	}
	stored := AllService.UserService.InfoById(user.Id)
	if stored.Id == 0 || stored.Password == "" || stored.Password == "initial-secret" {
		t.Fatal("creation did not persist a hashed credential")
	}
	if ok, _, err := utils.VerifyPassword(stored.Password, "initial-secret"); err != nil || !ok {
		t.Fatal("initial password does not match persisted hash")
	}
	if got := AllService.UserService.InfoByUsernamePassword(user.Username, "initial-secret"); got.Id != user.Id {
		t.Fatal("initial password did not authenticate the account")
	}
	sso := &model.User{Username: "sso-user", Status: model.COMMON_STATUS_ENABLE}
	if err := AllService.UserService.Create(sso); err != nil {
		t.Fatal(err)
	}
	if got := AllService.UserService.InfoById(sso.Id); got.Id == 0 || got.Password != "" {
		t.Fatal("SSO account must not have a local password hash")
	}
	if got := AllService.UserService.InfoByUsernamePassword(sso.Username, ""); got.Id != 0 {
		t.Fatal("SSO account authenticated with an empty password")
	}
	invalid := &model.User{Username: "invalid-user", Password: string(make([]byte, 73))}
	if err := AllService.UserService.Create(invalid); err == nil {
		t.Fatal("oversized password unexpectedly accepted")
	}
	if got := AllService.UserService.InfoByUsername(invalid.Username); got.Id != 0 {
		t.Fatal("failed credential creation left an account in the database")
	}
}

func TestDeleteUserRemovesPendingMFA(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.User{}, &model.MFAChallenge{}, &model.UserThird{},
		&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.Peer{}, &model.ServerAudit{}, &model.DeviceGroupGrant{}, &model.MutationGuard{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("name = ?", model.MutationGuardGlobal).
		FirstOrCreate(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := DB, AllService
	t.Cleanup(func() { DB, AllService = oldDB, oldServices })
	DB = db
	us := &UserService{}
	AllService = &Service{UserService: us, PeerService: &PeerService{}}
	owner := &model.User{Username: "admin", Role: model.RoleAdmin}
	target := &model.User{Username: "target", Role: model.RoleSelfService}
	for _, u := range []*model.User{owner, target} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.MFAChallenge{UserId: u.Id, Digest: u.Username,
			ExpiresAt: time.Now().Add(time.Minute).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := us.Delete(owner, nil); err == nil {
		t.Fatal("last admin was deleted")
	}
	if err := us.Delete(target, nil); err != nil {
		t.Fatal(err)
	}
	var rows []model.MFAChallenge
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].UserId != owner.Id {
		t.Fatalf("unexpected remaining challenges: %+v", rows)
	}
}

func TestLegacyPasswordUpgradePreservesConcurrentCredential(t *testing.T) {
	for _, tc := range []struct {
		name         string
		nextPassword string
		wantLogin    bool
	}{
		{"concurrent password change", "new-password", false},
		{"concurrent rehash", "old-password", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			us, u := mfaTestAccount(t)
			legacy := utils.Md5("old-password" + "rustdesk-api")
			if err := DB.Model(u).Update("password", legacy).Error; err != nil {
				t.Fatal(err)
			}
			nextHash, err := utils.EncryptPassword(tc.nextPassword)
			if err != nil {
				t.Fatal(err)
			}
			db := DB
			replaced := false
			// Deterministically commit a competing credential write after the
			// login query reads its snapshot, before the service can rehash it.
			if err := db.Callback().Query().After("gorm:query").Register("test:replace_legacy_password", func(tx *gorm.DB) {
				snapshot, ok := tx.Statement.Dest.(*model.User)
				if replaced || !ok || snapshot.Id != u.Id || snapshot.Password != legacy {
					return
				}
				replaced = true
				if err := db.Model(&model.User{}).Where("id = ?", u.Id).Update("password", nextHash).Error; err != nil {
					t.Error(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			got := us.InfoByUsernamePassword(u.Username, "old-password")
			if !replaced || (got.Id == u.Id) != tc.wantLogin {
				t.Fatal("login did not respect the concurrent credential update")
			}
			if tc.wantLogin && got.Password != nextHash {
				t.Fatal("login returned the stale credential snapshot")
			}
			if stored := us.InfoById(u.Id); stored.Password != nextHash {
				t.Fatal("legacy upgrade overwrote the current credential")
			}
		})
	}
}
