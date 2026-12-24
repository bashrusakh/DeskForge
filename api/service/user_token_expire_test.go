package service

import (
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

func setupUserTokenTest(t *testing.T, cfg *config.Config) (*gorm.DB, *UserService) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.UserToken{}); err != nil {
		t.Fatalf("migrate token: %v", err)
	}
	previousDB, previousConfig := DB, Config
	DB, Config = db, cfg
	t.Cleanup(func() { DB, Config = previousDB, previousConfig })
	return db, &UserService{}
}

func TestUserTokenLifetimeAndRefreshBoundary(t *testing.T) {
	const configured = 3 * time.Hour
	for _, tc := range []struct {
		name      string
		expire    time.Duration
		lifetime  time.Duration
		threshold int64
	}{
		{"zero config", 0, 168 * time.Hour, int64((56 * time.Hour) / time.Second)},
		{"configured", configured, configured, int64(time.Hour / time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, us := setupUserTokenTest(t, &config.Config{App: config.App{TokenExpire: tc.expire}})
			before := time.Now()
			expiry := us.UserTokenExpireTimestamp()
			after := time.Now()
			if min, max := before.Add(tc.lifetime).Unix(), after.Add(tc.lifetime).Unix(); expiry < min || expiry > max {
				t.Fatalf("expiry = %d, want [%d, %d] (%s from now)", expiry, min, max, tc.lifetime)
			}
			now := time.Now().Unix()
			due := &model.UserToken{UserId: 1, Token: "due", ExpiredAt: now + tc.threshold - 60}
			notDue := &model.UserToken{UserId: 1, Token: "not-due", ExpiredAt: now + tc.threshold + 60}
			for _, token := range []*model.UserToken{due, notDue} {
				if err := db.Create(token).Error; err != nil {
					t.Fatalf("create token: %v", err)
				}
			}
			updates := 0
			callbackName := "test:token_refresh_write"
			if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
				if tx.Statement.Table == "user_tokens" {
					updates++
				}
			}); err != nil {
				t.Fatalf("register callback: %v", err)
			}
			t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

			refreshBefore := time.Now()
			us.AutoRefreshAccessToken(notDue)
			if updates != 0 || notDue.ExpiredAt != now+tc.threshold+60 {
				t.Fatalf("not-due refresh writes=%d expiry=%d, want 0/%d", updates, notDue.ExpiredAt, now+tc.threshold+60)
			}
			us.AutoRefreshAccessToken(due)
			refreshAfter := time.Now()
			if updates != 1 {
				t.Fatalf("due refresh writes = %d, want 1", updates)
			}
			min, max := refreshBefore.Add(tc.lifetime).Unix(), refreshAfter.Add(tc.lifetime).Unix()
			var saved model.UserToken
			if err := db.First(&saved, due.Id).Error; err != nil {
				t.Fatalf("load due token: %v", err)
			}
			if due.ExpiredAt < min || due.ExpiredAt > max || saved.ExpiredAt != due.ExpiredAt {
				t.Fatalf("refreshed expiry = memory %d / stored %d, want [%d, %d]", due.ExpiredAt, saved.ExpiredAt, min, max)
			}
		})
	}
}
