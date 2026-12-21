package service

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	gormlogger "gorm.io/gorm/logger"

	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

// licenseTestEnv is one isolated license service over an in-memory database
// with an injectable clock and a captured logger.
type licenseTestEnv struct {
	svc    *LicenseService
	db     *gorm.DB
	now    time.Time
	pub    ed25519.PublicKey
	priv   ed25519.PrivateKey
	logBuf *bytes.Buffer
}

var licenseTestStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func newLicenseTestEnv(t *testing.T) *licenseTestEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.License{}, &model.LicenseActivation{}); err != nil {
		t.Fatalf("migrate license models: %v", err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	previousDB, previousConfig, previousLogger := DB, Config, Logger
	t.Cleanup(func() { DB, Config, Logger = previousDB, previousConfig, previousLogger })

	logBuf := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	Logger = logger
	DB = db
	Config = &config.Config{}
	Config.License.PublicKeys = base64.StdEncoding.EncodeToString(pub)

	env := &licenseTestEnv{
		db:     db,
		now:    licenseTestStart,
		pub:    pub,
		priv:   priv,
		logBuf: logBuf,
	}
	env.svc = &LicenseService{Now: func() time.Time { return env.now }}
	return env
}

// validPayload is a self-hosted payload valid for 30 days from the test clock.
func (e *licenseTestEnv) validPayload() model.LicensePayload {
	return model.LicensePayload{
		Version:       LicenseArtifactVersion,
		LicenseId:     "lic-test-1",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "install-1"},
		Features:      []string{model.LicenseFeatureSSO, model.LicenseFeatureAudit},
		Quotas:        map[string]uint64{model.LicenseQuotaUsers: 10, model.LicenseQuotaManagedDevices: 5},
		IssuedAt:      e.now.Add(-time.Hour).Unix(),
		NotBefore:     e.now.Add(-time.Hour).Unix(),
		ExpiresAt:     e.now.Add(30 * 24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	}
}

// artifact signs payload with the environment's private key. The payload bytes
// are embedded verbatim so the signature covers exactly what the verifier sees.
func (e *licenseTestEnv) artifact(payload model.LicensePayload) string {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return signLicenseArtifact(payloadBytes, e.priv)
}

func signLicenseArtifact(payloadBytes []byte, priv ed25519.PrivateKey) string {
	signature := ed25519.Sign(priv, payloadBytes)
	return `{"payload":` + string(payloadBytes) + `,"signature":"` + base64.StdEncoding.EncodeToString(signature) + `"}`
}

func (e *licenseTestEnv) importValid(t *testing.T, payload model.LicensePayload) model.License {
	t.Helper()
	if err := e.svc.Import(e.artifact(payload)); err != nil {
		t.Fatalf("import: %v", err)
	}
	var row model.License
	if err := e.db.Order("id asc").First(&row).Error; err != nil {
		t.Fatalf("read license: %v", err)
	}
	return row
}

func (e *licenseTestEnv) enableProfile(t *testing.T, profile string) {
	t.Helper()
	if err := e.svc.SetProfile(profile, true); err != nil {
		t.Fatalf("set profile %q: %v", profile, err)
	}
}

func TestParseLicenseArtifactVerification(t *testing.T) {
	env := newLicenseTestEnv(t)
	otherPub, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := env.validPayload()
	artifactText := env.artifact(payload)

	parsed, err := ParseLicenseArtifact([]byte(artifactText), []ed25519.PublicKey{env.pub})
	if err != nil {
		t.Fatalf("valid artifact rejected: %v", err)
	}
	payloadBytes, _ := json.Marshal(payload)
	sum := sha256.Sum256(payloadBytes)
	if parsed.PayloadHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("payload hash = %q, want %q", parsed.PayloadHash, hex.EncodeToString(sum[:]))
	}
	if parsed.Payload.LicenseId != payload.LicenseId {
		t.Fatalf("payload id = %q", parsed.Payload.LicenseId)
	}

	// Key rotation: any configured key may verify.
	if _, err := ParseLicenseArtifact([]byte(artifactText), []ed25519.PublicKey{otherPub, env.pub}); err != nil {
		t.Fatalf("rotated key list rejected valid artifact: %v", err)
	}
	if _, err := ParseLicenseArtifact([]byte(artifactText), []ed25519.PublicKey{otherPub}); !errors.Is(err, ErrLicenseSignature) {
		t.Fatalf("wrong key error = %v, want signature", err)
	}
	if _, err := ParseLicenseArtifact([]byte(artifactText), nil); !errors.Is(err, ErrLicenseNoPublicKey) {
		t.Fatalf("no key error = %v, want no_public_key", err)
	}

	// Tampering with the payload invalidates the signature.
	tampered := strings.Replace(artifactText, "lic-test-1", "lic-test-x", 1)
	if _, err := ParseLicenseArtifact([]byte(tampered), []ed25519.PublicKey{env.pub}); !errors.Is(err, ErrLicenseSignature) {
		t.Fatalf("tampered artifact error = %v, want signature", err)
	}

	// A different key signing the same payload is accepted only if configured.
	otherArtifact := signLicenseArtifact(payloadBytes, otherPriv)
	if _, err := ParseLicenseArtifact([]byte(otherArtifact), []ed25519.PublicKey{env.pub}); !errors.Is(err, ErrLicenseSignature) {
		t.Fatalf("unknown signer error = %v, want signature", err)
	}
	if _, err := ParseLicenseArtifact([]byte(otherArtifact), []ed25519.PublicKey{env.pub, otherPub}); err != nil {
		t.Fatalf("known rotated signer rejected: %v", err)
	}
}

func TestParseLicenseArtifactSignsExactPayloadBytes(t *testing.T) {
	env := newLicenseTestEnv(t)
	compact, err := json.Marshal(env.validPayload())
	if err != nil {
		t.Fatal(err)
	}
	// The verifier must not re-canonicalize: a signature over the compact form
	// does not cover the same object serialized with different whitespace.
	spaced := []byte(strings.Replace(string(compact), `"version":1`, `"version" : 1`, 1))
	if string(spaced) == string(compact) {
		t.Fatal("test payload was not reformatted")
	}
	compactSignature := ed25519.Sign(env.priv, compact)
	spacedSignature := ed25519.Sign(env.priv, spaced)

	makeArtifact := func(payload []byte, signature []byte) string {
		return `{"payload":` + string(payload) + `,"signature":"` + base64.StdEncoding.EncodeToString(signature) + `"}`
	}
	if _, err := ParseLicenseArtifact([]byte(makeArtifact(spaced, spacedSignature)), []ed25519.PublicKey{env.pub}); err != nil {
		t.Fatalf("signature over exact payload bytes rejected: %v", err)
	}
	if _, err := ParseLicenseArtifact([]byte(makeArtifact(spaced, compactSignature)), []ed25519.PublicKey{env.pub}); !errors.Is(err, ErrLicenseSignature) {
		t.Fatalf("re-serialized payload accepted: %v", err)
	}
	parsed, err := ParseLicenseArtifact([]byte(makeArtifact(spaced, spacedSignature)), []ed25519.PublicKey{env.pub})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(spaced)
	if parsed.PayloadHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("payload hash = %q, want hash of the exact signed bytes", parsed.PayloadHash)
	}
}

func TestParseLicenseArtifactUnsupportedVersion(t *testing.T) {
	env := newLicenseTestEnv(t)
	payload := env.validPayload()
	payload.Version = 2
	_, err := ParseLicenseArtifact([]byte(env.artifact(payload)), []ed25519.PublicKey{env.pub})
	if !errors.Is(err, ErrLicenseUnsupportedVersion) {
		t.Fatalf("error = %v, want unsupported_version", err)
	}
}

func TestParseLicenseArtifactBoundedVocabulary(t *testing.T) {
	env := newLicenseTestEnv(t)
	cases := []struct {
		name   string
		mutate func(*model.LicensePayload)
	}{
		{"unknown feature", func(p *model.LicensePayload) { p.Features = []string{"made_up"} }},
		{"duplicate feature", func(p *model.LicensePayload) { p.Features = []string{model.LicenseFeatureSSO, model.LicenseFeatureSSO} }},
		{"unknown quota", func(p *model.LicensePayload) { p.Quotas = map[string]uint64{"made_up": 1} }},
		{"bad scope", func(p *model.LicensePayload) { p.Scope.Type = "galaxy" }},
		{"empty scope identifier", func(p *model.LicensePayload) { p.Scope.Identifier = "" }},
		{"empty license id", func(p *model.LicensePayload) { p.LicenseId = "" }},
		{"expiry before start", func(p *model.LicensePayload) { p.ExpiresAt = p.NotBefore }},
		{"no issued time", func(p *model.LicensePayload) { p.IssuedAt = 0 }},
		{"overflowing expiry", func(p *model.LicensePayload) { p.ExpiresAt = maxLicenseUnixTime + 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := env.validPayload()
			tc.mutate(&payload)
			_, err := ParseLicenseArtifact([]byte(env.artifact(payload)), []ed25519.PublicKey{env.pub})
			if !errors.Is(err, ErrLicenseInvalidClaims) {
				t.Fatalf("error = %v, want invalid_claims", err)
			}
		})
	}
}

func TestParseLicenseArtifactMalformed(t *testing.T) {
	env := newLicenseTestEnv(t)
	valid := env.artifact(env.validPayload())
	signature := strings.SplitN(valid, `"signature":"`, 2)[1]
	signature = strings.TrimSuffix(signature, `"}`)
	payload := env.validPayload()
	payloadBytes, _ := json.Marshal(payload)
	goodSig := base64.StdEncoding.EncodeToString(ed25519.Sign(env.priv, payloadBytes))

	cases := []struct {
		name string
		raw  string
		want error
	}{
		{"empty", "", ErrLicenseMalformed},
		{"garbage", "not json", ErrLicenseMalformed},
		{"array", "[]", ErrLicenseMalformed},
		{"missing signature", `{"payload":` + string(payloadBytes) + `}`, ErrLicenseMalformed},
		{"missing payload", `{"signature":"` + goodSig + `"}`, ErrLicenseMalformed},
		{"unknown outer field", `{"payload":` + string(payloadBytes) + `,"signature":"` + goodSig + `","extra":1}`, ErrLicenseMalformed},
		{"trailing document", valid + `{}`, ErrLicenseMalformed},
		{"duplicate outer key", `{"payload":` + string(payloadBytes) + `,"payload":` + string(payloadBytes) + `,"signature":"` + goodSig + `"}`, ErrLicenseMalformed},
		{"duplicate payload key", `{"payload":{"version":1,"version":1},"signature":"` + goodSig + `"}`, ErrLicenseMalformed},
		{"deep nesting", `{"payload":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `,"signature":"` + goodSig + `"}`, ErrLicenseMalformed},
		{"bad signature base64", `{"payload":` + string(payloadBytes) + `,"signature":"!!!"}`, ErrLicenseSignature},
		{"short signature", `{"payload":` + string(payloadBytes) + `,"signature":"` + base64.StdEncoding.EncodeToString(make([]byte, 10)) + `"}`, ErrLicenseSignature},
		{"empty signature", `{"payload":` + string(payloadBytes) + `,"signature":""}`, ErrLicenseMalformed},
		{"wrong signature", `{"payload":` + string(payloadBytes) + `,"signature":"` + base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)) + `"}`, ErrLicenseSignature},
	}
	if signature == "" {
		t.Fatal("test artifact has no signature")
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseLicenseArtifact([]byte(tc.raw), []ed25519.PublicKey{env.pub})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}

	oversized := make([]byte, MaxLicenseArtifactBytes+1)
	oversized[0] = '{'
	for i := 1; i < len(oversized); i++ {
		oversized[i] = ' '
	}
	if _, err := ParseLicenseArtifact(oversized, []ed25519.PublicKey{env.pub}); !errors.Is(err, ErrLicenseOversized) {
		t.Fatalf("oversized error = %v, want oversized", err)
	}
}

func TestLicenseProfileOffPreservesBehavior(t *testing.T) {
	env := newLicenseTestEnv(t)

	ent := env.svc.Entitlements()
	if ent.Enforced || ent.Pro {
		t.Fatalf("default profile: enforced=%v pro=%v, want false/false", ent.Enforced, ent.Pro)
	}
	if len(ent.Features) != len(model.LicenseFeatureIDs()) {
		t.Fatalf("profile off features = %v, want every known feature", ent.Features)
	}
	for _, id := range model.LicenseFeatureIDs() {
		if !ent.Features[id] || !ent.FeatureEnabled(id) {
			t.Fatalf("profile off does not allow feature %q", id)
		}
	}
	if len(ent.Quotas) != 0 {
		t.Fatalf("profile off quotas = %v, want none", ent.Quotas)
	}
	if status := env.svc.Status(); status.Profile != model.LicenseProfileOff || status.Enforced {
		t.Fatalf("profile off status = %+v", status)
	}

	// An expired stored license must not restrict an installation whose
	// commercial mode is off.
	env.importValid(t, env.validPayload())
	env.now = env.now.Add(365 * 24 * time.Hour)
	ent = env.svc.Entitlements()
	if ent.Enforced || len(ent.Features) != len(model.LicenseFeatureIDs()) {
		t.Fatalf("profile off after expiry: %+v", ent)
	}
}

func TestLicenseLifecycle(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)

	ent := env.svc.Entitlements()
	if !ent.Enforced || ent.Pro || ent.State != model.LicenseStateNotActivated {
		t.Fatalf("no license entitlements = %+v", ent)
	}
	if len(ent.Features) != 0 || ent.FeatureEnabled(model.LicenseFeatureSSO) {
		t.Fatalf("no license grants features: %+v", ent.Features)
	}

	payload := env.validPayload()
	row := env.importValid(t, payload)
	if row.ScopeType != model.LicenseScopeSelfHosted || row.ScopeIdentifier != "install-1" {
		t.Fatalf("stored scope = %+v", row)
	}
	if row.Source != model.LicenseSourceOfflineFile || row.PolicyVersion != "2026.1" || row.ImportedAt != env.now.Unix() {
		t.Fatalf("stored metadata = %+v", row)
	}
	payloadBytes, _ := json.Marshal(payload)
	sum := sha256.Sum256(payloadBytes)
	if row.ArtifactHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("stored artifact hash = %q", row.ArtifactHash)
	}

	ent = env.svc.Entitlements()
	if ent.State != model.LicenseStateValid || !ent.Pro {
		t.Fatalf("valid entitlements = %+v", ent)
	}
	if !ent.FeatureEnabled(model.LicenseFeatureSSO) || ent.FeatureEnabled(model.LicenseFeatureLDAP) {
		t.Fatalf("feature grants = %+v", ent.Features)
	}
	if quota, ok := ent.Quota(model.LicenseQuotaUsers); !ok || quota != 10 {
		t.Fatalf("users quota = %d/%v", quota, ok)
	}

	// Advance notifications: the most urgent crossed threshold is reported.
	env.now = time.Unix(row.ExpiresAt-6*24*3600, 0)
	ent = env.svc.Entitlements()
	if ent.State != model.LicenseStateValid || len(ent.Warnings) != 1 ||
		ent.Warnings[0].Code != "license_expiring" || ent.Warnings[0].Threshold != 7 {
		t.Fatalf("expiry warning = %+v", ent.Warnings)
	}

	// Grace keeps Pro for 14 days after expiry.
	env.now = time.Unix(row.ExpiresAt+2*24*3600, 0)
	ent = env.svc.Entitlements()
	if ent.State != model.LicenseStateGrace || !ent.Pro || !ent.FeatureEnabled(model.LicenseFeatureSSO) {
		t.Fatalf("grace entitlements = %+v", ent)
	}
	if len(ent.Warnings) != 1 || ent.Warnings[0].Code != "license_grace" {
		t.Fatalf("grace warnings = %+v", ent.Warnings)
	}

	// After grace the installation is Free again.
	env.now = time.Unix(row.ExpiresAt+LicenseGracePeriodSeconds+1, 0)
	ent = env.svc.Entitlements()
	if ent.State != model.LicenseStateExpired || ent.Pro || len(ent.Features) != 0 {
		t.Fatalf("expired entitlements = %+v", ent)
	}
	if len(ent.Warnings) != 1 || ent.Warnings[0].Code != "license_expired" {
		t.Fatalf("expired warnings = %+v", ent.Warnings)
	}

	// Renewal is replacement.
	renewed := env.validPayload()
	renewed.LicenseId = "lic-renewed"
	renewed.ExpiresAt = env.now.Add(30 * 24 * time.Hour).Unix()
	renewed.NotBefore = env.now.Add(-time.Hour).Unix()
	renewed.IssuedAt = env.now.Add(-time.Hour).Unix()
	row = env.importValid(t, renewed)
	ent = env.svc.Entitlements()
	if ent.State != model.LicenseStateValid || !ent.Pro || row.LicenseId != "lic-renewed" {
		t.Fatalf("renewed entitlements = %+v row=%+v", ent, row)
	}
}

func TestLicenseClockRollback(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	env.importValid(t, env.validPayload())
	if err := env.svc.Recover(); err != nil {
		t.Fatalf("recover: %v", err)
	}
	var row model.License
	if err := env.db.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.LastSeenAt != env.now.Unix() {
		t.Fatalf("watermark = %d, want %d", row.LastSeenAt, env.now.Unix())
	}

	// A rollback beyond the allowed skew invalidates Pro even inside the
	// validity window.
	env.now = env.now.Add(-time.Hour)
	ent := env.svc.Entitlements()
	if ent.State != model.LicenseStateClockRollback || ent.Pro || len(ent.Features) != 0 {
		t.Fatalf("rollback entitlements = %+v", ent)
	}
	if len(ent.Warnings) != 1 || ent.Warnings[0].Code != "clock_rollback" {
		t.Fatalf("rollback warnings = %+v", ent.Warnings)
	}
	// The license is never deleted.
	var count int64
	env.db.Model(&model.License{}).Count(&count)
	if count != 1 {
		t.Fatalf("license rows after rollback = %d", count)
	}

	// Skew-sized jitter is tolerated.
	env.now = time.Unix(row.LastSeenAt-60, 0)
	if ent = env.svc.Entitlements(); ent.State != model.LicenseStateValid || !ent.Pro {
		t.Fatalf("jitter entitlements = %+v", ent)
	}

	// Grace can never extend past a detected rollback: move the watermark
	// into grace, then roll the clock back into the valid window.
	env.now = time.Unix(row.ExpiresAt+24*3600, 0)
	if err := env.svc.Recover(); err != nil {
		t.Fatalf("recover in grace: %v", err)
	}
	env.now = time.Unix(row.ExpiresAt-24*3600, 0)
	if ent = env.svc.Entitlements(); ent.State != model.LicenseStateClockRollback || ent.Pro {
		t.Fatalf("grace rollback entitlements = %+v", ent)
	}

	// Once the clock catches up, the normal state machine applies again.
	env.now = time.Unix(row.ExpiresAt+2*24*3600, 0)
	if ent = env.svc.Entitlements(); ent.State != model.LicenseStateGrace || !ent.Pro {
		t.Fatalf("caught-up entitlements = %+v", ent)
	}
}

func TestLicenseRestartRecovery(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	row := env.importValid(t, env.validPayload())

	// A forged/stale stored state must never grant Pro: evaluation only
	// trusts the stored fields.
	if err := env.db.Model(&model.License{}).Where("id = ?", row.Id).
		Update("state", model.LicenseStateValid).Error; err != nil {
		t.Fatal(err)
	}
	env.now = time.Unix(row.ExpiresAt+LicenseGracePeriodSeconds+10, 0)
	restarted := &LicenseService{Now: func() time.Time { return env.now }}
	if err := restarted.Recover(); err != nil {
		t.Fatalf("recover: %v", err)
	}
	ent := restarted.Entitlements()
	if ent.State != model.LicenseStateExpired || ent.Pro {
		t.Fatalf("restarted entitlements = %+v", ent)
	}
	var saved model.License
	if err := env.db.First(&saved, row.Id).Error; err != nil {
		t.Fatal(err)
	}
	if saved.State != model.LicenseStateExpired {
		t.Fatalf("recovered stored state = %q, want expired", saved.State)
	}

	// A license row with an unknown/broken state and no usable fields is
	// invalid, not anonymous and not Pro.
	if err := env.db.Model(&model.License{}).Where("id = ?", row.Id).Updates(map[string]any{
		"state":      "something_else",
		"expires_at": 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	restarted = &LicenseService{Now: func() time.Time { return env.now }}
	if ent = restarted.Entitlements(); ent.State != model.LicenseStateInvalid || ent.Pro || !ent.Enforced {
		t.Fatalf("broken license entitlements = %+v", ent)
	}

	// An unknown persisted activation profile fails closed instead of
	// falling back to the unrestricted default. Restore a valid license and
	// change the *existing* activation row: a second row would be ignored by
	// the ordered read and the test would pass for the wrong reason.
	env.importValid(t, env.validPayload())
	if err := env.db.Model(&model.LicenseActivation{}).Where("id > 0").Update("profile", "bogus").Error; err != nil {
		t.Fatal(err)
	}
	// A fresh instance has no cached snapshot from before the update.
	restarted = &LicenseService{Now: func() time.Time { return env.now }}
	ent = restarted.Entitlements()
	if ent.State != model.LicenseStateInvalid || ent.StateReason != "unknown_profile" || ent.Pro || !ent.Enforced {
		t.Fatalf("unknown profile entitlements = %+v", ent)
	}
}

func TestLicenseRevocation(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	row := env.importValid(t, env.validPayload())

	if err := env.svc.Revoke(false); !errors.Is(err, ErrLicenseRevokeConfirm) {
		t.Fatalf("unconfirmed revoke error = %v", err)
	}
	if err := env.svc.Revoke(true); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	ent := env.svc.Entitlements()
	if ent.State != model.LicenseStateRevoked || ent.Pro {
		t.Fatalf("revoked entitlements = %+v", ent)
	}
	var saved model.License
	if err := env.db.First(&saved, row.Id).Error; err != nil {
		t.Fatal(err)
	}
	if saved.RevokedAt == 0 || saved.LastSeenAt < row.LastSeenAt {
		t.Fatalf("revoked row = %+v", saved)
	}

	// Replacing the license clears the revocation.
	renewed := env.validPayload()
	renewed.LicenseId = "lic-after-revoke"
	env.importValid(t, renewed)
	if ent = env.svc.Entitlements(); ent.State != model.LicenseStateValid || !ent.Pro {
		t.Fatalf("post-revoke import entitlements = %+v", ent)
	}
}

func TestLicenseRevokeWithoutLicense(t *testing.T) {
	env := newLicenseTestEnv(t)
	if err := env.svc.Revoke(true); !errors.Is(err, ErrLicenseNotApplied) {
		t.Fatalf("revoke without license error = %v", err)
	}
}

func TestLicenseInvalidImportDoesNotReplaceApplied(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	row := env.importValid(t, env.validPayload())

	tampered := strings.Replace(env.artifact(env.validPayload()), "lic-test-1", "lic-evil", 1)
	if err := env.svc.Import(tampered); !errors.Is(err, ErrLicenseSignature) {
		t.Fatalf("tampered import error = %v", err)
	}
	var saved model.License
	if err := env.db.First(&saved, row.Id).Error; err != nil {
		t.Fatal(err)
	}
	if saved.LicenseId != row.LicenseId || saved.ArtifactHash != row.ArtifactHash {
		t.Fatalf("failed import replaced the applied license: %+v", saved)
	}
	if ent := env.svc.Entitlements(); !ent.Pro {
		t.Fatalf("failed import dropped Pro: %+v", ent)
	}
}

func TestLicenseScopeMustMatchProfile(t *testing.T) {
	env := newLicenseTestEnv(t)
	cloud := env.validPayload()
	cloud.Scope.Type = model.LicenseScopeCloud
	cloud.Scope.Identifier = "account-9"

	// Profile off accepts any scope.
	env.importValid(t, cloud)

	env.enableProfile(t, model.LicenseProfileSelfHosted)
	ent := env.svc.Entitlements()
	if ent.State != model.LicenseStateInvalid || ent.Pro || ent.StateReason != "scope_mismatch" {
		t.Fatalf("scope mismatch entitlements = %+v", ent)
	}

	// Importing a mismatched artifact is rejected while a profile is active.
	cloud.LicenseId = "lic-cloud-2"
	if err := env.svc.Import(env.artifact(cloud)); !errors.Is(err, ErrLicenseScopeMismatch) {
		t.Fatalf("scope mismatch import error = %v", err)
	}
}

func TestLicenseZeroQuotaIsUnset(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	payload := env.validPayload()
	payload.Quotas = map[string]uint64{model.LicenseQuotaUsers: 0, model.LicenseQuotaRelayChannels: 7}
	env.importValid(t, payload)

	ent := env.svc.Entitlements()
	if _, ok := ent.Quota(model.LicenseQuotaUsers); ok {
		t.Fatalf("zero quota treated as a limit: %+v", ent.Quotas)
	}
	if quota, ok := ent.Quota(model.LicenseQuotaRelayChannels); !ok || quota != 7 {
		t.Fatalf("relay quota = %d/%v", quota, ok)
	}
	if !strings.Contains(env.logBuf.String(), "license quota") || !strings.Contains(env.logBuf.String(), "users") || !strings.Contains(env.logBuf.String(), "treated as unset") {
		t.Fatalf("zero quota warning missing from log: %s", env.logBuf.String())
	}
}

func TestLicenseProfileChangeRequiresConfirmation(t *testing.T) {
	env := newLicenseTestEnv(t)
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, false); !errors.Is(err, ErrLicenseProfileConfirm) {
		t.Fatalf("unconfirmed profile error = %v", err)
	}
	if err := env.svc.SetProfile("bogus", true); !errors.Is(err, ErrLicenseProfileInvalid) {
		t.Fatalf("invalid profile error = %v", err)
	}
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("confirmed profile: %v", err)
	}
	if err := env.svc.SetProfile(model.LicenseProfileOff, false); err != nil {
		t.Fatalf("disabling profile: %v", err)
	}
	if ent := env.svc.Entitlements(); ent.Enforced {
		t.Fatalf("profile off still enforced: %+v", ent)
	}
}

func TestLicensePublicKeyConfiguration(t *testing.T) {
	env := newLicenseTestEnv(t)
	Config.License.PublicKeys = "not-base64"
	if err := env.svc.Import(env.artifact(env.validPayload())); !errors.Is(err, ErrLicenseKeyConfig) {
		t.Fatalf("invalid configured key error = %v", err)
	}
	Config.License.PublicKeys = ""
	if err := env.svc.Import(env.artifact(env.validPayload())); !errors.Is(err, ErrLicenseNoPublicKey) {
		t.Fatalf("missing key error = %v", err)
	}
}

func TestLicenseLogsAndResponsesContainNoArtifactContent(t *testing.T) {
	env := newLicenseTestEnv(t)
	payload := env.validPayload()
	payload.LicenseId = "SECRET-LICENSE-MARKER"
	artifactText := env.artifact(payload)
	if err := env.svc.Import(artifactText); err != nil {
		t.Fatalf("import: %v", err)
	}
	signature := strings.SplitN(artifactText, `"signature":"`, 2)[1]
	signature = strings.TrimSuffix(signature, `"}`)
	tampered := strings.Replace(artifactText, "SECRET-LICENSE-MARKER", "SECRET-TAMPER-MARKER", 1)
	if err := env.svc.Import(tampered); err == nil {
		t.Fatal("tampered import unexpectedly succeeded")
	}

	logs := env.logBuf.String()
	for _, secret := range []string{"SECRET-LICENSE-MARKER", "SECRET-TAMPER-MARKER", signature, base64.StdEncoding.EncodeToString(env.pub)} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log leaked artifact material %q: %s", secret, logs)
		}
	}

	body, err := json.Marshal(env.svc.Status())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{signature, `"signature"`, `"payload"`} {
		if bytes.Contains(body, []byte(secret)) {
			t.Fatalf("status response leaked %q: %s", secret, body)
		}
	}
	if !bytes.Contains(body, []byte(`"artifact_hash"`)) {
		t.Fatalf("status response is missing the applied hash: %s", body)
	}
}

func TestLicenseEntitlementsConcurrent(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	env.importValid(t, env.validPayload())

	const goroutines = 32
	const iterations = 50
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				ent := env.svc.Entitlements()
				if !ent.Pro || ent.State != model.LicenseStateValid {
					t.Errorf("concurrent entitlements = %+v", ent)
					return
				}
				if !ent.FeatureEnabled(model.LicenseFeatureSSO) {
					t.Errorf("concurrent feature missing")
					return
				}
				_ = env.svc.Status()
			}
		}()
	}
	wg.Wait()
}

// The expiry warnings are logged at startup and state changes, once per
// distinct set, instead of existing only in the admin UI.
func TestRecoverLogsLicenseWarningsOnce(t *testing.T) {
	env := newLicenseTestEnv(t)
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	payload := env.validPayload()
	payload.ExpiresAt = env.now.Add(10 * 24 * time.Hour).Unix()
	env.importValid(t, payload)
	// Simulate a fresh process: Import already logged this warning set.
	env.svc.lastWarnings = ""
	env.logBuf.Reset()

	if err := env.svc.Recover(); err != nil {
		t.Fatal(err)
	}
	logged := env.logBuf.String()
	if !strings.Contains(logged, "license warning") || !strings.Contains(logged, "license_expiring") {
		t.Fatalf("startup did not log the expiry warning: %s", logged)
	}
	env.logBuf.Reset()
	if err := env.svc.Recover(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(env.logBuf.String(), "license warning") {
		t.Fatalf("identical warning logged twice: %s", env.logBuf.String())
	}
}

// The admin status exposes the effective relay caps read-only, after the Free
// quota override, so the license page can show what the relay actually gets.
func TestStatusReportsEffectiveRelayCaps(t *testing.T) {
	env := newLicenseTestEnv(t)
	Config.License.Relay = config.LicenseRelay{
		FreeChannels:      2,
		FreeBandwidthMbps: 5,
		ProBandwidthMbps:  32,
	}
	status := env.svc.Status()
	if status.RelayCaps != (LicenseRelayCaps{FreeChannels: 2, FreeBandwidthMbps: 5, ProBandwidthMbps: 32}) {
		t.Fatalf("relay caps = %+v", status.RelayCaps)
	}
	// An explicit Free quota relay_channels entry is the effective Free cap.
	Config.License.FreeQuotas = map[string]uint64{model.LicenseQuotaRelayChannels: 4}
	if got := env.svc.Status().RelayCaps.FreeChannels; got != 4 {
		t.Fatalf("free relay channels = %d, want the free-quotas override 4", got)
	}
}
