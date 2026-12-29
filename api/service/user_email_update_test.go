package service

import (
	"errors"
	"fmt"
	"testing"

	"rustdesk-server/api/model"
)

func TestUpdateProfileSelfServiceEmailFlagOnOff(t *testing.T) {
	seedUser := func(t *testing.T, env *orgUsersServiceEnv, email, nickname string) *model.User {
		t.Helper()
		user := env.createUser("profile-target", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		if err := env.db.Model(user).Updates(map[string]any{"email": email, "nickname": nickname}).Error; err != nil {
			t.Fatal(err)
		}
		user.Email, user.Nickname = email, nickname
		return user
	}
	loadUser := func(t *testing.T, env *orgUsersServiceEnv, id uint) model.User {
		t.Helper()
		var stored model.User
		if err := env.db.First(&stored, id).Error; err != nil {
			t.Fatal(err)
		}
		return stored
	}

	t.Run("flag on rejects email change atomically", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		user := seedUser(t, env, "current@example.com", "Before")
		for _, email := range []string{"new@example.com", " new@example.com "} {
			err := AllService.UserService.UpdateProfile(user.Id, "Changed", email)
			if !errors.Is(err, ErrSelfServiceEmailChangeDisabled) {
				t.Fatalf("UpdateProfile email=%q err=%v, want ErrSelfServiceEmailChangeDisabled", email, err)
			}
			stored := loadUser(t, env, user.Id)
			if stored.Email != "current@example.com" || stored.Nickname != "Before" {
				t.Fatalf("rejected UpdateProfile email=%q changed stored user=%+v", email, stored)
			}
		}
		if err := AllService.UserService.UpdateProfile(999999, "Changed", "new@example.com"); err == nil || errors.Is(err, ErrSelfServiceEmailChangeDisabled) {
			t.Fatalf("UpdateProfile missing account err=%v, want non-nil non-sentinel error", err)
		}
	})

	t.Run("flag on empty email updates nickname only", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		user := seedUser(t, env, "current@example.com", "Before")
		for i, email := range []string{"", "   "} {
			nickname := fmt.Sprintf("After-%d", i)
			if err := AllService.UserService.UpdateProfile(user.Id, nickname, email); err != nil {
				t.Fatalf("UpdateProfile empty email=%q err=%v", email, err)
			}
			stored := loadUser(t, env, user.Id)
			if stored.Email != "current@example.com" || stored.Nickname != nickname {
				t.Fatalf("empty-email UpdateProfile email=%q stored=%+v", email, stored)
			}
		}
	})

	t.Run("flag on invalid stored email echoed updates nickname only", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		user := seedUser(t, env, "not-an-email", "Before")
		if err := AllService.UserService.UpdateProfile(user.Id, "After", " not-an-email "); err != nil {
			t.Fatalf("UpdateProfile invalid stored email err=%v", err)
		}
		stored := loadUser(t, env, user.Id)
		if stored.Email != "not-an-email" || stored.Nickname != "After" {
			t.Fatalf("invalid stored email UpdateProfile stored=%+v, want nickname After and unchanged email", stored)
		}
	})

	t.Run("flag on same trimmed email updates nickname only", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		user := seedUser(t, env, "current@example.com", "Before")
		if err := AllService.UserService.UpdateProfile(user.Id, "After", " current@example.com "); err != nil {
			t.Fatalf("UpdateProfile same email err=%v", err)
		}
		stored := loadUser(t, env, user.Id)
		if stored.Email != "current@example.com" || stored.Nickname != "After" {
			t.Fatalf("same-email UpdateProfile stored=%+v, want nickname After and unchanged email", stored)
		}
	})

	t.Run("flag on padded stored email updates nickname only", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		user := seedUser(t, env, " current@example.com ", "Before")
		if err := AllService.UserService.UpdateProfile(user.Id, "After", "current@example.com"); err != nil {
			t.Fatalf("UpdateProfile padded stored email err=%v", err)
		}
		stored := loadUser(t, env, user.Id)
		if stored.Email != " current@example.com " || stored.Nickname != "After" {
			t.Fatalf("padded stored email UpdateProfile stored=%+v, want nickname After and padded email preserved", stored)
		}
		if err := AllService.UserService.UpdateProfile(user.Id, "Changed", "different@example.com"); !errors.Is(err, ErrSelfServiceEmailChangeDisabled) {
			t.Fatalf("padded stored different email err=%v, want ErrSelfServiceEmailChangeDisabled", err)
		}
		stored = loadUser(t, env, user.Id)
		if stored.Email != " current@example.com " || stored.Nickname != "After" {
			t.Fatalf("rejected padded stored UpdateProfile changed stored user=%+v", stored)
		}
	})

	t.Run("flag off keeps nickname and email update", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		user := seedUser(t, env, "current@example.com", "Before")
		if err := AllService.UserService.UpdateProfile(user.Id, "After", "new@example.com"); err != nil {
			t.Fatalf("flag-off UpdateProfile err=%v", err)
		}
		stored := loadUser(t, env, user.Id)
		if stored.Email != "new@example.com" || stored.Nickname != "After" {
			t.Fatalf("flag-off UpdateProfile stored=%+v", stored)
		}
	})
}
