package service

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

func deployLockLocksUpdate(tx *gorm.DB) bool {
	locking, ok := tx.Statement.Clauses["FOR"].Expression.(clause.Locking)
	return ok && locking.Strength == clause.LockingStrengthUpdate
}

func TestDeployConsumeRechecksExpiryAfterTokenAndDeploymentLocks(t *testing.T) {
	base := time.Date(2026, 4, 8, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		tokenExpires time.Time
		rowExpires   time.Time
		advanceTo    time.Time
	}{
		{"deployment expires while waiting for locks", time.Time{}, base.Add(time.Minute), base.Add(time.Hour)},
		{"token expires while waiting for locks", base.Add(time.Minute), base.Add(2 * time.Hour), base.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, org, token, _ := newExpiryEnv(t, base, false)
			seedDeployPolicy(t, env.db, true)
			if !tc.tokenExpires.IsZero() {
				if err := env.db.Model(&model.DeviceApiToken{}).Where("id = ?", token.Id).
					Update("expires_at", tc.tokenExpires.Unix()).Error; err != nil {
					t.Fatal(err)
				}
			}
			row := &model.DeviceDeployment{
				Id: "clock-lock-peer", UuidHex: deployUuidHex(0x71), PkHex: deployPkHex(0x71),
				TokenId: token.Id, OrganizationId: org.Id, ExpiresAt: tc.rowExpires.Unix(),
			}
			if err := env.db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
			sawLock, advanced := false, false
			beforeName := "test:deploy_clock_before_lock:" + tc.name
			afterName := "test:deploy_clock_after_lock:" + tc.name
			if err := env.db.Callback().Query().Before("gorm:query").Register(beforeName, func(tx *gorm.DB) {
				table := tx.Statement.Table
				if tx.Statement.Schema != nil {
					table = tx.Statement.Schema.Table
				}
				if table == "device_deployments" && deployLockLocksUpdate(tx) {
					sawLock = true
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := env.db.Callback().Query().After("gorm:query").Register(afterName, func(tx *gorm.DB) {
				if sawLock && !advanced {
					advanced = true
					env.now = tc.advanceTo
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = env.db.Callback().Query().Remove(beforeName)
				_ = env.db.Callback().Query().Remove(afterName)
			})

			answer, err := DeployConsumeDecision(context.Background(), env.db, row.Id, row.UuidHex, row.PkHex)
			if err != nil {
				t.Fatalf("consume after lock wait: %v", err)
			}
			if !sawLock || !advanced {
				t.Fatalf("sawLock=%v advanced=%v, want deployment lock observed before clock advance", sawLock, advanced)
			}
			assertNoConsumeGrant(t, answer, err, false)
			if stored := loadDeployment(t, env.db, row.Id); stored.ConsumedAt != 0 {
				t.Fatalf("expired-after-wait deployment was consumed: %+v", stored)
			}
			if got := countAudit(t, env.db, model.ServerAuditActionDeviceDeployConsume, ""); got != 0 {
				t.Fatalf("expired-after-wait consume wrote %d audits", got)
			}
		})
	}
}
