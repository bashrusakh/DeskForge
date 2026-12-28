package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func assertNoConsumeGrant(t *testing.T, answer model.DeployConsumeAnswer, err error, wantErr bool) {
	t.Helper()
	if wantErr && err == nil {
		t.Fatal("expected an error")
	}
	if !wantErr && err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if answer.Version != 1 || answer.Allow || answer.Guid != "" || answer.Receipt != "" {
		t.Fatalf("answer = %+v, want deny without grant", answer)
	}
}

func TestDeployConsumeDecisionValidationAndAuto(t *testing.T) {
	t.Run("validation and unavailable database errors", func(t *testing.T) {
		db := newDeviceDeployTestDB(t)
		answer, err := DeployConsumeDecision(context.Background(), nil,
			"peer-1", deployUuidHex(1), deployPkHex(1))
		assertNoConsumeGrant(t, answer, err, true)
		for _, tc := range []struct {
			name    string
			id      string
			uuidHex string
			pkHex   string
		}{
			{"bad id", "bad/id", deployUuidHex(1), deployPkHex(1)},
			{"upper uuid", "peer-1", strings.ToUpper(deployUuidHex(1)), deployPkHex(1)},
			{"short pk", "peer-1", deployUuidHex(1), deployPkHex(1)[:62]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				answer, err := DeployConsumeDecision(context.Background(), db, tc.id, tc.uuidHex, tc.pkHex)
				assertNoConsumeGrant(t, answer, err, true)
			})
		}
		if got := countDeployments(t, db); got != 0 {
			t.Fatalf("validation errors wrote %d deployments", got)
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatal(err)
		}
		answer, err = DeployConsumeDecision(context.Background(), db,
			"peer-1", deployUuidHex(1), deployPkHex(1))
		assertNoConsumeGrant(t, answer, err, true)
	})

	t.Run("auto mode allows without grant or writes", func(t *testing.T) {
		db := newDeviceDeployTestDB(t)
		now := time.Unix(1_700_000_000, 0)
		fixDeviceDeployNow(t, now)
		row := model.DeviceDeployment{
			Id: "auto-peer", UuidHex: deployUuidHex(1), PkHex: deployPkHex(1),
			TokenId: 5, ExpiresAt: now.Add(time.Hour).Unix(),
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		before := loadDeployment(t, db, row.Id)
		for _, name := range []string{"absent policy", "disabled gate"} {
			if name == "disabled gate" {
				seedDeployPolicy(t, db, false)
			}
			answer, err := DeployConsumeDecision(context.Background(), db,
				row.Id, deployUuidHex(1), deployPkHex(1))
			if err != nil || answer.Version != 1 || !answer.Allow || answer.Guid != "" || answer.Receipt != "" {
				t.Fatalf("%s answer = %+v, err %v; want allow without grant", name, answer, err)
			}
			if after := loadDeployment(t, db, row.Id); !reflect.DeepEqual(after, before) {
				t.Fatalf("%s changed deployment: %+v, before %+v", name, after, before)
			}
		}
		if got := countAudit(t, db, model.ServerAuditActionDeviceDeployConsume, ""); got != 0 {
			t.Fatalf("auto mode wrote %d consume audits", got)
		}
	})

	t.Run("auto mode with organizations and expired license", func(t *testing.T) {
		base := time.Date(2026, 4, 5, 0, 0, 0, 0, time.UTC)
		env, org, token, expires := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, false)
		env.now = expiryAfterGrace(expires)
		row := &model.DeviceDeployment{
			Id: "auto-org-peer", UuidHex: deployUuidHex(0x11), PkHex: deployPkHex(0x11),
			TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: env.now.Add(time.Hour).Unix(),
		}
		if err := env.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		before := loadDeployment(t, env.db, row.Id)
		answer, err := DeployConsumeDecision(context.Background(), env.db,
			row.Id, row.UuidHex, row.PkHex)
		if err != nil || answer.Version != 1 || !answer.Allow || answer.Guid != "" || answer.Receipt != "" {
			t.Fatalf("auto org answer = %+v, err %v; want allow without grant", answer, err)
		}
		if after := loadDeployment(t, env.db, row.Id); !reflect.DeepEqual(after, before) ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 0 {
			t.Fatalf("auto org consume changed state: after %+v", after)
		}
	})
}

func TestDeployConsumeDecisionFlagOffConsumesWithoutGrant(t *testing.T) {
	db := newDeviceDeployTestDB(t)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	seedDeployPolicy(t, db, true)
	row := model.DeviceDeployment{
		Id: "flag-peer", UuidHex: deployUuidHex(1), PkHex: deployPkHex(1),
		TokenId: 5, OrganizationId: 77, ExpiresAt: now.Add(time.Hour).Unix(),
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}

	answer, err := DeployConsumeDecision(context.Background(), db, row.Id, row.UuidHex, row.PkHex)
	if err != nil || answer.Version != 1 || !answer.Allow || answer.Guid != "" || answer.Receipt != "" {
		t.Fatalf("flag-off answer = %+v, err %v; want allow without grant", answer, err)
	}
	stored := loadDeployment(t, db, row.Id)
	if stored.ConsumedAt != now.Unix() {
		t.Fatalf("consumed_at = %d, want %d", stored.ConsumedAt, now.Unix())
	}
	audits := loadServerAuditRows(t, db)
	if len(audits) != 1 || audits[0].Action != model.ServerAuditActionDeviceDeployConsume ||
		audits[0].OrganizationId != 0 || audits[0].Result != model.ServerAuditResultSuccess ||
		!strings.Contains(audits[0].Context, "token_id=5") {
		t.Fatalf("consume audits = %+v", audits)
	}
	answer, err = DeployConsumeDecision(context.Background(), db, row.Id, row.UuidHex, row.PkHex)
	if err != nil || answer.Version != 1 || answer.Allow || answer.Guid != "" || answer.Receipt != "" {
		t.Fatalf("second flag-off answer = %+v, err %v; want deny without grant", answer, err)
	}
	if got := countAudit(t, db, model.ServerAuditActionDeviceDeployConsume, ""); got != 1 {
		t.Fatalf("second consume wrote audit: count=%d", got)
	}

	expired := model.DeviceDeployment{
		Id: "flag-expired", UuidHex: deployUuidHex(2), PkHex: deployPkHex(2),
		TokenId: 5, ExpiresAt: now.Unix() - 1,
	}
	if err := db.Create(&expired).Error; err != nil {
		t.Fatal(err)
	}
	answer, err = DeployConsumeDecision(context.Background(), db, expired.Id, expired.UuidHex, expired.PkHex)
	if err != nil || answer.Allow || answer.Guid != "" || answer.Receipt != "" ||
		loadDeployment(t, db, expired.Id).ConsumedAt != 0 {
		t.Fatalf("expired flag-off answer = %+v, err %v", answer, err)
	}
	answer, err = DeployConsumeDecision(context.Background(), db, "flag-missing", deployUuidHex(3), deployPkHex(3))
	if err != nil || answer.Allow || answer.Guid != "" || answer.Receipt != "" {
		t.Fatalf("missing flag-off answer = %+v, err %v", answer, err)
	}
}

func TestDeployConsumeDecisionOrgGrantReceipt(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	org := env.createOrg("Consume Grant Org", 0)
	token, _ := orgAccessToken(t, env, org.Id, "consume-grant-token")
	seedDeployPolicy(t, env.db, true)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	row := &model.DeviceDeployment{
		Id: "consume-grant-peer", UuidHex: deployUuidHex(0x21), PkHex: deployPkHex(0x21),
		TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: now.Add(time.Hour).Unix(),
	}
	if err := env.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}

	answer, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
	if err != nil || answer.Version != 1 || !answer.Allow {
		t.Fatalf("org consume answer = %+v, err %v; want allow", answer, err)
	}
	if len(answer.Guid) != peerGuidHexChars || !isLowerHex(answer.Guid) {
		t.Fatalf("grant guid = %q, want 32 lower-case hex", answer.Guid)
	}
	if answer.Receipt == "" || len(answer.Receipt) > deployReceiptMaxBytes {
		t.Fatalf("grant receipt length = %d, want 1..%d", len(answer.Receipt), deployReceiptMaxBytes)
	}
	parsed, err := parseDeployReceipt(answer.Receipt)
	if err != nil {
		t.Fatalf("parse generated receipt %q: %v", answer.Receipt, err)
	}
	if parsed.Guid != answer.Guid || parsed.OrganizationID != org.Id || parsed.RowID != row.RowId {
		t.Fatalf("parsed receipt = %+v, want guid %q org %d row %d", parsed, answer.Guid, org.Id, row.RowId)
	}
	snapshot := fmt.Sprintf(
		"deskforge-deploy-receipt-v1\nid=%s\nuuid=%s\npk=%s\ntoken=%d\nexpires=%d\nconsumed=%d\n",
		row.Id, row.UuidHex, row.PkHex, row.TokenId, row.ExpiresAt, now.Unix(),
	)
	sum := sha256.Sum256([]byte(snapshot))
	if parsed.Fingerprint != hex.EncodeToString(sum[:]) {
		t.Fatalf("receipt fingerprint = %q, want sha256 of canonical snapshot", parsed.Fingerprint)
	}
	stored := loadDeployment(t, env.db, row.Id)
	if stored.ConsumedAt != now.Unix() {
		t.Fatalf("consumed_at = %d, want %d", stored.ConsumedAt, now.Unix())
	}
	audit := latestAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume)
	if audit.OrganizationId != org.Id || audit.Result != model.ServerAuditResultSuccess ||
		audit.ObjectId != row.Id || !strings.Contains(audit.Context, fmt.Sprintf("token_id=%d", token.Id)) {
		t.Fatalf("consume audit = %+v", audit)
	}
	for _, secret := range []string{row.UuidHex, row.PkHex, answer.Guid, answer.Receipt} {
		if strings.Contains(audit.Context, secret) || strings.Contains(audit.ObjectId, secret) {
			t.Fatalf("consume audit leaked %q: %+v", secret, audit)
		}
	}

	second, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
	if err != nil || second.Version != 1 || second.Allow || second.Guid != "" || second.Receipt != "" {
		t.Fatalf("second org consume = %+v, err %v; want deny without grant", second, err)
	}
	if got := countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, ""); got != 1 {
		t.Fatalf("consume audits = %d, want 1", got)
	}
}

func TestDeployConsumeDecisionOrgZeroRowConsumesWithoutGrant(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	seedDeployPolicy(t, env.db, true)
	now := time.Unix(1_700_000_000, 0)
	fixDeviceDeployNow(t, now)
	row := &model.DeviceDeployment{
		Id: "org-zero-peer", UuidHex: deployUuidHex(0x31), PkHex: deployPkHex(0x31),
		TokenId: 0, OrganizationId: 0, ExpiresAt: now.Add(time.Hour).Unix(),
	}
	if err := env.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	answer, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
	if err != nil || answer.Version != 1 || !answer.Allow || answer.Guid != "" || answer.Receipt != "" {
		t.Fatalf("org-zero answer = %+v, err %v; want allow without grant", answer, err)
	}
	if loadDeployment(t, env.db, row.Id).ConsumedAt != now.Unix() ||
		countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 1 {
		t.Fatal("org-zero deployment was not consumed and audited")
	}
}

func TestDeployConsumeDecisionOrgDenialsHaveNoGrant(t *testing.T) {
	newFixture := func(t *testing.T) (*orgUsersServiceEnv, *model.Organization, *model.DeviceApiToken, time.Time) {
		t.Helper()
		env := newDeviceOrgTestEnv(t)
		org := env.createOrg("Consume Deny Org", 0)
		token, _ := orgAccessToken(t, env, org.Id, "consume-deny-token")
		seedDeployPolicy(t, env.db, true)
		now := time.Unix(1_700_000_000, 0)
		fixDeviceDeployNow(t, now)
		return env, org, token, now
	}
	seedRow := func(t *testing.T, env *orgUsersServiceEnv, id string, orgID, tokenID uint, now time.Time) model.DeviceDeployment {
		t.Helper()
		row := model.DeviceDeployment{
			Id: id, UuidHex: deployUuidHex(0x41), PkHex: deployPkHex(0x41),
			TokenId: tokenID, OrganizationId: orgID, ExpiresAt: now.Add(time.Hour).Unix(),
		}
		if err := env.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	assertDenied := func(t *testing.T, env *orgUsersServiceEnv, id, uuidHex, pkHex string, seeded *model.DeviceDeployment) {
		t.Helper()
		answer, err := DeployConsumeDecision(context.Background(), env.db, id, uuidHex, pkHex)
		assertNoConsumeGrant(t, answer, err, false)
		if seeded != nil {
			if stored := loadDeployment(t, env.db, id); stored.ConsumedAt != 0 {
				t.Fatalf("denied deployment consumed: %+v", stored)
			}
		}
		if got := countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, ""); got != 0 {
			t.Fatalf("denied consume wrote %d audits", got)
		}
	}

	t.Run("missing row", func(t *testing.T) {
		env, _, _, _ := newFixture(t)
		assertDenied(t, env, "missing-peer", deployUuidHex(0x41), deployPkHex(0x41), nil)
	})
	t.Run("tuple mismatch", func(t *testing.T) {
		env, org, token, now := newFixture(t)
		row := seedRow(t, env, "mismatch-peer", org.Id, token.Id, now)
		assertDenied(t, env, row.Id, deployUuidHex(0x42), row.PkHex, &row)
	})
	t.Run("expired row", func(t *testing.T) {
		env, org, token, now := newFixture(t)
		row := seedRow(t, env, "expired-peer", org.Id, token.Id, now)
		if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", row.Id).
			Update("expires_at", now.Unix()-1).Error; err != nil {
			t.Fatal(err)
		}
		assertDenied(t, env, row.Id, row.UuidHex, row.PkHex, &row)
	})
	t.Run("expired bound token", func(t *testing.T) {
		env, org, token, now := newFixture(t)
		row := seedRow(t, env, "expired-token-peer", org.Id, token.Id, now)
		if err := env.db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
			Update("expires_at", now.Unix()-1).Error; err != nil {
			t.Fatal(err)
		}
		assertDenied(t, env, row.Id, row.UuidHex, row.PkHex, &row)
	})
	t.Run("disabled organization", func(t *testing.T) {
		env, org, token, now := newFixture(t)
		row := seedRow(t, env, "disabled-org-peer", org.Id, token.Id, now)
		if err := env.db.Model(&model.Organization{}).Where("id = ?", org.Id).
			Update("status", model.OrganizationStatusDisabled).Error; err != nil {
			t.Fatal(err)
		}
		assertDenied(t, env, row.Id, row.UuidHex, row.PkHex, &row)
	})
	t.Run("expired license", func(t *testing.T) {
		base := time.Date(2026, 4, 6, 0, 0, 0, 0, time.UTC)
		env, org, token, expires := newExpiryEnv(t, base, false)
		seedDeployPolicy(t, env.db, true)
		env.now = expiryAfterGrace(expires)
		row := model.DeviceDeployment{
			Id: "expired-license-peer", UuidHex: deployUuidHex(0x51), PkHex: deployPkHex(0x51),
			TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: env.now.Add(time.Hour).Unix(),
		}
		if err := env.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		answer, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
		assertNoConsumeGrant(t, answer, err, false)
		if loadDeployment(t, env.db, row.Id).ConsumedAt != 0 ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 0 {
			t.Fatal("expired license consume changed state")
		}
	})
}

func TestDeployConsumeDecisionNoGrantOnRollbackOrUnconfirmedCommit(t *testing.T) {
	newFixture := func(t *testing.T) (*orgUsersServiceEnv, model.DeviceDeployment, time.Time) {
		t.Helper()
		env := newDeviceOrgTestEnv(t)
		org := env.createOrg("Consume Tx Org", 0)
		token, _ := orgAccessToken(t, env, org.Id, "consume-tx-token")
		seedDeployPolicy(t, env.db, true)
		now := time.Unix(1_700_000_000, 0)
		fixDeviceDeployNow(t, now)
		row := model.DeviceDeployment{
			Id: "tx-peer", UuidHex: deployUuidHex(0x61), PkHex: deployPkHex(0x61),
			TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: now.Add(time.Hour).Unix(),
		}
		if err := env.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		return env, row, now
	}

	t.Run("rollback", func(t *testing.T) {
		env, row, _ := newFixture(t)
		failServerAuditSuccessInserts(t, env.db)
		answer, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
		assertNoConsumeGrant(t, answer, err, true)
		if loadDeployment(t, env.db, row.Id).ConsumedAt != 0 ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 0 {
			t.Fatal("rolled back consume left state")
		}
	})

	t.Run("unconfirmed commit", func(t *testing.T) {
		env, row, now := newFixture(t)
		previous := deployPolicyTransaction
		deployPolicyTransaction = func(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
			if err := db.WithContext(ctx).Transaction(fn); err != nil {
				return err
			}
			return errors.New("commit acknowledgement lost")
		}
		t.Cleanup(func() { deployPolicyTransaction = previous })
		answer, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
		assertNoConsumeGrant(t, answer, err, true)
		if loadDeployment(t, env.db, row.Id).ConsumedAt != now.Unix() ||
			countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, "") != 1 {
			t.Fatal("test setup did not commit the underlying consume")
		}
	})
}
