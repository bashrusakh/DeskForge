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
			if err := db.AutoMigrate(&model.UserToken{}); err != nil {
				t.Fatalf("migrate user token: %v", err)
			}

			previousDB, previousServices := DB, AllService
			DB = db
			AllService = &Service{UserService: &UserService{}}
			t.Cleanup(func() {
				DB = previousDB
				AllService = previousServices
			})

			const token = "logout-service-token"
			user := &model.User{IdModel: model.IdModel{Id: 1}}
			if err := db.Create(&model.UserToken{
				UserId:    user.Id,
				Token:     token,
				ExpiredAt: time.Now().Add(time.Hour).Unix(),
			}).Error; err != nil {
				t.Fatalf("create user token: %v", err)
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
		})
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
		&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.Peer{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := DB, AllService
	t.Cleanup(func() { DB, AllService = oldDB, oldServices })
	DB = db
	us := &UserService{}
	AllService = &Service{UserService: us, PeerService: &PeerService{}}
	admin, ordinary := true, false
	owner := &model.User{Username: "admin", IsAdmin: &admin}
	target := &model.User{Username: "target", IsAdmin: &ordinary}
	for _, u := range []*model.User{owner, target} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.MFAChallenge{UserId: u.Id, Digest: u.Username,
			ExpiresAt: time.Now().Add(time.Minute).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := us.Delete(owner); err == nil {
		t.Fatal("last admin was deleted")
	}
	if err := us.Delete(target); err != nil {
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
