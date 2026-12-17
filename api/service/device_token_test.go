package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// newDeviceTokenTestDB opens an isolated SQLite database and wires the
// service globals the token paths use.
func newDeviceTokenTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "device-token.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.ServerAudit{}, &model.DeviceApiToken{}, &model.DeviceDeployment{}); err != nil {
		t.Fatalf("migrate device token tables: %v", err)
	}
	previousDB, previousServices, previousLogger, previousNow := DB, AllService, Logger, deviceTokenNow
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	DB = db
	Logger = logger
	AllService = &Service{DeviceTokenService: &DeviceTokenService{}}
	deviceTokenNow = time.Now
	t.Cleanup(func() {
		DB, AllService, Logger, deviceTokenNow = previousDB, previousServices, previousLogger, previousNow
	})
	return db
}

func deviceTokenOperator() *model.User {
	return &model.User{IdModel: model.IdModel{Id: 7}, Username: "operator"}
}

func loadDeviceTokenAudits(t *testing.T, db *gorm.DB) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := db.Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("load audit rows: %v", err)
	}
	return rows
}

func mustCreateDeviceToken(t *testing.T, name string, scopes []string, expiresAt int64) (*model.DeviceApiToken, string) {
	t.Helper()
	token, secret, err := AllService.DeviceTokenService.Create(name, scopes, expiresAt, deviceTokenOperator())
	if err != nil {
		t.Fatalf("create device token: %v", err)
	}
	return token, secret
}

// TestDeviceTokenCreateReturnsSecretOnceAndStoresOnlyHash pins the write
// boundary: the secret exists only in the return value, the row carries its
// SHA-256 hex digest, and no response or audit field carries either.
func TestDeviceTokenCreateReturnsSecretOnceAndStoresOnlyHash(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	token, secret := mustCreateDeviceToken(t, "deploy", []string{
		model.DeviceTokenScopeDevicesWrite, model.DeviceTokenScopeDevicesRead,
	}, 0)

	if !strings.HasPrefix(secret, model.DeviceTokenPrefix) {
		t.Fatalf("secret %q does not carry the device token prefix", secret)
	}
	if token.Scopes != "devices:read,devices:write" {
		t.Fatalf("stored scopes = %q, want canonical sorted values", token.Scopes)
	}

	var stored model.DeviceApiToken
	if err := db.First(&stored, token.Id).Error; err != nil {
		t.Fatalf("load stored token: %v", err)
	}
	sum := sha256.Sum256([]byte(secret))
	wantHash := hex.EncodeToString(sum[:])
	if stored.TokenHash != wantHash {
		t.Fatalf("stored hash = %q, want the SHA-256 hex of the secret", stored.TokenHash)
	}
	if stored.TokenHash == secret || strings.Contains(stored.TokenHash, secret) {
		t.Fatal("stored row contains the plaintext secret")
	}
	if len(stored.TokenHash) != model.DeviceTokenHashHexLength {
		t.Fatalf("stored hash length = %d, want %d", len(stored.TokenHash), model.DeviceTokenHashHexLength)
	}

	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("marshal stored token: %v", err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), stored.TokenHash) {
		t.Fatalf("token JSON exposed the secret or hash: %s", raw)
	}

	_, secondSecret := mustCreateDeviceToken(t, "deploy-2", []string{model.DeviceTokenScopeDevicesRead}, 0)
	if secondSecret == secret {
		t.Fatal("two creations returned the same secret")
	}

	audits := loadDeviceTokenAudits(t, db)
	if len(audits) != 2 {
		t.Fatalf("audit rows = %d, want one per creation", len(audits))
	}
	for _, row := range audits {
		if row.Action != model.ServerAuditActionDeviceTokenCreate || row.Result != model.ServerAuditResultSuccess {
			t.Fatalf("unexpected audit row: action=%q result=%q", row.Action, row.Result)
		}
		if row.OperatorUserId != 7 || row.OperatorName != "operator" {
			t.Fatalf("audit operator = %d/%q, want the creating administrator", row.OperatorUserId, row.OperatorName)
		}
		for _, value := range []string{row.Action, row.ObjectId, row.Result, row.Context} {
			if strings.Contains(value, secret) || strings.Contains(value, stored.TokenHash) {
				t.Fatalf("audit field %q leaked the secret or hash", value)
			}
		}
	}
}

// An expiry that has already passed (or is exactly now) would create an
// immediately dead token: it is rejected before any row or audit is written.
// A future expiry stays accepted.
func TestDeviceTokenCreateRejectsPastExpiry(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	base := time.Unix(1_700_000_000, 0)
	deviceTokenNow = func() time.Time { return base }

	for _, expiresAt := range []int64{base.Unix() - 1, base.Unix()} {
		if _, _, err := AllService.DeviceTokenService.Create(
			"deploy", []string{model.DeviceTokenScopeDevicesRead}, expiresAt, deviceTokenOperator(),
		); !errors.Is(err, ErrDeviceTokenExpiryInvalid) {
			t.Fatalf("expires_at %d error = %v, want ErrDeviceTokenExpiryInvalid", expiresAt, err)
		}
	}
	if count := countAuditRows(t, db, &model.DeviceApiToken{}); count != 0 {
		t.Fatalf("token rows = %d, want none for a rejected expiry", count)
	}
	if audits := loadDeviceTokenAudits(t, db); len(audits) != 0 {
		t.Fatalf("audit rows = %+v, want none for a rejected expiry", audits)
	}

	if _, _, err := AllService.DeviceTokenService.Create(
		"deploy", []string{model.DeviceTokenScopeDevicesRead}, base.Unix()+1, deviceTokenOperator(),
	); err != nil {
		t.Fatalf("future expiry rejected: %v", err)
	}
}

// TestDeviceTokenOperationsNeverLogSecrets captures the service logger across
// create, authenticate (valid and unknown) and revoke: neither the secret nor
// the stored hash may appear.
func TestDeviceTokenOperationsNeverLogSecrets(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	var logs bytes.Buffer
	logger := logrus.New()
	logger.SetOutput(&logs)
	Logger = logger
	base := time.Unix(1_700_000_000, 0)
	deviceTokenNow = func() time.Time { return base }

	token, secret := mustCreateDeviceToken(t, "deploy", []string{model.DeviceTokenScopeDevicesRead}, 0)
	if _, _, err := AllService.DeviceTokenService.Authenticate(secret); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(model.DeviceTokenPrefix + "unknown"); !errors.Is(err, ErrDeviceTokenInvalid) {
		t.Fatalf("unknown authenticate = %v, want %v", err, ErrDeviceTokenInvalid)
	}
	if err := AllService.DeviceTokenService.Revoke(token.Id, deviceTokenOperator()); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	var stored model.DeviceApiToken
	if err := db.First(&stored, token.Id).Error; err != nil {
		t.Fatalf("load token: %v", err)
	}
	output := logs.String()
	if strings.Contains(output, secret) {
		t.Fatalf("log output contains the secret: %s", output)
	}
	if strings.Contains(output, stored.TokenHash) {
		t.Fatalf("log output contains the stored hash: %s", output)
	}
}

func TestDeviceTokenAuthenticate(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	base := time.Unix(1_700_000_000, 0)
	deviceTokenNow = func() time.Time { return base }
	token, secret := mustCreateDeviceToken(t, "deploy", []string{model.DeviceTokenScopeDevicesRead}, 0)

	got, scopes, err := AllService.DeviceTokenService.Authenticate(secret)
	if err != nil {
		t.Fatalf("authenticate valid token: %v", err)
	}
	if got.Id != token.Id || len(scopes) != 1 || scopes[0] != model.DeviceTokenScopeDevicesRead {
		t.Fatalf("authenticated token = %d scopes=%v, want row %d with devices:read", got.Id, scopes, token.Id)
	}

	for _, tc := range []struct {
		name   string
		secret string
		want   error
	}{
		{"unknown", model.DeviceTokenPrefix + "unknown", ErrDeviceTokenInvalid},
		{"user session token", "user-session-token", ErrDeviceTokenInvalid},
		{"empty", "", ErrDeviceTokenInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := AllService.DeviceTokenService.Authenticate(tc.secret); !errors.Is(err, tc.want) {
				t.Fatalf("Authenticate() error = %v, want %v", err, tc.want)
			}
		})
	}

	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
		Update("expires_at", base.Unix()).Error; err != nil {
		t.Fatalf("expire token: %v", err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secret); !errors.Is(err, ErrDeviceTokenExpired) {
		t.Fatalf("expired token error = %v, want %v", err, ErrDeviceTokenExpired)
	}

	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
		Updates(map[string]any{"expires_at": 0, "revoked_at": base.Unix()}).Error; err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secret); !errors.Is(err, ErrDeviceTokenRevoked) {
		t.Fatalf("revoked token error = %v, want %v", err, ErrDeviceTokenRevoked)
	}
}

// TestDeviceTokenLastUsedThrottled pins that authentication refreshes the
// usage instant at most once per throttle interval.
func TestDeviceTokenLastUsedThrottled(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	base := time.Unix(1_700_000_000, 0)
	deviceTokenNow = func() time.Time { return base }
	token, secret := mustCreateDeviceToken(t, "deploy", []string{model.DeviceTokenScopeDevicesRead}, 0)

	lastUsed := func() int64 {
		t.Helper()
		var stored model.DeviceApiToken
		if err := db.First(&stored, token.Id).Error; err != nil {
			t.Fatalf("load token: %v", err)
		}
		return stored.LastUsedAt
	}

	if _, _, err := AllService.DeviceTokenService.Authenticate(secret); err != nil {
		t.Fatalf("first authenticate: %v", err)
	}
	if got := lastUsed(); got != base.Unix() {
		t.Fatalf("last_used_at = %d, want %d after first use", got, base.Unix())
	}

	deviceTokenNow = func() time.Time { return base.Add(time.Minute) }
	if _, _, err := AllService.DeviceTokenService.Authenticate(secret); err != nil {
		t.Fatalf("second authenticate: %v", err)
	}
	if got := lastUsed(); got != base.Unix() {
		t.Fatalf("last_used_at = %d, want the throttled %d", got, base.Unix())
	}

	deviceTokenNow = func() time.Time { return base.Add(DeviceTokenLastUsedThrottle) }
	if _, _, err := AllService.DeviceTokenService.Authenticate(secret); err != nil {
		t.Fatalf("third authenticate: %v", err)
	}
	want := base.Add(DeviceTokenLastUsedThrottle).Unix()
	if got := lastUsed(); got != want {
		t.Fatalf("last_used_at = %d, want %d after the throttle window", got, want)
	}
}

func TestDeviceTokenListIsSafeAndPaged(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	secrets := make([]string, 0, 3)
	for _, name := range []string{"one", "two", "three"} {
		_, secret := mustCreateDeviceToken(t, name, []string{model.DeviceTokenScopeDevicesRead}, 0)
		secrets = append(secrets, secret)
	}
	var hashes []string
	if err := db.Model(&model.DeviceApiToken{}).Pluck("token_hash", &hashes).Error; err != nil {
		t.Fatalf("load hashes: %v", err)
	}

	res, err := AllService.DeviceTokenService.List(1, 2)
	if err != nil {
		t.Fatalf("list device tokens: %v", err)
	}
	if res.Total != 3 || res.Page != 1 || res.PageSize != 2 || len(res.DeviceApiTokens) != 2 {
		t.Fatalf("list = total %d page %d size %d rows %d, want 3/1/2/2",
			res.Total, res.Page, res.PageSize, len(res.DeviceApiTokens))
	}
	safe, err := json.Marshal(res.Safe())
	if err != nil {
		t.Fatalf("marshal safe list: %v", err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal stored list: %v", err)
	}
	for _, output := range []string{string(safe), string(raw)} {
		for _, value := range append(append([]string{}, secrets...), hashes...) {
			if strings.Contains(output, value) {
				t.Fatalf("list output exposed a secret or hash: %s", output)
			}
		}
	}

	effective, err := AllService.DeviceTokenService.List(0, 0)
	if err != nil {
		t.Fatalf("list defaults: %v", err)
	}
	if effective.Page != 1 || effective.PageSize != 10 {
		t.Fatalf("default page = %d/%d, want 1/10", effective.Page, effective.PageSize)
	}
	capped, err := AllService.DeviceTokenService.List(1, 1000)
	if err != nil {
		t.Fatalf("list capped: %v", err)
	}
	if capped.PageSize != 100 {
		t.Fatalf("page size = %d, want the 100 cap", capped.PageSize)
	}
}

func TestDeviceTokenRevokeIsAuditedAndIdempotent(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	base := time.Unix(1_700_000_000, 0)
	deviceTokenNow = func() time.Time { return base }
	token, secret := mustCreateDeviceToken(t, "deploy", []string{model.DeviceTokenScopeDevicesRead}, 0)

	if err := AllService.DeviceTokenService.Revoke(token.Id, deviceTokenOperator()); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	var stored model.DeviceApiToken
	if err := db.First(&stored, token.Id).Error; err != nil {
		t.Fatalf("load token: %v", err)
	}
	if stored.RevokedAt != base.Unix() {
		t.Fatalf("revoked_at = %d, want %d", stored.RevokedAt, base.Unix())
	}
	if _, _, err := AllService.DeviceTokenService.Authenticate(secret); !errors.Is(err, ErrDeviceTokenRevoked) {
		t.Fatalf("authenticate after revoke = %v, want %v", err, ErrDeviceTokenRevoked)
	}

	if err := AllService.DeviceTokenService.Revoke(token.Id, deviceTokenOperator()); err != nil {
		t.Fatalf("second revoke: %v", err)
	}
	audits := loadDeviceTokenAudits(t, db)
	if len(audits) != 2 {
		t.Fatalf("audit rows = %d, want create + one revoke", len(audits))
	}
	if audits[1].Action != model.ServerAuditActionDeviceTokenRevoke ||
		audits[1].Result != model.ServerAuditResultSuccess ||
		audits[1].ObjectId != strconv.FormatUint(uint64(token.Id), 10) {
		t.Fatalf("unexpected revoke audit row: %+v", audits[1])
	}

	if err := AllService.DeviceTokenService.Revoke(token.Id+100, deviceTokenOperator()); !errors.Is(err, ErrDeviceTokenNotFound) {
		t.Fatalf("revoke unknown = %v, want %v", err, ErrDeviceTokenNotFound)
	}
	if got := len(loadDeviceTokenAudits(t, db)); got != 2 {
		t.Fatalf("audit rows = %d after a rejected revoke, want 2", got)
	}
}

// TestDeviceTokenRevokeConcurrentAuditsOnce simulates a competing revoke that
// commits between this call's row read and its conditional update: only the
// revoke that actually changes the row may audit success.
func TestDeviceTokenRevokeConcurrentAuditsOnce(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	base := time.Unix(1_700_000_000, 0)
	deviceTokenNow = func() time.Time { return base }
	token, _ := mustCreateDeviceToken(t, "deploy", []string{model.DeviceTokenScopeDevicesRead}, 0)

	// The competing revoke lands in the read/update window, the exact race two
	// simultaneous requests can hit.
	competingAt := base.Unix() + 10
	fired := false
	if err := db.Callback().Update().Before("gorm:update").Register("test:simulate_concurrent_revoke", func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if fired || table != "device_api_tokens" {
			return
		}
		fired = true
		if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
			"UPDATE device_api_tokens SET revoked_at = ? WHERE id = ?", competingAt, token.Id); err != nil {
			t.Errorf("simulate concurrent revoke: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	if err := AllService.DeviceTokenService.Revoke(token.Id, deviceTokenOperator()); err != nil {
		t.Fatalf("revoke during a concurrent revoke: %v", err)
	}
	if !fired {
		t.Fatal("the simulated competing revoke did not run")
	}
	var stored model.DeviceApiToken
	if err := db.First(&stored, token.Id).Error; err != nil {
		t.Fatalf("load token: %v", err)
	}
	if stored.RevokedAt != competingAt {
		t.Fatalf("revoked_at = %d, want the competing %d kept", stored.RevokedAt, competingAt)
	}
	audits := loadDeviceTokenAudits(t, db)
	if len(audits) != 1 {
		t.Fatalf("audit rows = %d, want only the create: a revoke that changed no row must not audit success", len(audits))
	}
	if audits[0].Action != model.ServerAuditActionDeviceTokenCreate {
		t.Fatalf("unexpected audit row: %+v", audits[0])
	}
}

func TestDeviceTokenCreateValidation(t *testing.T) {
	db := newDeviceTokenTestDB(t)
	cases := []struct {
		name      string
		tokenName string
		scopes    []string
		expiresAt int64
		want      error
	}{
		{"empty name", "", []string{model.DeviceTokenScopeDevicesRead}, 0, ErrDeviceTokenNameInvalid},
		{"blank name", "   ", []string{model.DeviceTokenScopeDevicesRead}, 0, ErrDeviceTokenNameInvalid},
		{"overlong name", strings.Repeat("a", model.DeviceTokenNameMaxBytes+1), []string{model.DeviceTokenScopeDevicesRead}, 0, ErrDeviceTokenNameInvalid},
		{"no scopes", "deploy", nil, 0, ErrDeviceTokenScopeInvalid},
		{"unknown scope", "deploy", []string{"devices:admin"}, 0, ErrDeviceTokenScopeInvalid},
		{"negative expiry", "deploy", []string{model.DeviceTokenScopeDevicesRead}, -1, ErrDeviceTokenExpiryInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := AllService.DeviceTokenService.Create(tc.tokenName, tc.scopes, tc.expiresAt, deviceTokenOperator()); !errors.Is(err, tc.want) {
				t.Fatalf("Create() error = %v, want %v", err, tc.want)
			}
		})
	}
	var count int64
	if err := db.Model(&model.DeviceApiToken{}).Count(&count).Error; err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if count != 0 {
		t.Fatalf("tokens = %d after rejected requests, want none", count)
	}
	if audits := loadDeviceTokenAudits(t, db); len(audits) != 0 {
		t.Fatalf("audit rows = %d after rejected requests, want none", len(audits))
	}
}
