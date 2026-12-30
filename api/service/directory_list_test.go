package service

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestDirectoryListCheckedReportsDatabaseFailure(t *testing.T) {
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
	previousDB := DB
	DB = db
	t.Cleanup(func() { DB = previousDB })
	if err := db.AutoMigrate(&model.User{}, &model.Group{}, &model.DeviceGroup{}, &model.Peer{}, &model.AddressBook{}, &model.AddressBookCollection{}, &model.Tag{}, &model.AuditConn{}, &model.AuditFile{}, &model.LoginLog{}, &model.ShareRecord{}, &model.UserToken{}, &model.Oauth{}, &model.AddressBookCollectionRule{}, &model.ServerCmdState{}); err != nil {
		t.Fatal(err)
	}

	previousServices := AllService
	AllService = &Service{GroupService: &GroupService{}, UserService: &UserService{}}
	t.Cleanup(func() { AllService = previousServices })

	checks := map[string]func() error{
		"oauth providers": func() error { _, err := (&OauthService{}).ListChecked(1, 10, nil); return err },
		"oauth options":   func() error { _, err := (&OauthService{}).GetOauthProviders(); return err },
		"users by group":  func() error { _, err := (&UserService{}).ListByGroupIdChecked(1, 1, 10); return err },
		"users group identities": func() error {
			_, err := (&UserService{}).ListIdAndNameByGroupIdChecked(1)
			return err
		},
		"users by ids": func() error { _, err := (&UserService{}).ListByIdsChecked([]uint{1}); return err },
		"share rules": func() error {
			_, err := (&AddressBookService{}).CollectionReadRulesChecked(&model.User{IdModel: model.IdModel{Id: 1}})
			return err
		},
		"access rules":     func() error { _, err := (&AddressBookService{}).ListRulesChecked(1, 10, nil); return err },
		"admin recipients": func() error { _, _, err := (&UserService{}).GroupUsersChecked(); return err },
		"personal recipients": func() error {
			_, _, err := (&UserService{}).GroupUsersForShareChecked(&model.User{IdModel: model.IdModel{Id: 1}})
			return err
		},
		"users":         func() error { _, err := (&UserService{}).ListChecked(1, 10, nil); return err },
		"groups":        func() error { _, err := (&GroupService{}).ListChecked(1, 10, nil); return err },
		"device groups": func() error { _, err := (&GroupService{}).DeviceGroupListChecked(1, 10, nil); return err },
		"peers":         func() error { _, err := (&PeerService{}).ListChecked(1, 10, nil); return err },
		"catalog peers": func() error { _, err := (&PeerService{}).ListByUserIdsChecked([]uint{1}, 1, 10); return err },
		"contacts":      func() error { _, err := (&AddressBookService{}).ListChecked(1, 10, nil); return err },
		"collections":   func() error { _, err := (&AddressBookService{}).ListCollectionChecked(1, 10, nil); return err },
		"collections by user": func() error {
			_, err := (&AddressBookService{}).ListCollectionByUserIdChecked(1)
			return err
		},
		"collections by ids": func() error {
			_, err := (&AddressBookService{}).ListCollectionByIdsChecked([]uint{1})
			return err
		},
		"server cmd states":  func() error { _, err := (&ServerCmdService{}).AllCmdStates(); return err },
		"tags":               func() error { _, err := (&TagService{}).ListChecked(1, 10, nil); return err },
		"collection tags":    func() error { _, err := (&TagService{}).ListByUserIdAndCollectionIdChecked(1, 0); return err },
		"connection history": func() error { _, err := (&AuditService{}).AuditConnListChecked(GlobalScope(), 1, 10, nil); return err },
		"file history":       func() error { _, err := (&AuditService{}).AuditFileListChecked(GlobalScope(), 1, 10, nil); return err },
		"login history":      func() error { _, err := (&LoginLogService{}).ListChecked(GlobalScope(), 1, 10, nil); return err },
		"shared sessions":    func() error { _, err := (&ShareRecordService{}).ListChecked(1, 10, nil); return err },
		"api sessions":       func() error { _, err := (&UserService{}).TokenListChecked(1, 10, nil); return err },
	}
	for name, check := range checks {
		if err := check(); err != nil {
			t.Fatalf("%s: empty directory must succeed: %v", name, err)
		}
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	for name, check := range checks {
		if err := check(); err == nil {
			t.Errorf("%s: database failure was swallowed", name)
		}
	}
}
