package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"
)

const (
	queuedLockWaitDeadline   = 15 * time.Second
	queuedLockReleaseWait    = 5 * time.Second
	queuedLockCleanupTimeout = 5 * time.Second
	queuedLockPollInterval   = 5 * time.Millisecond
)

var (
	_ gorm.ConnPoolBeginner = (*queuedConnPool)(nil)
	_ gorm.Tx               = (*queuedConnTx)(nil)
)

// queuedLockBarrier observes a contender reaching the lock held by a queued
// test holder. waiting closes on the first server-confirmed lock wait; stop
// restores the shared GORM pool and joins the observer.
type queuedLockBarrier struct {
	waiting <-chan struct{}
	failed  <-chan error
	stop    func()
}

// runQueuedLocked keeps one transaction open in holderSetup, starts run, and
// releases the holder only after run is observed blocked on the lock wait. If
// run finishes first, the test fails instead of passing on a timed window.
func runQueuedLocked(t *testing.T, db *gorm.DB, holderSetup func(tx *gorm.DB) error, run func() error) error {
	t.Helper()

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHolder := func() { releaseOnce.Do(func() { close(release) }) }

	lockHeld := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- db.Transaction(func(tx *gorm.DB) error {
			if err := holderSetup(tx); err != nil {
				return err
			}
			close(lockHeld)
			<-release
			return nil
		})
	}()

	holderCollected := false
	var holderErr error
	collectHolder := func(timeout time.Duration) bool {
		if holderCollected {
			return true
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case holderErr = <-holderDone:
			holderCollected = true
			return true
		case <-timer.C:
			return false
		}
	}
	releaseHolderAndWait := func() error {
		releaseHolder()
		collectHolder(queuedLockReleaseWait)
		return holderErr
	}

	var barrier *queuedLockBarrier
	var result chan error
	contenderCollected := false
	defer func() {
		releaseHolder()
		collectHolder(queuedLockReleaseWait)
		if result != nil && !contenderCollected {
			timer := time.NewTimer(queuedLockReleaseWait)
			defer timer.Stop()
			select {
			case <-result:
				contenderCollected = true
			case <-timer.C:
			}
		}
		if barrier != nil {
			barrier.stop()
		}
	}()

	holderTimer := time.NewTimer(queuedLockReleaseWait)
	defer holderTimer.Stop()
	select {
	case <-lockHeld:
	case err := <-holderDone:
		holderCollected, holderErr = true, err
		t.Fatalf("queued holder failed before acquiring its lock: %v", err)
	case <-holderTimer.C:
		releaseHolder()
		if collectHolder(queuedLockReleaseWait) && holderErr != nil {
			t.Fatalf("queued holder failed before acquiring its lock: %v", holderErr)
		}
		t.Fatalf("queued holder did not acquire its lock within %s", queuedLockReleaseWait)
	}

	barrier = startQueuedLockBarrier(t, db)
	result = make(chan error, 1)
	go func() { result <- run() }()

	waitTimer := time.NewTimer(queuedLockWaitDeadline)
	defer waitTimer.Stop()
	var earlyErr error
	reachedWait := false
	select {
	case <-barrier.waiting:
		select {
		case earlyErr = <-result:
			contenderCollected = true
		default:
			reachedWait = true
		}
	case earlyErr = <-result:
		contenderCollected = true
	case err := <-barrier.failed:
		_ = releaseHolderAndWait()
		t.Fatalf("queued lock wait observer failed: %v", err)
	case <-waitTimer.C:
		_ = releaseHolderAndWait()
		t.Fatalf("queued contender did not reach the lock wait within %s", queuedLockWaitDeadline)
	}

	if !reachedWait {
		holderErr := releaseHolderAndWait()
		t.Fatalf("queued contender completed without blocking on the lock wait: %v (holder: %v)", earlyErr, holderErr)
	}

	releaseHolder()
	if !collectHolder(queuedLockReleaseWait) {
		t.Fatalf("queued holder did not release its lock within %s", queuedLockReleaseWait)
	}
	if holderErr != nil {
		t.Fatalf("queued holder failed: %v", holderErr)
	}

	resumeTimer := time.NewTimer(queuedLockReleaseWait)
	defer resumeTimer.Stop()
	select {
	case err := <-result:
		contenderCollected = true
		return err
	case <-resumeTimer.C:
		t.Fatal("queued contender did not resume after the holder released its lock")
		return nil
	}
}

func startQueuedLockBarrier(t *testing.T, db *gorm.DB) *queuedLockBarrier {
	t.Helper()
	switch db.Dialector.Name() {
	case "sqlite":
		return startConnPoolBarrier(t, db, sqliteLockWaitTx)
	case "mysql":
		return startConnPoolBarrier(t, db, mysqlLockWaitTx)
	case "postgres":
		return startPostgresLockWaitBarrier(t, db)
	default:
		t.Fatalf("queued lock barrier: unsupported engine %q", db.Dialector.Name())
		return nil
	}
}

type queuedLockTxBeginner func(ctx context.Context, opts *sql.TxOptions, sqlDB *sql.DB, signal func()) (gorm.ConnPool, error)

// queuedConnPool implements gorm.ConnPoolBeginner (not gorm.TxBeginner) so
// GORM's Begin hands new transactions to the engine-specific lock waiter.
type queuedConnPool struct {
	gorm.ConnPool
	sqlDB  *sql.DB
	begin  queuedLockTxBeginner
	signal func()
}

func (p *queuedConnPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	return p.begin(ctx, opts, p.sqlDB, p.signal)
}

func startConnPoolBarrier(t *testing.T, db *gorm.DB, begin queuedLockTxBeginner) *queuedLockBarrier {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("queued lock barrier: database handle: %v", err)
	}
	waiting := make(chan struct{})
	var signalOnce sync.Once
	signal := func() { signalOnce.Do(func() { close(waiting) }) }
	pool := &queuedConnPool{
		ConnPool: db.Statement.ConnPool,
		sqlDB:    sqlDB,
		begin:    begin,
		signal:   signal,
	}
	statementPool, configPool := db.Statement.ConnPool, db.Config.ConnPool
	db.Statement.ConnPool = pool
	db.Config.ConnPool = pool
	var stopOnce sync.Once
	return &queuedLockBarrier{
		waiting: waiting,
		failed:  make(chan error, 1),
		stop: func() {
			stopOnce.Do(func() {
				db.Statement.ConnPool = statementPool
				db.Config.ConnPool = configPool
			})
		},
	}
}

// sqliteLockWaitTx makes BEGIN IMMEDIATE return SQLITE_BUSY immediately on the
// contender connection instead of waiting inside a busy timeout, then retries
// the begin so the contender itself is the blocked party.
func sqliteLockWaitTx(ctx context.Context, opts *sql.TxOptions, sqlDB *sql.DB, signal func()) (gorm.ConnPool, error) {
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var busyTimeout int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read sqlite busy_timeout: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 0"); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("set sqlite busy_timeout: %w", err)
	}
	restore := func(ctx context.Context) error {
		_, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", busyTimeout))
		return err
	}
	for {
		tx, err := conn.BeginTx(ctx, opts)
		if err == nil {
			return &queuedConnTx{tx: tx, conn: conn, restore: restore}, nil
		}
		if !isSQLiteBusy(err) {
			return nil, errors.Join(err, cleanupQueuedConn(conn, restore))
		}
		signal()
		if err := waitQueuedRetry(ctx); err != nil {
			return nil, errors.Join(err, cleanupQueuedConn(conn, restore))
		}
	}
}

func isSQLiteBusy(err error) bool {
	var sqliteErr sqlite3.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrBusy
}

// mysqlLockWaitTx uses the server's lock wait timeout as a privilege-free
// contention probe: error 1205 confirms the contender waited on the holder's
// row lock, and the statement is retried in the same usable transaction.
func mysqlLockWaitTx(ctx context.Context, opts *sql.TxOptions, sqlDB *sql.DB, signal func()) (gorm.ConnPool, error) {
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var waitTimeout int
	if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.innodb_lock_wait_timeout").Scan(&waitTimeout); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read mysql innodb_lock_wait_timeout: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "SET SESSION innodb_lock_wait_timeout = 1"); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("set mysql innodb_lock_wait_timeout: %w", err)
	}
	restore := func(ctx context.Context) error {
		_, err := conn.ExecContext(ctx, fmt.Sprintf("SET SESSION innodb_lock_wait_timeout = %d", waitTimeout))
		return err
	}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, errors.Join(err, cleanupQueuedConn(conn, restore))
	}
	return &queuedConnTx{
		tx:         tx,
		conn:       conn,
		restore:    restore,
		isLockWait: isMySQLLockWaitTimeout,
		signal:     signal,
	}, nil
}

func isMySQLLockWaitTimeout(err error) bool {
	var mysqlErr *mysqlDriver.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1205
}

func waitQueuedRetry(ctx context.Context) error {
	timer := time.NewTimer(queuedLockPollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func cleanupQueuedConn(conn *sql.Conn, restore func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), queuedLockCleanupTimeout)
	defer cancel()
	var restoreErr error
	if restore != nil {
		restoreErr = restore(ctx)
	}
	return errors.Join(restoreErr, conn.Close())
}

type queuedConnTx struct {
	tx          *sql.Tx
	conn        *sql.Conn
	restore     func(context.Context) error
	isLockWait  func(error) bool
	signal      func()
	cleanupOnce sync.Once
	cleanupErr  error
}

func (t *queuedConnTx) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return t.tx.PrepareContext(ctx, query)
}

func (t *queuedConnTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if t.isLockWait == nil {
		return t.tx.ExecContext(ctx, query, args...)
	}
	for {
		result, err := t.tx.ExecContext(ctx, query, args...)
		if err == nil || !t.isLockWait(err) {
			return result, err
		}
		t.signal()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
	}
}

func (t *queuedConnTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if t.isLockWait == nil {
		return t.tx.QueryContext(ctx, query, args...)
	}
	for {
		rows, err := t.tx.QueryContext(ctx, query, args...)
		if err == nil || !t.isLockWait(err) {
			return rows, err
		}
		t.signal()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
	}
}

func (t *queuedConnTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(ctx, query, args...)
}

func (t *queuedConnTx) StmtContext(ctx context.Context, stmt *sql.Stmt) *sql.Stmt {
	return t.tx.StmtContext(ctx, stmt)
}

func (t *queuedConnTx) Commit() error {
	err := t.tx.Commit()
	return errors.Join(err, t.releaseConn())
}

func (t *queuedConnTx) Rollback() error {
	err := t.tx.Rollback()
	return errors.Join(err, t.releaseConn())
}

func (t *queuedConnTx) releaseConn() error {
	t.cleanupOnce.Do(func() { t.cleanupErr = cleanupQueuedConn(t.conn, t.restore) })
	return t.cleanupErr
}

func startPostgresLockWaitBarrier(t *testing.T, db *gorm.DB) *queuedLockBarrier {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("queued lock barrier: postgres handle: %v", err)
	}
	waiting := make(chan struct{})
	failed := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		const query = `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database()
			  AND pid <> pg_backend_pid()
			  AND state = 'active'
			  AND wait_event_type = 'Lock'
		)`
		ticker := time.NewTicker(queuedLockPollInterval)
		defer ticker.Stop()
		for {
			var blocked bool
			err := sqlDB.QueryRowContext(ctx, query).Scan(&blocked)
			if err == nil && blocked {
				close(waiting)
				return
			}
			if err != nil && ctx.Err() == nil {
				failed <- fmt.Errorf("postgres lock wait observer: %w", err)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			<-done
		})
	}
	return &queuedLockBarrier{waiting: waiting, failed: failed, stop: stop}
}
