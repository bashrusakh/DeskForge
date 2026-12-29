package service

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

const boundedOauthFailureText = "OauthRegisterFailed"

func captureOauthGlobalLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := global.Logger
	global.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	t.Cleanup(func() { global.Logger = previous })
	return &buf
}

func enableOauthTestLDAP(env *orgUsersServiceEnv, srv *fakeLDAPServer) {
	AllService.LdapService = nil
	env.cfg.Ldap.Enable = true
	env.cfg.Ldap.Url = "ldap://" + srv.addr
	env.cfg.Ldap.BaseDn = "dc=example,dc=com"
	env.cfg.Ldap.BindDn = "cn=service,dc=example,dc=com"
	env.cfg.Ldap.BindPassword = "bind-secret"
	env.cfg.Ldap.User.Sync = true
}

func createOauthTestProvider(t *testing.T, env *orgUsersServiceEnv) {
	t.Helper()
	if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
		t.Fatal(err)
	}
}

func requireBoundedOauthFailure(t *testing.T, err error, user *model.User, logBuf *bytes.Buffer, secret string) {
	t.Helper()
	if err == nil {
		t.Fatalf("OAuth provisioning succeeded with user=%+v, want bounded failure", user)
	}
	if user != nil && user.Id != 0 {
		t.Fatalf("bounded OAuth failure returned user=%+v", user)
	}
	if err.Error() != boundedOauthFailureText {
		t.Fatalf("OAuth failure error = %q, want bounded %q", err.Error(), boundedOauthFailureText)
	}
	if secret != "" {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("OAuth failure leaked %q: %v", secret, err)
		}
		if !strings.Contains(logBuf.String(), secret) {
			t.Fatalf("OAuth failure did not log cause %q: %q", secret, logBuf.String())
		}
	}
}

func registerOauthFailureNoWrites(t *testing.T, env *orgUsersServiceEnv, oauthUser *model.OauthUser) (error, *model.User) {
	t.Helper()
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	err, user := AllService.UserService.RegisterByOauth(oauthUser, "github")
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	if afterUsers != beforeUsers || afterThirds != beforeThirds {
		t.Fatal("OAuth failure wrote users or UserThird")
	}
	return err, user
}

func TestOauthPublicErrorMessage(t *testing.T) {
	quota := newQuotaEntitlementError(model.LicenseQuotaUsers, 2, 1)
	feature := newFeatureEntitlementError("directory_audit")
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"link rejected", ErrOauthEmailLinkRejected, ErrOauthEmailLinkRejected.Error()},
		{"seat limit", ErrOrgSeatLimitExceeded, ErrOrgSeatLimitExceeded.Error()},
		{"users quota", ErrOrgUsersQuotaExceeded, ErrOrgUsersQuotaExceeded.Error()},
		{"license expired", ErrOrgLicenseExpired, ErrOrgLicenseExpired.Error()},
		{"typed feature", feature, feature.EntitlementMessage()},
		{"typed quota", quota, "quota exceeded"},
		{"wrapped typed quota", fmt.Errorf("internal quota context: %w", quota), "quota exceeded"},
		{"username exists", fmt.Errorf("internal username context: %w", ErrOrgUserUsernameExists), ErrOrgUserUsernameExists.Error()},
		{"ldap local conflict", ErrLdapLocalAccountConflict, ErrLdapLocalAccountConflict.Error()},
		{"organization disabled", ErrOrganizationDisabled, ErrOrganizationDisabled.Error()},
		{"wrapped unexpected", fmt.Errorf("secret-db-cause: %w", errors.New("database down")), ErrOauthRegisterFailed.Error()},
		{"bounded unexpected", boundOauthProvisioningError(errors.New("secret-ldap-cause")), ErrOauthRegisterFailed.Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := OauthPublicErrorMessage(tc.err)
			if got != tc.want {
				t.Fatalf("OauthPublicErrorMessage(%v) = %q, want %q", tc.err, got, tc.want)
			}
			if strings.Contains(got, "secret-") || strings.Contains(got, "internal username context") ||
				strings.Contains(got, "internal quota context") {
				t.Fatalf("OauthPublicErrorMessage leaked internal detail: %q", got)
			}
			if tc.name == "typed quota" || tc.name == "wrapped typed quota" {
				for _, detail := range []string{quota.Quota, "2/1", "quota exceeded:"} {
					if strings.Contains(got, detail) {
						t.Fatalf("OauthPublicErrorMessage leaked quota detail %q: %q", detail, got)
					}
				}
			}
		})
	}
}

func TestOauthProvisioningFailureIsBounded(t *testing.T) {
	t.Run("flag on LDAP search failure", func(t *testing.T) {
		srv := newFakeLDAPServer(t, true)
		env, _ := newOAuthLDAPEnv(t, srv)
		logBuf := captureOauthGlobalLogger(t)
		err, user := registerOauthFailureNoWrites(t, env, &model.OauthUser{
			OpenId: "open-flag-on-ldap-fail", Username: "oauth-on-ldap-fail", Email: "ldap-on@example.com",
			VerifiedEmail: true,
		})
		requireBoundedOauthFailure(t, err, user, logBuf, "directory unavailable")
		if !errors.Is(err, ErrLdapSearchFailed) {
			t.Fatalf("flag-on LDAP failure lost ErrLdapSearchFailed: %v", err)
		}
	})

	t.Run("flag off LDAP search failure", func(t *testing.T) {
		srv := newFakeLDAPServer(t, true)
		env, _ := newOrgUsersProvisioningEnv(t, false)
		enableOauthTestLDAP(env, srv)
		createOauthTestProvider(t, env)
		logBuf := captureOauthGlobalLogger(t)
		err, user := registerOauthFailureNoWrites(t, env, &model.OauthUser{
			OpenId: "open-flag-off-ldap-fail", Username: "oauth-off-ldap-fail", Email: "ldap-off@example.com",
		})
		requireBoundedOauthFailure(t, err, user, logBuf, "directory unavailable")
		if !errors.Is(err, ErrLdapSearchFailed) {
			t.Fatalf("flag-off LDAP failure lost ErrLdapSearchFailed: %v", err)
		}
	})

	t.Run("flag on database query failure", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		createOauthTestProvider(t, env)
		logBuf := captureOauthGlobalLogger(t)
		const secret = "DB_USERS_QUERY_SECRET_FLAG_ON"
		const callbackName = "test:oauth_flag_on_user_query_failure"
		if err := env.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]model.User); ok {
				_ = tx.AddError(errors.New(secret))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
		err, user := registerOauthFailureNoWrites(t, env, &model.OauthUser{
			OpenId: "open-flag-on-db-fail", Username: "oauth-on-db-fail", Email: "db-on@example.com",
			VerifiedEmail: true,
		})
		requireBoundedOauthFailure(t, err, user, logBuf, secret)
	})

	t.Run("flag off database link insert failure", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		createOauthTestProvider(t, env)
		existing := env.createUser("oauth-off-db-user", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		if err := env.db.Model(existing).Update("email", "db-off@example.com").Error; err != nil {
			t.Fatal(err)
		}
		logBuf := captureOauthGlobalLogger(t)
		const secret = "DB_USER_THIRD_INSERT_SECRET_FLAG_OFF"
		const callbackName = "test:oauth_flag_off_third_failure"
		if err := env.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*model.UserThird); ok {
				_ = tx.AddError(errors.New(secret))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Create().Remove(callbackName) })
		err, user := registerOauthFailureNoWrites(t, env, &model.OauthUser{
			OpenId: "open-flag-off-db-fail", Username: "oauth-off-db-fail", Email: "db-off@example.com",
		})
		requireBoundedOauthFailure(t, err, user, logBuf, secret)
	})

	t.Run("flag on new user provisioning database failure", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		createOauthTestProvider(t, env)
		logBuf := captureOauthGlobalLogger(t)
		const secret = "DB_USER_THIRD_INSERT_SECRET_FLAG_ON"
		const callbackName = "test:oauth_flag_on_new_user_third_failure"
		if err := env.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*model.UserThird); ok {
				_ = tx.AddError(errors.New(secret))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Create().Remove(callbackName) })
		err, user := registerOauthFailureNoWrites(t, env, &model.OauthUser{
			OpenId: "open-flag-on-new-user-db-fail", Username: "oauth-on-new-db-fail",
		})
		requireBoundedOauthFailure(t, err, user, logBuf, secret)
	})
}
