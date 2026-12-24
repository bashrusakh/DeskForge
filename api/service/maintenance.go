package service

import (
	"sync"
	"time"

	"rustdesk-server/api/model"
)

// Maintenance bounds. Every purge statement is limited and every table loop
// has a batch cap, so a large table can never block the process or hold one
// long transaction.
const (
	DefaultMaintenanceInterval   = 24 * time.Hour
	DefaultMaintenanceBatchSize  = 1000
	DefaultMaintenanceMaxBatches = 100
	// maxRetentionDays keeps the retention duration far from time.Duration
	// overflow: a misconfigured huge value must not wrap into a future cutoff
	// and delete everything.
	maxRetentionDays = 100000
)

// MaintenanceOptions configures the background data-growth maintenance.
type MaintenanceOptions struct {
	// AuditRetentionDays keeps AuditConn, AuditFile, LoginLog, ServerCmdAudit
	// and ServerAudit rows for this many days. 0 keeps them forever and
	// disables the audit/login purge loop; a positive value enables it. The
	// config layer supplies a default of 90 days.
	AuditRetentionDays int
	// Interval between runs. Zero selects one day.
	Interval time.Duration
	// BatchSize is the maximum number of rows selected (and deleted) per
	// statement. Zero selects 1000.
	BatchSize int
	// MaxBatches caps the batches per table per run. Zero selects 100.
	MaxBatches int
	// Now is injectable for tests. Nil selects time.Now().UTC().
	Now func() time.Time
}

func (o MaintenanceOptions) normalized() MaintenanceOptions {
	if o.Interval <= 0 {
		o.Interval = DefaultMaintenanceInterval
	}
	if o.BatchSize <= 0 {
		o.BatchSize = DefaultMaintenanceBatchSize
	}
	if o.MaxBatches <= 0 {
		o.MaxBatches = DefaultMaintenanceMaxBatches
	}
	if o.AuditRetentionDays < 0 {
		o.AuditRetentionDays = 0
	}
	if o.AuditRetentionDays > maxRetentionDays {
		o.AuditRetentionDays = maxRetentionDays
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	return o
}

// Maintenance is the running background purge. Stop ends it (tests,
// shutdown).
type Maintenance struct {
	opts     MaintenanceOptions
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
}

// StartMaintenance starts the daily maintenance pass, running once at startup
// first: containers commonly restart more often than the interval, so a
// ticker-only schedule could never run.
func StartMaintenance(opts MaintenanceOptions) *Maintenance {
	opts = opts.normalized()
	m := &Maintenance{
		opts: opts,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go m.loop()
	return m
}

func (m *Maintenance) loop() {
	defer close(m.done)
	m.RunOnce()
	ticker := time.NewTicker(m.opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			m.RunOnce()
		case <-m.stop:
			return
		}
	}
}

// RunOnce performs one bounded maintenance pass.
func (m *Maintenance) RunOnce() {
	runMaintenance(m.opts, m.opts.Now())
}

// Stop ends the background loop and waits for the current pass. Safe to call
// repeatedly.
func (m *Maintenance) Stop() {
	if m == nil {
		return
	}
	m.stopOnce.Do(func() { close(m.stop) })
	<-m.done
}

type purgeStats struct {
	deleted int64
	capped  bool
}

// runMaintenance is the testable pass body. Audit/login retention runs for a
// positive day count (the config default is 90; explicit 0 keeps that history
// forever). Dead-row cleanup always runs and only removes rows no path can
// still use: expired user tokens (InfoByAccessToken rejects an expired token,
// including legacy zero expiry), expired MFA challenges (MFA verification
// rejects them) and device deployments with a positive expires_at in the past
// (consumed or not; zero expiry never expires). It needs no opt-in and loses
// no usable data.
func runMaintenance(opts MaintenanceOptions, now time.Time) {
	opts = opts.normalized()
	if opts.AuditRetentionDays > 0 {
		cutoff := now.Add(-time.Duration(opts.AuditRetentionDays) * 24 * time.Hour)
		for _, target := range []struct {
			label string
			dest  any
		}{
			{"audit_conn", &model.AuditConn{}},
			{"audit_file", &model.AuditFile{}},
			{"login_log", &model.LoginLog{}},
			{"server_cmd_audit", &model.ServerCmdAudit{}},
			{"server_audit", &model.ServerAudit{}},
		} {
			purgeAndLog(opts, target.dest, "id", "created_at < ?", []any{cutoff}, target.label)
		}
	}

	purgeAndLog(opts, &model.UserToken{}, "id", "expired_at < ?", []any{now.Unix()}, "expired user_token")
	purgeAndLog(opts, &model.MFAChallenge{}, "user_id", "expires_at < ?", []any{now.Unix()}, "stale mfa_challenge")
	purgeAndLog(opts, &model.DeviceDeployment{}, "row_id", "expires_at > 0 AND expires_at < ?", []any{now.Unix()}, "expired device_deployment")
}

func purgeAndLog(opts MaintenanceOptions, dest any, key, condition string, args []any, label string) {
	stats, err := purgeBounded(dest, key, condition, args, opts.BatchSize, opts.MaxBatches)
	switch {
	case err != nil:
		if Logger != nil {
			Logger.Error("maintenance: purge failed", "what", label, "rows", stats.deleted, "error", err)
		}
	case stats.capped:
		if Logger != nil {
			Logger.Warn("maintenance: purge stopped at the batch cap; the next run continues", "what", label, "batches", opts.MaxBatches, "rows", stats.deleted)
		}
	case stats.deleted > 0:
		if Logger != nil {
			Logger.Info("maintenance: purged rows", "rows", stats.deleted, "what", label)
		}
	default:
		if Logger != nil {
			Logger.Debug("maintenance: no rows to purge", "what", label)
		}
	}
}

// purgeBounded deletes matching rows in batches of at most batchSize, at most
// maxBatches times. It selects a bounded key window first because
// DELETE ... LIMIT is not portable across SQLite, MySQL and PostgreSQL.
func purgeBounded(dest any, key, condition string, args []any, batchSize, maxBatches int) (purgeStats, error) {
	stats := purgeStats{}
	for batch := 0; batch < maxBatches; batch++ {
		keys := make([]uint, 0, batchSize)
		if err := DB.Model(dest).Where(condition, args...).Order(key).Limit(batchSize).Pluck(key, &keys).Error; err != nil {
			return stats, err
		}
		if len(keys) == 0 {
			return stats, nil
		}
		if err := DB.Where(key+" IN ?", keys).Delete(dest).Error; err != nil {
			return stats, err
		}
		stats.deleted += int64(len(keys))
		if len(keys) < batchSize {
			return stats, nil
		}
	}
	stats.capped = true
	return stats, nil
}
