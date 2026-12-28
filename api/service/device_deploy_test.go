package service

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"log/slog"

	"rustdesk-server/api/model"
)

// fakeDeployLookup is the HBBS point-read seam for the deployment tests: it
// never needs a real HBBS process.
type fakeDeployLookup struct {
	registrations map[string]PeerRegistration
	receipts      map[string]string
	err           error
	receiptErr    error
	calls         int
	receiptCalls  int
	before        func()
}

func (f *fakeDeployLookup) GetRegistrationById(id string) (*PeerRegistration, error) {
	f.calls++
	if f.before != nil {
		f.before()
	}
	if f.err != nil {
		return nil, f.err
	}
	registration, ok := f.registrations[id]
	if !ok {
		return nil, ErrPeerNotFound
	}
	return &registration, nil
}

func (f *fakeDeployLookup) GetDeployReceiptByGuid(guid string) (string, error) {
	f.receiptCalls++
	if f.receiptErr != nil {
		return "", f.receiptErr
	}
	receipt, ok := f.receipts[guid]
	if !ok {
		return "", ErrPeerNotFound
	}
	return receipt, nil
}

func testDeployReceipt(t *testing.T, guid string, orgID uint) string {
	t.Helper()
	receipt, err := buildDeployReceipt(guid, model.DeviceDeployment{
		RowId: 1, Id: "receipt-fixture", UuidHex: deployUuidHex(0x40), PkHex: deployPkHex(0x40),
		TokenId: 1, OrganizationId: orgID, ExpiresAt: 1,
	}, 1)
	if err != nil {
		t.Fatalf("build test deploy receipt: %v", err)
	}
	return receipt
}

func (f *fakeDeployLookup) grantDeployReceipt(t *testing.T, guid string, orgID uint) string {
	t.Helper()
	if f.receipts == nil {
		f.receipts = map[string]string{}
	}
	receipt := testDeployReceipt(t, guid, orgID)
	f.receipts[guid] = receipt
	return receipt
}

func (f *fakePeerClaimLookup) grantDeployReceipt(t *testing.T, guid string, orgID uint) string {
	t.Helper()
	if f.receipts == nil {
		f.receipts = map[string]string{}
	}
	receipt := testDeployReceipt(t, guid, orgID)
	f.receipts[guid] = receipt
	return receipt
}

// newDeviceDeployTestDB opens an isolated SQLite database and wires the service
// globals the deployment paths use.
func newDeviceDeployTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "device-deploy.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.AccessPolicy{}, &model.DeviceDeployment{}, &model.ServerAudit{}, &model.DeviceApiToken{},
	); err != nil {
		t.Fatalf("migrate deployment tables: %v", err)
	}
	previousDB, previousServices, previousLogger, previousNow := DB, AllService, Logger, deviceDeployNow
	logger := slog.New(slog.DiscardHandler)
	DB = db
	Logger = logger
	AllService = &Service{
		AccessService:           &AccessService{},
		DeviceDeploymentService: &DeviceDeploymentService{},
		DeviceTokenService:      &DeviceTokenService{},
	}
	deviceDeployNow = time.Now
	t.Cleanup(func() {
		DB, AllService, Logger, deviceDeployNow = previousDB, previousServices, previousLogger, previousNow
	})
	return db
}

func fixDeviceDeployNow(t *testing.T, at time.Time) {
	t.Helper()
	deviceDeployNow = func() time.Time { return at }
}

func deployUuidBytes(seed byte) []byte {
	b := make([]byte, 16)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func deployUuidHex(seed byte) string { return hex.EncodeToString(deployUuidBytes(seed)) }
func deployUuidBase64(seed byte) string {
	return base64.StdEncoding.EncodeToString(deployUuidBytes(seed))
}

func deployPkBytes(seed byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func deployPkHex(seed byte) string {
	return hex.EncodeToString(deployPkBytes(seed))
}

func deployPkBase64(seed byte) string {
	return base64.StdEncoding.EncodeToString(deployPkBytes(seed))
}

func deployToken(id uint) *model.DeviceApiToken {
	return &model.DeviceApiToken{IdModel: model.IdModel{Id: id}}
}

// seedDeployToken stores (once) one active device API token with the explicit
// id a deploy test presents. The deployment upsert re-checks that row inside
// its transaction, so a test that reaches it needs the row to exist.
func seedDeployToken(t *testing.T, db *gorm.DB, id uint) *model.DeviceApiToken {
	t.Helper()
	var token model.DeviceApiToken
	if err := db.Where("id = ?", id).Limit(1).Find(&token).Error; err != nil {
		t.Fatalf("load deploy token %d: %v", id, err)
	}
	if token.Id != 0 {
		return &token
	}
	token = model.DeviceApiToken{
		IdModel:   model.IdModel{Id: id},
		Name:      fmt.Sprintf("deploy-token-%d", id),
		TokenHash: fmt.Sprintf("%064x", id),
		Scopes:    model.DeviceTokenScopeDevicesWrite,
	}
	if err := db.Create(&token).Error; err != nil {
		t.Fatalf("seed deploy token %d: %v", id, err)
	}
	return &token
}

func seedDeployPolicy(t *testing.T, db *gorm.DB, require bool) {
	t.Helper()
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: require,
	}).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
}

func countDeployments(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.DeviceDeployment{}).Count(&count).Error; err != nil {
		t.Fatalf("count deployments: %v", err)
	}
	return count
}

func loadDeployment(t *testing.T, db *gorm.DB, id string) model.DeviceDeployment {
	t.Helper()
	var row model.DeviceDeployment
	if err := db.Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("load deployment %q: %v", id, err)
	}
	return row
}

func loadDeployAudits(t *testing.T, db *gorm.DB) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := db.Where("action = ?", model.ServerAuditActionDeviceDeploy).
		Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("load deploy audits: %v", err)
	}
	return rows
}

// TestDeployInvalidInput pins the stock body validation: a malformed id, UUID
// or public key is INVALID_INPUT and writes no deployment row.
func TestDeployInvalidInput(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	seedDeployPolicy(t, db, true)
	lookup := &fakeDeployLookup{}
	validId, validUuid, validPk := "peer-1", deployUuidBase64(1), deployPkBase64(1)

	cases := []struct {
		name string
		id   string
		uuid string
		pk   string
	}{
		{"empty id", "", validUuid, validPk},
		{"id with a space", "peer 1", validUuid, validPk},
		{"id with a slash", "peer/1", validUuid, validPk},
		{"overlong id", strings.Repeat("a", 129), validUuid, validPk},
		{"empty uuid", validId, "", validPk},
		{"undecodable uuid", validId, "not-a-uuid!", validPk},
		{"empty pk", validId, validUuid, ""},
		{"pk not base64", validId, validUuid, "!!!"},
		{"pk too short", validId, validUuid, base64.StdEncoding.EncodeToString(make([]byte, 31))},
		{"pk too long", validId, validUuid, base64.StdEncoding.EncodeToString(make([]byte, 33))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AllService.DeviceDeploymentService.Deploy(
				tc.id, tc.uuid, tc.pk, deployToken(5), lookup,
			); got != DeviceDeployResultInvalidInput {
				t.Fatalf("Deploy() = %q, want %q", got, DeviceDeployResultInvalidInput)
			}
		})
	}
	if got := countDeployments(t, db); got != 0 {
		t.Fatalf("deployments = %d after invalid requests, want none", got)
	}
	if lookup.calls != 0 {
		t.Fatalf("HBBS lookup called %d times for invalid input, want none", lookup.calls)
	}
}

// TestDeployRegistrationDecidesIdentity pins the HBBS registration rule: an
// existing registration with the same UUID and key is an idempotent OK, any
// difference is ID_TAKEN, and an unavailable HBBS is SERVER_ERROR.
func TestDeployRegistrationDecidesIdentity(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	// The gate is off: the registration check comes first.
	id := "peer-1"
	registration := PeerRegistration{
		Guid: strings.Repeat("0a", 16), Id: id, Uuid: deployUuidHex(1), Pk: deployPkHex(1),
	}
	lookup := &fakeDeployLookup{registrations: map[string]PeerRegistration{id: registration}}

	if got := AllService.DeviceDeploymentService.Deploy(
		id, deployUuidBase64(1), deployPkBase64(1), deployToken(5), lookup,
	); got != DeviceDeployResultOK {
		t.Fatalf("matching registration = %q, want OK", got)
	}
	if got := countDeployments(t, db); got != 0 {
		t.Fatalf("deployments = %d after a matching registration, want none", got)
	}
	if got := AllService.DeviceDeploymentService.Deploy(
		id, deployUuidBase64(2), deployPkBase64(1), deployToken(5), lookup,
	); got != DeviceDeployResultIDTaken {
		t.Fatalf("different uuid = %q, want ID_TAKEN", got)
	}
	if got := AllService.DeviceDeploymentService.Deploy(
		id, deployUuidBase64(1), deployPkBase64(2), deployToken(5), lookup,
	); got != DeviceDeployResultIDTaken {
		t.Fatalf("different pk = %q, want ID_TAKEN", got)
	}

	broken := &fakeDeployLookup{err: ErrPeerCommandFailed}
	if got := AllService.DeviceDeploymentService.Deploy(
		"peer-2", deployUuidBase64(1), deployPkBase64(1), deployToken(5), broken,
	); got != DeviceDeployResultServerError {
		t.Fatalf("unavailable HBBS = %q, want SERVER_ERROR", got)
	}
}

// TestDeployNotEnabledWritesNothing pins the off mode: without RequireDeployment
// a stock deploy is answered NOT_ENABLED and no registration side effect (a
// deployment row) is written.
func TestDeployNotEnabledWritesNothing(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	lookup := &fakeDeployLookup{}
	// No policy row: the zero policy has the gate off.
	if got := AllService.DeviceDeploymentService.Deploy(
		"peer-1", deployUuidBase64(1), deployPkBase64(1), deployToken(5), lookup,
	); got != DeviceDeployResultNotEnabled {
		t.Fatalf("absent policy = %q, want NOT_ENABLED", got)
	}
	seedDeployPolicy(t, db, false)
	if got := AllService.DeviceDeploymentService.Deploy(
		"peer-1", deployUuidBase64(1), deployPkBase64(1), deployToken(5), lookup,
	); got != DeviceDeployResultNotEnabled {
		t.Fatalf("disabled gate = %q, want NOT_ENABLED", got)
	}
	if got := countDeployments(t, db); got != 0 {
		t.Fatalf("deployments = %d with the gate off, want none", got)
	}
}

// TestDeployUpsertsOneRowPerId pins the row lifecycle: one row per peer id, an
// idempotent same tuple, ID_TAKEN for a different unconsumed tuple, and a
// replacement (with a fresh bounded expiry and a reset consumption) once the
// row is expired or consumed.
func TestDeployUpsertsOneRowPerId(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	lookup := &fakeDeployLookup{}
	deploy := func(uuidSeed, pkSeed byte, tokenId uint) DeviceDeployResult {
		t.Helper()
		seedDeployToken(t, db, tokenId)
		return AllService.DeviceDeploymentService.Deploy(
			"peer-1", deployUuidBase64(uuidSeed), deployPkBase64(pkSeed), deployToken(tokenId), lookup,
		)
	}

	if got := deploy(1, 1, 5); got != DeviceDeployResultOK {
		t.Fatalf("first deploy = %q, want OK", got)
	}
	row := loadDeployment(t, db, "peer-1")
	wantExpiry := now.Add(DeviceDeployTTL).Unix()
	if row.UuidHex != deployUuidHex(1) || row.PkHex != deployPkHex(1) ||
		row.TokenId != 5 || row.ExpiresAt != wantExpiry || row.ConsumedAt != 0 {
		t.Fatalf("created row = %+v, want the deployed tuple expiring at %d", row, wantExpiry)
	}

	// The same tuple is idempotent: no duplicate row, no rewritten expiry.
	if got := deploy(1, 1, 9); got != DeviceDeployResultOK {
		t.Fatalf("same tuple = %q, want OK", got)
	}
	if got := countDeployments(t, db); got != 1 {
		t.Fatalf("deployments = %d after an idempotent deploy, want 1", got)
	}
	row = loadDeployment(t, db, "peer-1")
	if row.ExpiresAt != wantExpiry || row.TokenId != 5 {
		t.Fatalf("idempotent deploy rewrote the row: %+v", row)
	}

	// A different tuple while unconsumed and unexpired is ID_TAKEN.
	if got := deploy(2, 2, 5); got != DeviceDeployResultIDTaken {
		t.Fatalf("different unconsumed tuple = %q, want ID_TAKEN", got)
	}
	row = loadDeployment(t, db, "peer-1")
	if row.UuidHex != deployUuidHex(1) || row.PkHex != deployPkHex(1) {
		t.Fatalf("ID_TAKEN rewrote the row: %+v", row)
	}

	// An expired row is replaced with a new tuple, a new expiry and no
	// consumption.
	if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", "peer-1").
		Update("expires_at", now.Unix()-1).Error; err != nil {
		t.Fatalf("expire row: %v", err)
	}
	if got := deploy(2, 2, 6); got != DeviceDeployResultOK {
		t.Fatalf("deploy over an expired row = %q, want OK", got)
	}
	row = loadDeployment(t, db, "peer-1")
	if row.UuidHex != deployUuidHex(2) || row.PkHex != deployPkHex(2) ||
		row.TokenId != 6 || row.ExpiresAt != wantExpiry || row.ConsumedAt != 0 {
		t.Fatalf("replaced row = %+v, want the new tuple with a fresh expiry", row)
	}
	if got := countDeployments(t, db); got != 1 {
		t.Fatalf("deployments = %d after a replacement, want 1", got)
	}

	// A consumed row is replaced the same way.
	if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", "peer-1").
		Update("consumed_at", now.Unix()).Error; err != nil {
		t.Fatalf("consume row: %v", err)
	}
	if got := deploy(3, 3, 7); got != DeviceDeployResultOK {
		t.Fatalf("deploy over a consumed row = %q, want OK", got)
	}
	row = loadDeployment(t, db, "peer-1")
	if row.UuidHex != deployUuidHex(3) || row.ConsumedAt != 0 {
		t.Fatalf("replaced row = %+v, want the new tuple unconsumed", row)
	}

	// Every answer is audited with the token id and the result code, and the
	// audit never carries the UUID or the public key.
	audits := loadDeployAudits(t, db)
	if len(audits) != 5 {
		t.Fatalf("deploy audits = %d, want one per request", len(audits))
	}
	for _, entry := range audits {
		for _, value := range []string{entry.ObjectId, entry.Context} {
			if strings.Contains(value, deployUuidHex(1)) || strings.Contains(value, deployPkHex(1)) {
				t.Fatalf("audit field %q leaked the UUID or public key", value)
			}
		}
		if !strings.Contains(entry.Context, "token_id=") || !strings.Contains(entry.Context, "deploy_result=") {
			t.Fatalf("audit context %q lacks the token id or result", entry.Context)
		}
	}
	if audits[0].Result != model.ServerAuditResultSuccess ||
		!strings.Contains(audits[0].Context, "deploy_result=OK") {
		t.Fatalf("first audit = %+v, want success OK", audits[0])
	}
	if audits[2].Result != model.ServerAuditResultFailure ||
		!strings.Contains(audits[2].Context, "deploy_result=ID_TAKEN") {
		t.Fatalf("ID_TAKEN audit = %+v, want failure ID_TAKEN", audits[2])
	}
}

// seedCompetingDeploy simulates the concurrent first deploy that wins the
// unique-id insert: just before the service inserts its deployment row, the
// callback writes the competing row inside the same transaction. The service's
// ON CONFLICT DO NOTHING insert then loses without failing.
func seedCompetingDeploy(t *testing.T, db *gorm.DB, id, uuidHex, pkHex string, expiresAt int64) {
	t.Helper()
	seeded := false
	err := db.Callback().Create().Before("gorm:create").Register("test:competing_deploy", func(tx *gorm.DB) {
		if seeded || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "device_deployments" {
			return
		}
		seeded = true
		execer, ok := tx.Statement.ConnPool.(interface {
			ExecContext(context.Context, string, ...any) (sql.Result, error)
		})
		if !ok {
			t.Errorf("competing deploy: connection %T cannot execute", tx.Statement.ConnPool)
			return
		}
		if _, err := execer.ExecContext(
			context.Background(),
			"INSERT INTO device_deployments (id, uuid_hex, pk_hex, token_id, expires_at, consumed_at) VALUES (?, ?, ?, 5, ?, 0)",
			id, uuidHex, pkHex, expiresAt,
		); err != nil {
			t.Errorf("competing deploy insert: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("register competing deploy: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:competing_deploy") })
}

// TestDeployInsertRaceAnswersForExistingRow pins the concurrent first-deploy
// race: when another deploy wins the unique-id insert, the losing request
// re-reads the stored row and answers for it (idempotent OK for the same tuple,
// ID_TAKEN for a different one) instead of SERVER_ERROR, and audits that answer.
func TestDeployInsertRaceAnswersForExistingRow(t *testing.T) {
	for _, test := range []struct {
		name       string
		winnerUuid string
		winnerPk   string
		want       DeviceDeployResult
	}{
		{"same tuple is idempotent OK", deployUuidHex(1), deployPkHex(1), DeviceDeployResultOK},
		{"different tuple is ID_TAKEN", deployUuidHex(2), deployPkHex(2), DeviceDeployResultIDTaken},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newDeviceDeployTestDB(t)
			now := time.Unix(1_700_000_000, 0)
			fixDeviceDeployNow(t, now)
			seedDeployPolicy(t, db, true)
			seedDeployToken(t, db, 5)
			seedCompetingDeploy(t, db, "peer-1", test.winnerUuid, test.winnerPk, now.Add(time.Hour).Unix())

			if got := AllService.DeviceDeploymentService.Deploy(
				"peer-1", deployUuidBase64(1), deployPkBase64(1), deployToken(5), &fakeDeployLookup{},
			); got != test.want {
				t.Fatalf("lost insert = %q, want %q", got, test.want)
			}
			if got := countDeployments(t, db); got != 1 {
				t.Fatalf("deployments = %d after the race, want 1", got)
			}
			row := loadDeployment(t, db, "peer-1")
			if row.UuidHex != test.winnerUuid || row.PkHex != test.winnerPk {
				t.Fatalf("row = %+v, want the winning tuple", row)
			}
			audits := loadDeployAudits(t, db)
			if len(audits) != 1 || !strings.Contains(audits[0].Context, "deploy_result="+string(test.want)) {
				t.Fatalf("audits = %+v, want one %s entry", audits, test.want)
			}
		})
	}
}

// TestDeployInsertRaceRetriesInvisibleWinner pins the bounded retry: when the
// lost insert's winner is invisible to the transaction snapshot (MySQL
// REPEATABLE READ), the upsert retries once in a fresh transaction and returns
// its answer instead of SERVER_ERROR, without auditing a failure.
func TestDeployInsertRaceRetriesInvisibleWinner(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	fixDeviceDeployNow(t, time.Unix(1_700_000_000, 0))
	seedDeployPolicy(t, db, true)
	seedDeployToken(t, db, 5)
	realTransaction := serverAuditTransaction
	attempts := 0
	serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
		attempts++
		if attempts == 1 {
			return serverAuditTxResult{
				closureErr: errDeviceDeployRace, txErr: errDeviceDeployRace, closureRan: true,
			}
		}
		return realTransaction(fn)
	}
	t.Cleanup(func() { serverAuditTransaction = realTransaction })

	got := upsertDeviceDeployment("peer-1", deployUuidHex(1), deployPkHex(1), 5)
	if got != DeviceDeployResultOK || attempts != 2 {
		t.Fatalf("upsert = %q after %d attempts, want OK after one retry", got, attempts)
	}
	if audits := loadDeployAudits(t, db); len(audits) != 1 ||
		!strings.Contains(audits[0].Context, "deploy_result=OK") {
		t.Fatalf("audits = %+v, want only the OK entry", audits)
	}
}

// seedCompetingDeploymentExec runs one raw statement against
// device_deployments just before the service's first update of the table,
// simulating a concurrent transaction (a deploy's replacement or a
// revocation's delete) that committed between the service's read and its
// conditional write.
func seedCompetingDeploymentExec(t *testing.T, db *gorm.DB, statement string, args ...any) {
	t.Helper()
	seeded := false
	err := db.Callback().Update().Before("gorm:update").Register("test:competing_deployment", func(tx *gorm.DB) {
		if seeded || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "device_deployments" {
			return
		}
		seeded = true
		execer, ok := tx.Statement.ConnPool.(interface {
			ExecContext(context.Context, string, ...any) (sql.Result, error)
		})
		if !ok {
			t.Errorf("competing deployment: connection %T cannot execute", tx.Statement.ConnPool)
			return
		}
		if _, err := execer.ExecContext(context.Background(), statement, args...); err != nil {
			t.Errorf("competing deployment: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("register competing deployment: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove("test:competing_deployment") })
}

// TestDeployReplaceRaceAnswersForStoredRow pins the conditional replacement:
// when a concurrent deploy replaces a consumed/expired row between the read
// and the write, the loser must not overwrite the winner and audit OK for a
// tuple the table no longer stores; it re-reads and answers for the stored
// tuple (idempotent OK or ID_TAKEN).
func TestDeployReplaceRaceAnswersForStoredRow(t *testing.T) {
	for _, test := range []struct {
		name        string
		requestSeed byte
		want        DeviceDeployResult
	}{
		{"different tuple is ID_TAKEN", 2, DeviceDeployResultIDTaken},
		{"same tuple is idempotent OK", 1, DeviceDeployResultOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newDeviceDeployTestDB(t)
			now := time.Unix(1_700_000_000, 0)
			fixDeviceDeployNow(t, now)
			seedDeployPolicy(t, db, true)
			seedDeployToken(t, db, 5)
			if err := db.Create(&model.DeviceDeployment{
				Id: "peer-1", UuidHex: deployUuidHex(3), PkHex: deployPkHex(3), TokenId: 5,
				ExpiresAt: now.Add(-time.Hour).Unix(),
			}).Error; err != nil {
				t.Fatalf("seed expired deployment: %v", err)
			}
			seedCompetingDeploymentExec(t, db,
				"UPDATE device_deployments SET uuid_hex = ?, pk_hex = ?, token_id = 9, expires_at = ?, consumed_at = 0 WHERE id = ?",
				deployUuidHex(1), deployPkHex(1), now.Add(time.Hour).Unix(), "peer-1")

			if got := AllService.DeviceDeploymentService.Deploy(
				"peer-1", deployUuidBase64(test.requestSeed), deployPkBase64(test.requestSeed), deployToken(5), &fakeDeployLookup{},
			); got != test.want {
				t.Fatalf("deploy lost to a concurrent replace = %q, want %q", got, test.want)
			}
			row := loadDeployment(t, db, "peer-1")
			if row.UuidHex != deployUuidHex(1) || row.PkHex != deployPkHex(1) {
				t.Fatalf("row = %+v, want the competing tuple preserved", row)
			}
			audits := loadDeployAudits(t, db)
			if len(audits) != 1 ||
				!strings.Contains(audits[0].Context, "deploy_result="+string(test.want)) {
				t.Fatalf("audits = %+v, want one %s entry", audits, test.want)
			}
		})
	}
}

// TestDeployReplaceRaceDoesNotRecreateRevokedRow pins the delete race: when a
// concurrent revocation removes the row between the read and the conditional
// update, the loser must not recreate it (that would undo the revocation); it
// answers SERVER_ERROR and audits that answer.
func TestDeployReplaceRaceDoesNotRecreateRevokedRow(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	seedDeployToken(t, db, 5)
	if err := db.Create(&model.DeviceDeployment{
		Id: "peer-1", UuidHex: deployUuidHex(3), PkHex: deployPkHex(3), TokenId: 5,
		ExpiresAt: now.Add(-time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed expired deployment: %v", err)
	}
	seedCompetingDeploymentExec(t, db, "DELETE FROM device_deployments WHERE id = ?", "peer-1")

	if got := AllService.DeviceDeploymentService.Deploy(
		"peer-1", deployUuidBase64(1), deployPkBase64(1), deployToken(5), &fakeDeployLookup{},
	); got != DeviceDeployResultServerError {
		t.Fatalf("deploy lost to a concurrent revocation = %q, want SERVER_ERROR", got)
	}
	if got := countDeployments(t, db); got != 0 {
		t.Fatalf("deployments = %d, want the revoked row to stay removed", got)
	}
	audits := loadDeployAudits(t, db)
	if len(audits) != 1 || !strings.Contains(audits[0].Context, "deploy_result=SERVER_ERROR") {
		t.Fatalf("audits = %+v, want one SERVER_ERROR entry", audits)
	}
}

// TestDeployInactiveTokenIsDenied pins the in-transaction token re-check: a
// token that is revoked, expired or no longer stored must not create a
// deployment row or audit success, even though it was authenticated before the
// request.
func TestDeployInactiveTokenIsDenied(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, db *gorm.DB, now time.Time)
	}{
		{"revoked", func(t *testing.T, db *gorm.DB, now time.Time) {
			seedDeployToken(t, db, 5)
			if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", 5).
				Update("revoked_at", now.Unix()).Error; err != nil {
				t.Fatalf("revoke token: %v", err)
			}
		}},
		{"expired", func(t *testing.T, db *gorm.DB, now time.Time) {
			seedDeployToken(t, db, 5)
			if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", 5).
				Update("expires_at", now.Unix()).Error; err != nil {
				t.Fatalf("expire token: %v", err)
			}
		}},
		{"missing", func(t *testing.T, db *gorm.DB, now time.Time) {}},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newDeviceDeployTestDB(t)
			now := time.Unix(1_700_000_000, 0)
			fixDeviceDeployNow(t, now)
			seedDeployPolicy(t, db, true)
			test.setup(t, db, now)

			got := AllService.DeviceDeploymentService.Deploy(
				"peer-1", deployUuidBase64(1), deployPkBase64(1), deployToken(5), &fakeDeployLookup{},
			)
			if got != DeviceDeployResultServerError {
				t.Fatalf("deploy with an inactive token = %q, want SERVER_ERROR", got)
			}
			if got := countDeployments(t, db); got != 0 {
				t.Fatalf("deployments = %d for an inactive token, want none", got)
			}
			for _, entry := range loadDeployAudits(t, db) {
				if entry.Result == model.ServerAuditResultSuccess ||
					strings.Contains(entry.Context, "deploy_result=OK") {
					t.Fatalf("inactive token audited success: %+v", entry)
				}
			}
		})
	}
}

// TestDeployRetryDoesNotResurrectRevokedToken pins the revoke/retry race: the
// first attempt loses its row to a concurrent revoke and, on a snapshot that
// still shows the pre-revoke row, reports the race. The retry runs in a fresh
// transaction and must re-check the token: a revoked token gets no fresh
// deployment row and no OK answer.
func TestDeployRetryDoesNotResurrectRevokedToken(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	token := seedDeployToken(t, db, 5)
	if err := db.Create(&model.DeviceDeployment{
		Id: "peer-1", UuidHex: deployUuidHex(3), PkHex: deployPkHex(3), TokenId: token.Id,
		ExpiresAt: now.Add(-time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed expired deployment: %v", err)
	}

	realTransaction := serverAuditTransaction
	attempts := 0
	serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
		attempts++
		if attempts == 1 {
			// The revoke commits between this attempt's read and its
			// compare-and-swap. The attempt's snapshot still shows the old
			// row, so it reports the race instead of a decision.
			if err := db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
					Update("revoked_at", now.Unix()).Error; err != nil {
					return err
				}
				return tx.Where("token_id = ? AND consumed_at = 0", token.Id).
					Delete(&model.DeviceDeployment{}).Error
			}); err != nil {
				t.Fatalf("simulate revoke: %v", err)
			}
			return serverAuditTxResult{
				closureErr: errDeviceDeployRace, txErr: errDeviceDeployRace, closureRan: true,
			}
		}
		return realTransaction(fn)
	}
	t.Cleanup(func() { serverAuditTransaction = realTransaction })

	if got := upsertDeviceDeployment("peer-1", deployUuidHex(1), deployPkHex(1), token.Id); got != DeviceDeployResultServerError {
		t.Fatalf("retry after the revoke = %q, want SERVER_ERROR", got)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want exactly one retry", attempts)
	}
	if got := countDeployments(t, db); got != 0 {
		t.Fatalf("deployments = %d after the revoke, want none", got)
	}
	for _, entry := range loadDeployAudits(t, db) {
		if entry.Result == model.ServerAuditResultSuccess ||
			strings.Contains(entry.Context, "deploy_result=OK") {
			t.Fatalf("revoked token audited success: %+v", entry)
		}
	}
}

// TestDeployDatabaseError pins the failure answer: a closed database is
// SERVER_ERROR, never an OK or a silent NOT_ENABLED.
func TestDeployDatabaseError(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	seedDeployPolicy(t, db, true)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	if got := AllService.DeviceDeploymentService.Deploy(
		"peer-1", deployUuidBase64(1), deployPkBase64(1), deployToken(5), &fakeDeployLookup{},
	); got != DeviceDeployResultServerError {
		t.Fatalf("Deploy() on a closed database = %q, want SERVER_ERROR", got)
	}
}

// TestDeployPolicyAutoMode pins the off mode of the loopback op: it allows
// without any registration side effect, even when no deployment row exists.
func TestDeployPolicyAutoMode(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	fixDeviceDeployNow(t, time.Unix(1_700_000_000, 0))
	id, uuidHex, pkHex := "peer-1", deployUuidHex(1), deployPkHex(1)

	// No policy row: the zero policy has the gate off.
	allow, err := DeployPolicyDecision(context.Background(), db, id, uuidHex, pkHex)
	if err != nil || !allow {
		t.Fatalf("absent policy = %v, %v; want allow", allow, err)
	}
	seedDeployPolicy(t, db, false)
	allow, err = DeployPolicyDecision(context.Background(), db, id, uuidHex, pkHex)
	if err != nil || !allow {
		t.Fatalf("disabled gate = %v, %v; want allow", allow, err)
	}
	if got := countDeployments(t, db); got != 0 {
		t.Fatalf("deployments = %d in Auto mode, want none", got)
	}
}

// TestDeployPolicyConsumesOnce pins the required mode: only an exact,
// unconsumed, unexpired tuple allows, and the allow consumes the row exactly
// once.
func TestDeployPolicyConsumesOnce(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	id, uuidHex, pkHex := "peer-1", deployUuidHex(1), deployPkHex(1)
	if err := db.Create(&model.DeviceDeployment{
		Id: id, UuidHex: uuidHex, PkHex: pkHex, TokenId: 5, ExpiresAt: now.Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed deployment: %v", err)
	}

	check := func(uuid, pk string) bool {
		t.Helper()
		allow, err := DeployPolicyDecision(context.Background(), db, id, uuid, pk)
		if err != nil {
			t.Fatalf("DeployPolicyDecision(%q, %q): %v", uuid, pk, err)
		}
		return allow
	}
	if !check(uuidHex, pkHex) {
		t.Fatal("matching unconsumed row denied")
	}
	if row := loadDeployment(t, db, id); row.ConsumedAt != now.Unix() {
		t.Fatalf("consumed_at = %d, want %d", row.ConsumedAt, now.Unix())
	}
	if check(uuidHex, pkHex) {
		t.Fatal("already consumed row allowed twice")
	}
	if check(deployUuidHex(2), pkHex) || check(uuidHex, deployPkHex(2)) {
		t.Fatal("mismatching tuple allowed")
	}
	if check(deployUuidHex(2), deployPkHex(2)) {
		t.Fatal("unknown tuple allowed")
	}

	// An expired unconsumed row denies.
	if err := db.Model(&model.DeviceDeployment{}).Where("id = ?", id).
		Updates(map[string]any{"consumed_at": 0, "expires_at": now.Unix() - 1}).Error; err != nil {
		t.Fatalf("expire row: %v", err)
	}
	if check(uuidHex, pkHex) {
		t.Fatal("expired row allowed")
	}
}

// TestDeployPolicyConsumeAudited pins the consumption audit: only the query
// that consumes a record writes one device_deploy_consume entry, naming the
// peer id and the announcing token id, never the UUID or public key.
func TestDeployPolicyConsumeAudited(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	id, uuidHex, pkHex := "peer-1", deployUuidHex(1), deployPkHex(1)
	if err := db.Create(&model.DeviceDeployment{
		Id: id, UuidHex: uuidHex, PkHex: pkHex, TokenId: 42, ExpiresAt: now.Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed deployment: %v", err)
	}
	consumeAudits := func() []model.ServerAudit {
		t.Helper()
		var rows []model.ServerAudit
		if err := db.Where("action = ?", model.ServerAuditActionDeviceDeployConsume).Find(&rows).Error; err != nil {
			t.Fatalf("load consume audits: %v", err)
		}
		return rows
	}

	if allow, err := DeployPolicyDecision(context.Background(), db, id, deployUuidHex(2), pkHex); err != nil || allow {
		t.Fatalf("mismatching tuple = %v, %v; want deny", allow, err)
	}
	if rows := consumeAudits(); len(rows) != 0 {
		t.Fatalf("deny wrote %d consume audits, want none", len(rows))
	}
	if allow, err := DeployPolicyDecision(context.Background(), db, id, uuidHex, pkHex); err != nil || !allow {
		t.Fatalf("matching tuple = %v, %v; want allow", allow, err)
	}
	rows := consumeAudits()
	if len(rows) != 1 {
		t.Fatalf("consume audits = %d, want exactly one", len(rows))
	}
	entry := rows[0]
	if entry.Result != model.ServerAuditResultSuccess || entry.ObjectId != id ||
		!strings.Contains(entry.Context, "token_id=42") {
		t.Fatalf("consume audit = %+v, want success for %q with token_id=42", entry, id)
	}
	if strings.Contains(entry.Context, uuidHex) || strings.Contains(entry.Context, pkHex) {
		t.Fatalf("consume audit context %q leaked the UUID or public key", entry.Context)
	}
	// The second identical query matches no unconsumed row: no second entry.
	if allow, err := DeployPolicyDecision(context.Background(), db, id, uuidHex, pkHex); err != nil || allow {
		t.Fatalf("second query = %v, %v; want deny", allow, err)
	}
	if rows := consumeAudits(); len(rows) != 1 {
		t.Fatalf("consume audits = %d after a denied repeat, want one", len(rows))
	}
}

// TestDeviceTokenRevokeInvalidatesDeployment pins the revocation boundary: the
// revoke transaction removes the token's unconsumed deployment rows, so the
// loopback deploy-policy check denies the tuple afterwards; another token's
// deployment and a consumed row of the revoked token are untouched.
func TestDeviceTokenRevokeInvalidatesDeployment(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	lookup := &fakeDeployLookup{}
	tokens := []*model.DeviceApiToken{
		{Name: "revoked", TokenHash: strings.Repeat("a", 64), Scopes: model.DeviceTokenScopeDevicesWrite},
		{Name: "kept", TokenHash: strings.Repeat("b", 64), Scopes: model.DeviceTokenScopeDevicesWrite},
	}
	for _, token := range tokens {
		if err := db.Create(token).Error; err != nil {
			t.Fatalf("create token: %v", err)
		}
	}
	deploy := func(id string, seed byte, token *model.DeviceApiToken) DeviceDeployResult {
		t.Helper()
		return AllService.DeviceDeploymentService.Deploy(
			id, deployUuidBase64(seed), deployPkBase64(seed), token, lookup,
		)
	}

	if got := deploy("peer-1", 1, tokens[0]); got != DeviceDeployResultOK {
		t.Fatalf("deploy with the token to revoke = %q, want OK", got)
	}
	if got := deploy("peer-2", 2, tokens[1]); got != DeviceDeployResultOK {
		t.Fatalf("deploy with the kept token = %q, want OK", got)
	}
	if err := db.Create(&model.DeviceDeployment{
		Id: "peer-3", UuidHex: deployUuidHex(3), PkHex: deployPkHex(3), TokenId: tokens[0].Id,
		ExpiresAt: now.Add(time.Hour).Unix(), ConsumedAt: now.Unix(),
	}).Error; err != nil {
		t.Fatalf("seed consumed deployment: %v", err)
	}

	if err := AllService.DeviceTokenService.Revoke(tokens[0].Id, nil); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if allow, err := DeployPolicyDecision(
		context.Background(), db, "peer-1", deployUuidHex(1), deployPkHex(1),
	); err != nil || allow {
		t.Fatalf("deploy-policy after revoke = %v, %v; want deny", allow, err)
	}
	if allow, err := DeployPolicyDecision(
		context.Background(), db, "peer-2", deployUuidHex(2), deployPkHex(2),
	); err != nil || !allow {
		t.Fatalf("deploy-policy for the kept token = %v, %v; want allow", allow, err)
	}
	if got := countDeployments(t, db); got != 2 {
		t.Fatalf("deployments = %d after revoke, want the kept pending row and the consumed row", got)
	}
}

// TestDeployPolicyConcurrentChecksYieldOneAllow pins the guarded update: many
// simultaneous checks of one record produce exactly one allow.
func TestDeployPolicyConcurrentChecksYieldOneAllow(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	id, uuidHex, pkHex := "peer-1", deployUuidHex(1), deployPkHex(1)
	if err := db.Create(&model.DeviceDeployment{
		Id: id, UuidHex: uuidHex, PkHex: pkHex, TokenId: 5, ExpiresAt: now.Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("seed deployment: %v", err)
	}

	const checks = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	allows := 0
	errs := make([]error, 0)
	start := make(chan struct{})
	for i := 0; i < checks; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			allow, err := DeployPolicyDecision(context.Background(), db, id, uuidHex, pkHex)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if allow {
				allows++
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) != 0 {
		t.Fatalf("concurrent checks failed: %v", errs[0])
	}
	if allows != 1 {
		t.Fatalf("allows = %d, want exactly one", allows)
	}
}

// TestDeployPolicyDatabaseError pins the ERROR path: an unavailable database is
// an error, never a deny or an allow.
func TestDeployPolicyDatabaseError(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	if _, err := DeployPolicyDecision(
		context.Background(), db, "peer-1", deployUuidHex(1), deployPkHex(1),
	); err == nil {
		t.Fatal("closed database returned no error")
	}
}
