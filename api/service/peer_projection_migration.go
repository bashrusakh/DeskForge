package service

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// The one-shot peer GUID projection is a serving-only data migration. Its
// durable state lives in data_migrations:
//
//   - pending is recorded by the schema migration that crosses version 295,
//     before the new version row, so a later start can still tell that the
//     projection never completed even though the schema is already current;
//   - completed is recorded in the same transaction as the projection writes
//     (or without running it for an install that crossed 295 before these
//     markers existed).
//
// Completed is terminal: pending is never recorded over it, and a pending row
// is removed only by the transaction that records completion.
const (
	PeerProjectionPendingMarker   = "peer-guid-projection-v1-pending"
	PeerProjectionCompletedMarker = "peer-guid-projection-v1-done"
)

// PreparePeerProjectionMigration records the durable state of the one-shot
// projection during the schema migration, before the new version row.
// alreadyProjected must be true only when the recorded pre-migration version
// already crossed the projection gate (295): then the projection ran under the
// old versioned preflight (or the install was fresh after it), so it must not
// run again. An existing pending state is preserved regardless of
// alreadyProjected: a later schema bump must never turn a projection that
// never completed into a completed one.
func PreparePeerProjectionMigration(db *gorm.DB, alreadyProjected bool) error {
	return db.Transaction(func(tx *gorm.DB) error {
		pending, completed, err := peerProjectionMarkers(tx)
		if err != nil {
			return err
		}
		if completed || pending {
			return nil
		}
		name := PeerProjectionPendingMarker
		if alreadyProjected {
			name = PeerProjectionCompletedMarker
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
			Create(&model.DataMigration{Name: name}).Error; err != nil {
			return fmt.Errorf("peer projection: record %s: %w", name, err)
		}
		return nil
	})
}

// CompletePeerProjectionMigration is the serving-only startup gate. A pending
// state runs the projection, waiting up to timeout for HBBS to answer and
// retrying every retryInterval; completion is recorded in the same transaction
// as the projection data, so a failed run leaves pending state and is retried
// on the next start. No marker means the install crossed 295 before these
// markers existed: completion is recorded without contacting HBBS because the
// projection already ran under the versioned preflight. A completed state does
// nothing.
//
// The caller must have run the schema migration first (DatabaseAutoUpdate):
// after it, the recorded schema version no longer distinguishes an install
// that just crossed 295 from one that crossed it long ago, which is exactly
// what the markers preserve.
func CompletePeerProjectionMigration(
	db *gorm.DB,
	source RegistrationSource,
	timeout, retryInterval time.Duration,
) (PeerProjectionReport, error) {
	report := PeerProjectionReport{}
	pending, completed, err := peerProjectionMarkers(db)
	if err != nil {
		return report, err
	}
	if completed {
		return report, nil
	}
	if !pending {
		return report, db.Transaction(recordPeerProjectionCompleted)
	}
	// Pending with no peer rows is trivially complete: the projection only
	// classifies existing rows, and later rows are reconciled by the ongoing
	// sync. It must not contact HBBS for nothing.
	if !db.Migrator().HasTable(&model.Peer{}) {
		return report, db.Transaction(recordPeerProjectionCompleted)
	}
	var peers int64
	if err := db.Model(&model.Peer{}).Count(&peers).Error; err != nil {
		return report, fmt.Errorf("peer projection: count peers: %w", err)
	}
	if peers == 0 {
		return report, db.Transaction(recordPeerProjectionCompleted)
	}
	if source == nil {
		return report, errors.New("peer projection: no registration source")
	}
	deadline := time.Now().Add(timeout)
	for {
		report, err = migratePeerProjection(db, source, recordPeerProjectionCompleted)
		if err == nil {
			return report, nil
		}
		if !time.Now().Before(deadline) {
			return report, fmt.Errorf(
				"peer GUID projection did not complete within %s (schema version already recorded; retry after HBBS is reachable): %w",
				timeout, err,
			)
		}
		time.Sleep(retryInterval)
	}
}

// peerProjectionMarkers reads the durable one-shot projection state.
func peerProjectionMarkers(db *gorm.DB) (pending, completed bool, err error) {
	var names []string
	if err := db.Model(&model.DataMigration{}).
		Where("name IN ?", []string{PeerProjectionPendingMarker, PeerProjectionCompletedMarker}).
		Pluck("name", &names).Error; err != nil {
		return false, false, fmt.Errorf("peer projection: read migration state: %w", err)
	}
	for _, name := range names {
		switch name {
		case PeerProjectionPendingMarker:
			pending = true
		case PeerProjectionCompletedMarker:
			completed = true
		}
	}
	return pending, completed, nil
}

// recordPeerProjectionCompleted records the terminal state. During the
// one-shot migration it runs inside the projection transaction, so the marker
// is durable only when the projection writes are.
func recordPeerProjectionCompleted(tx *gorm.DB) error {
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
		Create(&model.DataMigration{Name: PeerProjectionCompletedMarker}).Error; err != nil {
		return fmt.Errorf("peer projection: record completion: %w", err)
	}
	if err := tx.Delete(&model.DataMigration{Name: PeerProjectionPendingMarker}).Error; err != nil {
		return fmt.Errorf("peer projection: clear pending state: %w", err)
	}
	return nil
}
