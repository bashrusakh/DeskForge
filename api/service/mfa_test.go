package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func setMFAPolicyConfig(t *testing.T, adminMFA, orgEnabled, orgMFA bool) {
	t.Helper()
	previousConfig, previousGlobal := Config, global.Config
	t.Cleanup(func() { Config, global.Config = previousConfig, previousGlobal })
	cfg := &config.Config{App: config.App{
		TokenExpire: time.Hour, RequireAdminMFA: adminMFA,
		OrganizationsEnabled: orgEnabled, RequireOrgAdminMFA: orgMFA,
	}}
	Config = cfg
	global.Config = *cfg
}

func mfaTestAccount(t *testing.T) (*UserService, *model.User) {
	t.Helper()
	t.Setenv("SECRET_ENCRYPTION_KEY", "mfa-test-only-encryption-key")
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
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.LoginLog{}, &model.MFAChallenge{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldConfig, oldJwt, oldServices := DB, Config, Jwt, AllService
	t.Cleanup(func() { DB, Config, Jwt, AllService = oldDB, oldConfig, oldJwt, oldServices })
	DB = db
	Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	Jwt = jwt.NewJwt("mfa-test-jwt", time.Hour)
	us := &UserService{}
	AllService = &Service{UserService: us}
	u := &model.User{Username: "test", Password: "password-hash", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	return us, u
}

func TestLoginDoesNotBindPeerOwnership(t *testing.T) {
	for _, withMFA := range []bool{false, true} {
		name := "password"
		if withMFA {
			name = "mfa"
		}
		t.Run(name, func(t *testing.T) {
			us, u := mfaTestAccount(t)
			if err := DB.AutoMigrate(&model.Peer{}); err != nil {
				t.Fatal(err)
			}
			AllService.PeerService = &PeerService{}
			peer := &model.Peer{Id: "device-1", Uuid: projectionBase64Uuid(80)}
			mustCreatePeer(t, DB, peer)

			var secret string
			if withMFA {
				key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: u.Username})
				if err != nil {
					t.Fatal(err)
				}
				secret = key.Secret()
				encrypted, err := utils.EncryptSecret(secret)
				if err != nil {
					t.Fatal(err)
				}
				if err := DB.Model(u).Update("mfa_secret", encrypted).Error; err != nil {
					t.Fatal(err)
				}
			}

			token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{
				Client: model.LoginLogClientApp, DeviceId: peer.Id, Uuid: peer.Uuid,
			})
			if withMFA {
				if err != nil || token != nil || challenge == "" {
					t.Fatalf("MFA first factor = %v, %v, %q", token, err, challenge)
				}
				code, err := totp.GenerateCode(secret, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				if _, token, err = us.FinishLogin(challenge, code); err != nil || token == nil {
					t.Fatalf("MFA login = %v, %v", token, err)
				}
			} else if err != nil || token == nil || challenge != "" {
				t.Fatalf("password login = %v, %v, %q", token, err, challenge)
			}

			saved := loadPeer(t, DB, peer.RowId)
			if saved.UserId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone {
				t.Fatalf("login bound peer ownership: %+v", saved)
			}
		})
	}
}

func TestAccountMFAEnrollmentLoginRecovery(t *testing.T) {
	us, u := mfaTestAccount(t)
	login := func(client string) (*model.UserToken, string, error) {
		return us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{Client: client})
	}
	old, challenge, err := login(model.LoginLogClientWebAdmin)
	if err != nil || old == nil || challenge != "" {
		t.Fatalf("unenrolled login failed: %v", err)
	}
	other, _, err := login(model.LoginLogClientApp)
	if err != nil || other == nil || old.Token == other.Token {
		t.Fatalf("sessions must be distinct: %v", err)
	}

	setup, err := us.StartMFA(u.Id, old.Token)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.EnableMFA(u.Id, other.Token, setup.Proof, code); err == nil {
		t.Fatal("enrollment proof accepted from another session")
	}
	codes, err := us.EnableMFA(u.Id, old.Token, setup.Proof, code)
	if err != nil || len(codes) != 10 {
		t.Fatalf("enable failed: %v", err)
	}
	if got, _ := us.InfoByAccessToken(old.Token); got.Id != 0 {
		t.Fatal("old admin session survived enrollment")
	}
	if got, _ := us.InfoByAccessToken(other.Token); got.Id != 0 {
		t.Fatal("old client session survived enrollment")
	}
	stored := us.InfoById(u.Id)
	if !utils.IsEncryptedSecret(stored.MFASecret) || strings.Contains(stored.MFARecovery, codes[0]) {
		t.Fatal("factor secrets stored in plaintext")
	}
	data, _ := json.Marshal(stored)
	if strings.Contains(string(data), stored.MFASecret) || strings.Contains(string(data), stored.MFARecovery) {
		t.Fatal("factor secrets exposed in user JSON")
	}

	// All first-factor paths must challenge, never issue a full token.
	for _, client := range []string{model.LoginLogClientWebAdmin, model.LoginLogClientApp, model.LoginLogClientWeb} {
		token, challenge, err := login(client)
		if err != nil || token != nil || challenge == "" {
			t.Fatalf("%s bypassed MFA: %v", client, err)
		}
		if got, _ := us.InfoByAccessToken(challenge); got.Id != 0 {
			t.Fatal("challenge authorized as a token")
		}
	}
	_, challenge, err = login(model.LoginLogClientApp)
	if err != nil {
		t.Fatal(err)
	}
	// The confirmation code was already consumed by enrollment.
	if _, _, err := us.FinishLogin(challenge, code); err == nil {
		t.Fatal("replayed enrollment TOTP")
	}
	_, token, err := us.FinishLogin(challenge, codes[0])
	if err != nil || token == nil {
		t.Fatalf("recovery login failed: %v", err)
	}
	if _, _, err := us.FinishLogin(challenge, codes[1]); err == nil {
		t.Fatal("replayed challenge")
	}
	_, challenge, _ = login(model.LoginLogClientWebAdmin)
	if _, _, err := us.FinishLogin(challenge, codes[0]); err == nil {
		t.Fatal("replayed recovery code")
	}
	// A recently completed recovery login can disable the lost factor.
	if err := us.DisableMFA(u.Id, token.Token); err != nil {
		t.Fatal(err)
	}
	if got, _ := us.InfoByAccessToken(token.Token); got.Id != 0 {
		t.Fatal("session survived disabling MFA")
	}
	token, challenge, err = login(model.LoginLogClientApp)
	if err != nil || token == nil || challenge != "" {
		t.Fatalf("disabled MFA broke normal login: %v", err)
	}
}

func TestMFAAccountRateLimitAndReset(t *testing.T) {
	us, u := mfaTestAccount(t)
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: u.Username})
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := utils.EncryptSecret(key.Secret())
	if err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(u).Update("mfa_secret", encrypted).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{Client: model.LoginLogClientApp})
		if err != nil || token != nil || challenge == "" {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if _, _, err := us.FinishLogin(challenge, "invalid"); err == nil {
			t.Fatal("invalid code accepted")
		}
	}
	if token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); !errors.Is(err, ErrMFABlocked) || token != nil || challenge != "" {
		t.Fatalf("blocked account must return a distinct error without issuing credentials: %v", err)
	}
	if err := us.ResetMFA(u.Username); err != nil {
		t.Fatal(err)
	}
	if us.InfoById(u.Id).MFASecret != "" {
		t.Fatal("local reset did not clear the factor")
	}
	token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || token == nil || challenge != "" {
		t.Fatalf("local reset did not restore login: %v", err)
	}
}

func TestTOTPStepReplay(t *testing.T) {
	const seed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	now := time.Unix(1234567890, 0)
	code, err := totp.GenerateCode(seed, now)
	if err != nil {
		t.Fatal(err)
	}
	step, ok := totpStep(seed, code, now, 0)
	if !ok {
		t.Fatal("valid TOTP rejected")
	}
	if _, ok := totpStep(seed, code, now, step); ok {
		t.Fatal("replayed TOTP accepted")
	}
}

func TestMFAPasswordPolicyChangeInvalidatesChallenge(t *testing.T) {
	us, u := mfaTestAccount(t)
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: u.Username})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := utils.EncryptSecret(key.Secret())
	if err != nil {
		t.Fatal(err)
	}
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(u).Updates(map[string]interface{}{"mfa_secret": seed, "mfa_recovery": hashes}).Error; err != nil {
		t.Fatal(err)
	}
	_, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{Type: model.LoginLogTypeAccount})
	if err != nil || challenge == "" {
		t.Fatalf("missing challenge: %v", err)
	}
	Config.App.DisablePwdLogin = true
	if _, _, err := us.FinishLogin(challenge, codes[0]); err == nil {
		t.Fatal("password challenge bypassed updated login policy")
	}
	_, challenge, err = us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{Type: model.LoginLogTypeOauth})
	if err != nil || challenge == "" {
		t.Fatalf("OIDC challenge failed: %v", err)
	}
	if _, token, err := us.FinishLogin(challenge, codes[0]); err != nil || token == nil {
		t.Fatalf("OIDC MFA blocked by password policy: %v", err)
	}
}

func TestMFASessionFreshnessAndRecoveryReplacement(t *testing.T) {
	us, u := mfaTestAccount(t)
	token, _, err := us.BeginLogin(u, &model.LoginLog{
		Platform: "\x00" + strings.Repeat("界", 257), Client: "x\x00" + strings.Repeat("x", 299),
	})
	if err != nil || token == nil {
		t.Fatalf("login: %v", err)
	}
	var log model.LoginLog
	if err := DB.First(&log).Error; err != nil {
		t.Fatal(err)
	}
	if log.Platform != strings.Repeat("界", 256) || log.Client != strings.Repeat("x", 256) {
		t.Fatal("descriptive metadata not normalized")
	}
	now := time.Now().Unix()
	for _, stamp := range []int64{0, now - 301, now + 3600} {
		if err := DB.Model(token).Update("authenticated_at", stamp).Error; err != nil {
			t.Fatal(err)
		}
		if err := recentSession(DB, u.Id, token.Token); err == nil {
			t.Fatalf("accepted stale, future or pre-migration login: %d", stamp)
		}
	}
	if err := DB.Model(token).Updates(map[string]interface{}{
		"authenticated_at": now, "created_at": time.Now().Add(-8 * time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	setup, err := us.StartMFA(u.Id, token.Token)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	codes, err := us.EnableMFA(u.Id, token.Token, setup.Proof, code)
	if err != nil {
		t.Fatal(err)
	}
	_, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{Platform: "os\x00name", Client: "app\x00name"})
	if err != nil {
		t.Fatal(err)
	}
	var pending model.MFAChallenge
	if err := DB.First(&pending).Error; err != nil || pending.Platform != "osname" || pending.Client != "appname" {
		t.Fatalf("challenge metadata: %v", err)
	}
	_, token, err = us.FinishLogin(challenge, codes[0])
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := us.RegenerateRecoveryCodes(u.Id, token.Token)
	if err != nil || len(replacement) != 10 {
		t.Fatalf("replace recovery: %v", err)
	}
	if got, _ := us.InfoByAccessToken(token.Token); got.Id != 0 {
		t.Fatal("replacement did not revoke session")
	}
	_, challenge, err = us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := us.FinishLogin(challenge, codes[1]); err == nil {
		t.Fatal("old recovery code still works")
	}
	if _, token, err := us.FinishLogin(challenge, replacement[0]); err != nil || token == nil {
		t.Fatalf("new recovery code failed: %v", err)
	}
}

type legacyMFASession struct {
	model.IdModel
	UserId     uint
	DeviceUuid string
	DeviceId   string
	Token      string
	ExpiredAt  int64
	model.TimeModel
}

func (legacyMFASession) TableName() string { return "user_tokens" }

func TestMFALegacySessionMigration(t *testing.T) {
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
	if err := db.AutoMigrate(&legacyMFASession{}); err != nil {
		t.Fatal(err)
	}
	old := &legacyMFASession{UserId: 7, Token: "legacy-session", ExpiredAt: time.Now().Add(time.Hour).Unix()}
	if err := db.Create(old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.UserToken{}); err != nil {
		t.Fatal(err)
	}
	var migrated model.UserToken
	if err := db.First(&migrated, old.Id).Error; err != nil {
		t.Fatal(err)
	}
	if migrated.Token != old.Token || migrated.UserId != old.UserId || migrated.ExpiredAt != old.ExpiredAt || migrated.AuthenticatedAt != 0 {
		t.Fatal("migration changed existing session or invented a login instant")
	}
	if err := recentSession(db, old.UserId, old.Token); err == nil {
		t.Fatal("legacy session was accepted for changing MFA")
	}
}

func TestTOTPStepAdjacentCollision(t *testing.T) {
	const seed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	const step int64 = 910737
	now := time.Unix(step*30, 0)
	code, err := totp.GenerateCode(seed, now)
	if err != nil {
		t.Fatal(err)
	}
	next, err := totp.GenerateCode(seed, now.Add(30*time.Second))
	if err != nil || code != next {
		t.Fatal("invalid adjacent-collision fixture")
	}
	if _, ok := totpStep(seed, code, now, step); ok {
		t.Fatal("used matching step accepted through adjacent collision")
	}
	got, ok := totpStep(seed, code, now, step-1)
	if !ok || got != step+1 {
		t.Fatalf("want highest matching step, got %d, %v", got, ok)
	}
	if _, ok := totpStep(seed, code, now, got); ok {
		t.Fatal("replayed collision accepted")
	}
	distinct, err := totp.GenerateCode(seed, now.Add(60*time.Second))
	if err != nil || distinct == code {
		t.Fatal("invalid distinct-code fixture")
	}
	if _, ok := totpStep(seed, distinct, now.Add(30*time.Second), got); !ok {
		t.Fatal("distinct later code rejected")
	}
}

func TestMFAFinishLoginWithTOTP(t *testing.T) {
	us, u := mfaTestAccount(t)
	token, _, err := us.BeginLogin(u, &model.LoginLog{})
	if err != nil || token == nil {
		t.Fatalf("login: %v", err)
	}
	setup, err := us.StartMFA(u.Id, token.Token)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.EnableMFA(u.Id, token.Token, setup.Proof, code); err != nil {
		t.Fatal(err)
	}
	stored := us.InfoById(u.Id)
	_, challenge, err := us.BeginLogin(stored, &model.LoginLog{})
	if err != nil || challenge == "" {
		t.Fatalf("challenge: %v", err)
	}
	now := time.Unix((stored.MFALastStep+3)*30, 0)
	code, err = totp.GenerateCode(setup.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	_, token, err = us.finishLogin(challenge, code, func() time.Time { return now })
	if err != nil || token == nil {
		t.Fatalf("TOTP login: %v", err)
	}
	if got, _ := us.InfoByAccessToken(token.Token); got.Id != u.Id {
		t.Fatal("TOTP login did not issue a valid session")
	}
}

func TestMFAEnrollmentLongUsername(t *testing.T) {
	us, u := mfaTestAccount(t)
	if err := DB.Model(u).Update("username", strings.Repeat("𠜎", 192)).Error; err != nil {
		t.Fatal(err)
	}
	token, _, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || token == nil {
		t.Fatalf("login: %v", err)
	}
	setup, err := us.StartMFA(u.Id, token.Token)
	if err != nil || setup.Secret == "" || setup.Proof == "" || !strings.HasPrefix(setup.QR, "data:image/png;base64,") {
		t.Fatalf("long username enrollment failed: %v", err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.EnableMFA(u.Id, token.Token, setup.Proof, code); err != nil {
		t.Fatal(err)
	}
}

func TestMFASessionDerivedLoginPreservesAuthenticationTime(t *testing.T) {
	us, u := mfaTestAccount(t)
	for _, stamp := range []int64{0, time.Now().Add(-time.Hour).Unix(), time.Now().Unix()} {
		source, _, err := us.BeginLogin(u, &model.LoginLog{})
		if err != nil || source == nil {
			t.Fatal("source login failed")
		}
		if err := DB.Model(source).Update("authenticated_at", stamp).Error; err != nil {
			t.Fatal(err)
		}
		token, challenge, err := us.BeginLoginWithInheritedAuth(u, &model.LoginLog{}, &stamp, source.Id)
		if err != nil || token == nil || challenge != "" || token.AuthenticatedAt != stamp {
			t.Fatalf("delegated login did not preserve original authentication time: %v", err)
		}
		_, err = us.StartMFA(u.Id, token.Token)
		if (err == nil) != (stamp > time.Now().Add(-5*time.Minute).Unix()) {
			t.Fatal("delegated session freshness changed")
		}
	}
	fresh, _, err := us.BeginLogin(u, &model.LoginLog{})
	if err != nil || fresh == nil {
		t.Fatalf("fresh login: %v", err)
	}
	setup, err := us.StartMFA(u.Id, fresh.Token)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	codes, err := us.EnableMFA(u.Id, fresh.Token, setup.Proof, code)
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-time.Hour).Unix()
	// Seed a previously authenticated source session for the enrolled account.
	source := &model.UserToken{UserId: u.Id, Token: "source-session", AuthenticatedAt: stamp, ExpiredAt: time.Now().Add(time.Hour).Unix()}
	if err := DB.Create(source).Error; err != nil {
		t.Fatal(err)
	}
	_, challenge, err := us.BeginLoginWithInheritedAuth(us.InfoById(u.Id), &model.LoginLog{}, &stamp, source.Id)
	if err != nil || challenge == "" {
		t.Fatalf("delegated login did not require MFA: %v", err)
	}
	// Revocation after issuing a delegated MFA challenge also invalidates it.
	if err := DB.Delete(source).Error; err != nil {
		t.Fatal(err)
	}
	if _, token, err := us.FinishLogin(challenge, codes[0]); err == nil || token != nil {
		t.Fatal("revoked source completed MFA")
	}
	source.Id = 0
	if err := DB.Create(source).Error; err != nil {
		t.Fatal(err)
	}
	_, challenge, err = us.BeginLoginWithInheritedAuth(us.InfoById(u.Id), &model.LoginLog{}, &stamp, source.Id)
	if err != nil || challenge == "" {
		t.Fatal("second delegated challenge failed")
	}
	_, token, err := us.FinishLogin(challenge, codes[0])
	if err != nil || token == nil || token.AuthenticatedAt != stamp {
		t.Fatalf("MFA completion renewed delegated authentication time: %v", err)
	}
	if err := us.DisableMFA(u.Id, token.Token); !errors.Is(err, ErrMFASetup) {
		t.Fatal("stale delegated session could disable MFA")
	}
	if _, err := us.RegenerateRecoveryCodes(u.Id, token.Token); !errors.Is(err, ErrMFASetup) {
		t.Fatal("stale delegated session could replace recovery codes")
	}
	_, challenge, err = us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || challenge == "" {
		t.Fatalf("fresh login did not require MFA: %v", err)
	}
	_, token, err = us.FinishLogin(challenge, codes[1])
	if err != nil || token == nil {
		t.Fatalf("fresh MFA login failed: %v", err)
	}
	if err := us.DisableMFA(u.Id, token.Token); err != nil {
		t.Fatalf("fresh MFA login could not disable factor: %v", err)
	}
}

func TestMFALockoutEscalatesAndResets(t *testing.T) {
	_, u := mfaTestAccount(t)
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: u.Username})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := utils.EncryptSecret(key.Secret())
	if err != nil {
		t.Fatal(err)
	}
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(u).Updates(map[string]interface{}{"mfa_secret": seed, "mfa_recovery": hashes}).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, delay := range []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		for i := 0; i < 5; i++ {
			if err := DB.First(u, u.Id).Error; err != nil {
				t.Fatal(err)
			}
			if valid, err := verifyFactor(DB, u, "invalid", now); err != nil || valid {
				t.Fatalf("invalid factor: %v", err)
			}
		}
		if err := DB.First(u, u.Id).Error; err != nil {
			t.Fatal(err)
		}
		if u.MFABlockedUntil != now.Add(delay).Unix() {
			t.Fatalf("incorrect lockout duration: want %v", delay)
		}
		if _, err := verifyFactor(DB, u, codes[0], now); !errors.Is(err, ErrMFABlocked) {
			t.Fatal("verification allowed during lockout")
		}
		now = now.Add(delay + time.Second)
	}
	if valid, err := verifyFactor(DB, u, codes[0], now); err != nil || !valid {
		t.Fatalf("valid recovery after lockout: %v", err)
	}
	if err := DB.First(u, u.Id).Error; err != nil || u.MFAFailures != 0 || u.MFABlockedUntil != 0 {
		t.Fatal("successful factor did not clear escalation")
	}
}

func TestMFAOperatorUnlockPreservesFactorAndSessions(t *testing.T) {
	us, u := mfaTestAccount(t)
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: u.Username})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := utils.EncryptSecret(key.Secret())
	if err != nil {
		t.Fatal(err)
	}
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	usedStep := now.Unix() / 30
	if err := DB.Model(u).Updates(map[string]interface{}{
		"mfa_secret": seed, "mfa_recovery": hashes, "mfa_last_step": usedStep,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// Establish a genuine second-factor session before simulating lockout.
	_, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || challenge == "" {
		t.Fatalf("initial challenge: %v", err)
	}
	_, existing, err := us.FinishLogin(challenge, codes[0])
	if err != nil || existing == nil {
		t.Fatalf("initial factor login: %v", err)
	}
	_, challenge, err = us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || challenge == "" {
		t.Fatalf("pending challenge: %v", err)
	}
	if err := DB.Model(u).Updates(map[string]interface{}{
		"mfa_failures": 25, "mfa_blocked_until": now.Add(24 * time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	before := us.InfoById(u.Id)
	if _, _, err := us.BeginLogin(before, &model.LoginLog{}); !errors.Is(err, ErrMFABlocked) {
		t.Fatal("account was not blocked")
	}
	if err := us.UnlockMFA("missing-user"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
	if err := us.UnlockMFA(u.Username); err != nil {
		t.Fatal(err)
	}
	// Repeating an unlock is harmless.
	if err := us.UnlockMFA(u.Username); err != nil {
		t.Fatal(err)
	}
	after := us.InfoById(u.Id)
	if after.MFAFailures != 0 || after.MFABlockedUntil != 0 {
		t.Fatal("lockout was not cleared")
	}
	if after.MFASecret != before.MFASecret || after.MFARecovery != before.MFARecovery ||
		after.MFALastStep != before.MFALastStep || after.Password != before.Password ||
		after.Status != before.Status || after.Role != before.Role {
		t.Fatal("unlock modified account credentials, role or replay state")
	}
	if got, _ := us.InfoByAccessToken(existing.Token); got.Id != u.Id {
		t.Fatal("unlock revoked an existing session")
	}
	// Preserve the pending challenge and reject the already consumed code.
	if _, token, err := us.FinishLogin(challenge, codes[0]); err == nil || token != nil {
		t.Fatal("unlock restored a consumed recovery code")
	}
	if _, token, err := us.FinishLogin(challenge, codes[1]); err != nil || token == nil {
		t.Fatalf("remaining recovery code failed after unlock: %v", err)
	}
	if token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); err != nil || token != nil || challenge == "" {
		t.Fatal("unlock bypassed the required second factor")
	}
}

func TestRequiredAdministratorMFA(t *testing.T) {
	us, u := mfaTestAccount(t)
	old, _, err := us.BeginLogin(u, &model.LoginLog{Client: model.LoginLogClientWebAdmin})
	if err != nil || old == nil {
		t.Fatalf("pre-policy login: %v", err)
	}
	Config.App.RequireAdminMFA = true
	if got, _ := us.InfoByAccessToken(old.Token); got.Id != 0 {
		t.Fatal("pre-policy session authorized without a factor")
	}
	if token, challenge, err := us.BeginAdminLogin(u, &model.LoginLog{Type: model.LoginLogTypeOauth}, &old.AuthenticatedAt, old.Id); !errors.Is(err, ErrMFAEnrollmentRequired) || token != nil || challenge != "" {
		t.Fatalf("old session could delegate first enrollment: %v", err)
	}
	_, initial, err := us.BeginAdminLogin(u, &model.LoginLog{Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeAccount}, nil, 0)
	if err != nil || !IsMFAEnrollmentChallenge(initial) {
		t.Fatalf("admin enrollment challenge missing: %v", err)
	}
	for _, client := range []string{model.LoginLogClientApp, model.LoginLogClientWeb, model.LoginLogClientWebAdmin} {
		token, challenge, err := us.BeginLogin(u, &model.LoginLog{Client: client, Type: model.LoginLogTypeAccount})
		if !errors.Is(err, ErrMFAEnrollmentRequired) || token != nil || challenge != "" {
			t.Fatalf("%s bypassed native enrollment rejection: %v", client, err)
		}
	}
	if _, err := us.StartRequiredMFA(initial); err != nil {
		t.Fatal("native retry invalidated web enrollment")
	}
	if got, _ := us.InfoByAccessToken(initial); got.Id != 0 {
		t.Fatal("enrollment challenge authorized as a token")
	}
	if _, _, err := us.FinishLogin(initial, "123456"); err == nil {
		t.Fatal("enrollment challenge accepted as a login challenge")
	}
	_, challenge, err := us.BeginAdminLogin(u, &model.LoginLog{Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeOauth}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := us.StartRequiredMFA(challenge)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.EnableRequiredMFA(challenge, setup.Proof, "invalid"); err == nil {
		t.Fatal("invalid confirmation accepted")
	}
	if _, err := us.EnableMFA(u.Id, old.Token, setup.Proof, code); err == nil {
		t.Fatal("enrollment proof accepted from pre-policy session")
	}
	codes, err := us.EnableRequiredMFA(challenge, setup.Proof, code)
	if err != nil || len(codes) != 10 {
		t.Fatalf("required setup failed: %v", err)
	}
	if _, err := us.EnableRequiredMFA(challenge, setup.Proof, code); err == nil {
		t.Fatal("enrollment proof reused")
	}
	var sessions int64
	if err := DB.Model(&model.UserToken{}).Where("user_id = ?", u.Id).Count(&sessions).Error; err != nil || sessions != 0 {
		t.Fatalf("enrollment issued or retained sessions: %d / %v", sessions, err)
	}
	_, loginChallenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || loginChallenge == "" || IsMFAEnrollmentChallenge(loginChallenge) {
		t.Fatalf("enrolled account did not receive normal MFA challenge: %v", err)
	}
	_, token, err := us.FinishLogin(loginChallenge, codes[0])
	if err != nil || token == nil {
		t.Fatalf("recovery login failed: %v", err)
	}
	if err := us.DisableMFA(u.Id, token.Token); !errors.Is(err, ErrMFARequiredByPolicy) {
		t.Fatalf("administrator could disable required MFA: %v", err)
	}
	if _, err := us.RegenerateRecoveryCodes(u.Id, token.Token); err != nil {
		t.Fatalf("required policy broke recovery rotation: %v", err)
	}
	if err := us.ResetMFA(u.Username); err != nil {
		t.Fatal(err)
	}
	if token, challenge, err := us.BeginAdminLogin(us.InfoById(u.Id), &model.LoginLog{}, nil, 0); err != nil || token != nil || !IsMFAEnrollmentChallenge(challenge) {
		t.Fatalf("operator reset bypassed mandatory re-enrollment: %v", err)
	}
}

func TestRequiredMFAPolicyRoleAndConfiguration(t *testing.T) {
	us, u := mfaTestAccount(t)
	Config.App.RequireAdminMFA = true
	t.Setenv("SECRET_ENCRYPTION_KEY", "")
	if token, challenge, err := us.BeginAdminLogin(u, &model.LoginLog{}, nil, 0); !errors.Is(err, ErrMFAEnrollmentUnavailable) || token != nil || challenge != "" {
		t.Fatalf("missing encryption key failed open: %v", err)
	}
	if err := DB.Model(u).Update("role", model.RoleSelfService).Error; err != nil {
		t.Fatal(err)
	}
	ordinary := us.InfoById(u.Id)
	token, challenge, err := us.BeginLogin(ordinary, &model.LoginLog{})
	if err != nil || token == nil || challenge != "" {
		t.Fatalf("policy changed ordinary user login: %v", err)
	}
	if err := DB.Model(u).Update("role", model.RoleAdmin).Error; err != nil {
		t.Fatal(err)
	}
	if got, _ := us.InfoByAccessToken(token.Token); got.Id != 0 {
		t.Fatal("newly promoted administrator retained password-only access")
	}
	Config.App.RequireAdminMFA = false
	if token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); err != nil || token == nil || challenge != "" {
		t.Fatalf("explicitly disabled policy broke legacy login: %v", err)
	}
}

// TestRequiredMFAPolicySubjects pins the mandatory policy subject set:
// global administrators follow require-admin-mfa; self-service organization
// administrators follow require-org-admin-mfa only while organizations are
// enabled. Operators, auditors, members and unknown roles stay voluntary.
func TestRequiredMFAPolicySubjects(t *testing.T) {
	us, u := mfaTestAccount(t)
	// A password-only session issued before any policy applies.
	legacy, _, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || legacy == nil {
		t.Fatalf("pre-policy login: %v", err)
	}
	for _, tc := range []struct {
		name       string
		role       model.Role
		orgRole    string
		adminMFA   bool
		orgEnabled bool
		orgMFA     bool
		required   bool
	}{
		{"admin policy on", model.RoleAdmin, "", true, false, false, true},
		{"admin policy off", model.RoleAdmin, "org_admin", false, true, true, false},
		{"operator", model.RoleOperator, "org_admin", true, true, true, false},
		{"auditor", model.RoleAuditor, "org_admin", true, true, true, false},
		{"self service no org role", model.RoleSelfService, "", true, true, true, false},
		{"unknown role", model.Role("owner"), "org_admin", true, true, true, false},
		{"org admin flag off", model.RoleSelfService, model.OrgRoleAdmin, false, false, true, false},
		{"org admin policy off", model.RoleSelfService, model.OrgRoleAdmin, false, true, false, false},
		{"org admin policy on", model.RoleSelfService, model.OrgRoleAdmin, false, true, true, true},
		{"org member", model.RoleSelfService, model.OrgRoleMember, false, true, true, false},
		{"org operator", model.RoleSelfService, model.OrgRoleOperator, false, true, true, false},
		{"org auditor", model.RoleSelfService, model.OrgRoleAuditor, false, true, true, false},
		{"unknown org role", model.RoleSelfService, "owner", false, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := DB.Model(u).Updates(map[string]any{"role": tc.role, "org_role": tc.orgRole}).Error; err != nil {
				t.Fatal(err)
			}
			setMFAPolicyConfig(t, tc.adminMFA, tc.orgEnabled, tc.orgMFA)
			account := us.InfoById(u.Id)
			if got := us.MandatoryMFARequired(account); got != tc.required {
				t.Fatalf("MandatoryMFARequired = %v, want %v", got, tc.required)
			}
			token, challenge, err := us.BeginAdminLogin(account,
				&model.LoginLog{Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeAccount}, nil, 0)
			if tc.required {
				if err != nil || token != nil || !IsMFAEnrollmentChallenge(challenge) {
					t.Fatalf("web-admin login did not require enrollment: token=%t challenge=%q err=%v",
						token != nil, challenge, err)
				}
				if token, challenge, err := us.BeginLogin(account, &model.LoginLog{}); !errors.Is(err, ErrMFAEnrollmentRequired) || token != nil || challenge != "" {
					t.Fatalf("native login bypassed enrollment: token=%t challenge=%q err=%v",
						token != nil, challenge, err)
				}
				if got, _ := us.InfoByAccessToken(legacy.Token); got.Id != 0 {
					t.Fatal("pre-policy session still authorized")
				}
				return
			}
			if err != nil || token == nil || challenge != "" {
				t.Fatalf("account was forced to enroll: token=%t challenge=%q err=%v",
					token != nil, challenge, err)
			}
			if got, _ := us.InfoByAccessToken(legacy.Token); got.Id != u.Id {
				t.Fatal("non-subject session was blocked")
			}
		})
	}
}

func TestRequiredOrgAdminMFAEnrollmentAndDisableBlock(t *testing.T) {
	us, u := mfaTestAccount(t)
	if err := DB.Model(u).Updates(map[string]any{
		"role": model.RoleSelfService, "org_role": model.OrgRoleAdmin,
	}).Error; err != nil {
		t.Fatal(err)
	}
	setMFAPolicyConfig(t, false, true, false)
	legacy, _, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || legacy == nil || legacy.Token == "" {
		t.Fatalf("pre-enrollment login: %v", err)
	}
	Config.App.RequireOrgAdminMFA = true
	if got, _ := us.InfoByAccessToken(legacy.Token); got.Id != 0 {
		t.Fatal("pre-policy org-admin session authorized without a factor")
	}
	token, challenge, err := us.BeginAdminLogin(us.InfoById(u.Id),
		&model.LoginLog{Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeAccount}, nil, 0)
	if err != nil || token != nil || !IsMFAEnrollmentChallenge(challenge) {
		t.Fatalf("org-admin enrollment challenge missing: token=%t challenge=%q err=%v", token != nil, challenge, err)
	}
	if token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); !errors.Is(err, ErrMFAEnrollmentRequired) || token != nil || challenge != "" {
		t.Fatalf("native login bypassed org-admin enrollment: token=%t challenge=%q err=%v", token != nil, challenge, err)
	}
	setup, err := us.StartRequiredMFA(challenge)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	codes, err := us.EnableRequiredMFA(challenge, setup.Proof, code)
	if err != nil || len(codes) != 10 {
		t.Fatalf("required org-admin setup failed: %v", err)
	}
	var sessions int64
	if err := DB.Model(&model.UserToken{}).Where("user_id = ?", u.Id).Count(&sessions).Error; err != nil || sessions != 0 {
		t.Fatalf("enrollment retained sessions: %d / %v", sessions, err)
	}
	_, loginChallenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || loginChallenge == "" || IsMFAEnrollmentChallenge(loginChallenge) {
		t.Fatalf("enrolled org admin did not receive factor challenge: %v", err)
	}
	_, token, err = us.FinishLogin(loginChallenge, codes[0])
	if err != nil || token == nil {
		t.Fatalf("org-admin recovery login failed: %v", err)
	}
	if err := us.DisableMFA(u.Id, token.Token); !errors.Is(err, ErrMFARequiredByPolicy) {
		t.Fatalf("org admin could disable required MFA: %v", err)
	}
	recovery, err := us.RegenerateRecoveryCodes(u.Id, token.Token)
	if err != nil || len(recovery) != 10 {
		t.Fatalf("required policy broke recovery rotation: %v", err)
	}
	for i := 0; i < 5; i++ {
		_, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
		if err != nil || challenge == "" {
			t.Fatalf("lockout attempt %d challenge: %v", i, err)
		}
		if _, _, err := us.FinishLogin(challenge, "invalid"); err == nil {
			t.Fatal("invalid factor accepted")
		}
	}
	if token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); !errors.Is(err, ErrMFABlocked) || token != nil || challenge != "" {
		t.Fatalf("blocked org admin did not fail closed: %v", err)
	}
	if err := us.UnlockMFA(u.Username); err != nil {
		t.Fatal(err)
	}
	if _, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); err != nil || challenge == "" || IsMFAEnrollmentChallenge(challenge) {
		t.Fatalf("unlock did not restore factor login: %v", err)
	}

	other := &model.User{Username: "org-admin-no-key", Password: "password-hash", Role: model.RoleSelfService,
		OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}
	if err := DB.Create(other).Error; err != nil {
		t.Fatal(err)
	}
	t.Setenv("SECRET_ENCRYPTION_KEY", "")
	if token, challenge, err := us.BeginAdminLogin(other, &model.LoginLog{}, nil, 0); !errors.Is(err, ErrMFAEnrollmentUnavailable) || token != nil || challenge != "" {
		t.Fatalf("missing encryption key failed open for org admin: %v", err)
	}
	if token, challenge, err := us.BeginLogin(other, &model.LoginLog{}); !errors.Is(err, ErrMFAEnrollmentRequired) || token != nil || challenge != "" {
		t.Fatalf("native org-admin login failed open without key: %v", err)
	}
}

func TestRequiredOrgAdminMFAExistingSessionRoleAndDisabledOrg(t *testing.T) {
	us, u := mfaTestAccount(t)
	if err := DB.AutoMigrate(&model.Organization{}); err != nil {
		t.Fatal(err)
	}
	org := &model.Organization{Name: "Org", Status: model.OrganizationStatusEnabled}
	if err := DB.Create(org).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(u).Updates(map[string]any{
		"role": model.RoleSelfService, "org_role": model.OrgRoleAdmin,
		"organization_id": org.Id,
	}).Error; err != nil {
		t.Fatal(err)
	}
	setMFAPolicyConfig(t, false, true, false)
	token, _, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{})
	if err != nil || token == nil {
		t.Fatalf("pre-policy login: %v", err)
	}
	Config.App.RequireOrgAdminMFA = true
	global.Config.App.RequireOrgAdminMFA = true
	if got, _, _ := us.InfoByAccessTokenChecked(context.Background(), token.Token); got.Id != 0 {
		t.Fatal("pre-policy org-admin token survived policy enable")
	}
	if err := DB.Model(u).Update("org_role", model.OrgRoleMember).Error; err != nil {
		t.Fatal(err)
	}
	if got, _, _ := us.InfoByAccessTokenChecked(context.Background(), token.Token); got.Id != u.Id {
		t.Fatal("demotion from org_admin did not skip the policy")
	}
	if fresh, _, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); err != nil || fresh == nil {
		t.Fatalf("demoted member login failed: %v", err)
	}
	if err := DB.Model(u).Update("org_role", model.OrgRoleAdmin).Error; err != nil {
		t.Fatal(err)
	}
	if got, _, _ := us.InfoByAccessTokenChecked(context.Background(), token.Token); got.Id != 0 {
		t.Fatal("promotion to org_admin did not require enrollment")
	}
	if err := DB.Model(&model.Organization{}).Where("id = ?", org.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	if token, challenge, err := us.BeginAdminLogin(us.InfoById(u.Id),
		&model.LoginLog{Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeAccount}, nil, 0); !errors.Is(err, ErrOrganizationDisabled) || token != nil || challenge != "" {
		t.Fatalf("disabled org did not take precedence over enrollment: %v", err)
	}
	if token, challenge, err := us.BeginLogin(us.InfoById(u.Id), &model.LoginLog{}); !errors.Is(err, ErrOrganizationDisabled) || token != nil || challenge != "" {
		t.Fatalf("disabled org native login = %v", err)
	}
	if err := DB.Model(&model.Organization{}).Where("id = ?", org.Id).
		Update("status", model.OrganizationStatusEnabled).Error; err != nil {
		t.Fatal(err)
	}
	if token, challenge, err := us.BeginAdminLogin(us.InfoById(u.Id),
		&model.LoginLog{Client: model.LoginLogClientWebAdmin, Type: model.LoginLogTypeAccount}, nil, 0); err != nil || token != nil || !IsMFAEnrollmentChallenge(challenge) {
		t.Fatalf("enabled org did not require org-admin enrollment: token=%t challenge=%q err=%v", token != nil, challenge, err)
	}
}

func TestRequiredMFAEnrollmentChallengeInvalidation(t *testing.T) {
	us, u := mfaTestAccount(t)
	Config.App.RequireAdminMFA = true
	_, challenge, err := us.BeginAdminLogin(u, &model.LoginLog{}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := us.StartRequiredMFA(challenge)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, next, err := us.BeginAdminLogin(u, &model.LoginLog{}, nil, 0)
	if err != nil || next == challenge {
		t.Fatalf("challenge was not rotated: %v", err)
	}
	if _, err := us.EnableRequiredMFA(next, setup.Proof, code); err == nil {
		t.Fatal("old proof accepted for new challenge")
	}
	if _, err := us.StartRequiredMFA(challenge); err == nil {
		t.Fatal("superseded challenge accepted")
	}
	if err := DB.Model(&model.MFAChallenge{}).Where("user_id = ?", u.Id).Update("expires_at", time.Now().Add(-time.Second).Unix()).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := us.StartRequiredMFA(next); err == nil {
		t.Fatal("expired challenge accepted")
	}
}
