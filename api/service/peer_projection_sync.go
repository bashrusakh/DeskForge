package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// PeerSyncReport summarizes one synchronization of the derived HBBS GUID
// projection. Counts describe the rows the sync manages: registrations in the
// snapshot and API peer rows with a derived GUID. Quarantined legacy rows
// (NULL GUID) are outside the sync and are not counted. Log is safe for the
// application log because it contains no GUID, UUID, peer id or primary key.
// Created is nonzero when the sync inserted a projection row, including a row
// the legacy admin peer delete removed and the next tick recreated.
type PeerSyncReport struct {
	Registrations int
	Created       int
	Updated       int
	Gone          int
	Unchanged     int
	Log           string
}

// peerSyncWriteBatchSize bounds one write transaction. The sync never holds a
// transaction over the whole snapshot plus a full-table scan.
const peerSyncWriteBatchSize = 100

// preparedPeerRegistration is one validated registration ready to apply.
// UuidHex is the canonical lower-case hex HBBS uses on the wire; UuidStored is
// the client JSON representation persisted in Peer.Uuid (standard padded
// base64, see the representation contract on normalizePeerUuid).
type preparedPeerRegistration struct {
	Guid       string
	Id         string
	UuidHex    string
	UuidStored string
}

// preparePeerRegistration canonicalizes one HBBS registration for comparison
// and for storage.
func preparePeerRegistration(registration PeerRegistration) (preparedPeerRegistration, error) {
	normalized, err := normalizePeerUuid(registration.Uuid)
	if err != nil {
		return preparedPeerRegistration{}, fmt.Errorf("peer projection sync: canonicalize HBBS registration UUID: %w", err)
	}
	return preparedPeerRegistration{
		Guid:       registration.Guid,
		Id:         registration.Id,
		UuidHex:    normalized,
		UuidStored: peerUuidStorageRepresentation(normalized),
	}, nil
}

// SyncPeerProjection reconciles the derived HBBS GUID projection with one
// complete HBBS registration snapshot.
//
// The snapshot is collected with the shared complete-snapshot rules
// (collectPeerRegistrations for a pageable source, total stability included)
// and validated for canonical, unique GUIDs before anything is written. Any
// source or validation error returns without touching the database.
//
// For every registration the row carrying that GUID is updated in place with
// the HBBS-owned identity fields only: Id, Uuid, MatchState matched and an
// empty QuarantineReason. Owner, assignment, group, alias, hostname, username,
// inventory, last-online and timestamp fields are never changed. Uuid keeps the
// stored client representation: an existing value whose bytes already equal
// the HBBS registration UUID is not written at all (legacy hex rows included),
// and differing bytes are rewritten as standard padded base64. An empty HBBS
// UUID asserts nothing and never clears the stored client UUID. A GUID without
// a row inserts a projection row with assignment none and no inventory; a
// concurrent insert of the same unique GUID is retried as an update.
//
// Afterwards rows with a GUID absent from the snapshot are confirmed with a
// point read (RegistrationLookup). A registration still present at HBBS keeps
// its row matched and is re-applied instead of being marked gone; a confirmed
// absence is marked registration_gone in bounded batches; a transport or
// malformed answer aborts the gone pass before any row is marked gone. This
// matters because HBBS paging is not a snapshot: a shifted window can omit a
// live registration. A later complete snapshot containing the GUID restores a
// gone row. NULL-GUID (quarantined legacy) rows are never touched.
//
// Writes run in short bounded transactions (peerSyncWriteBatchSize rows), not
// one transaction over the whole snapshot. Partial completion is safe and
// convergent: every row update is idempotent and the next run repairs what a
// failed or interrupted run left behind.
//
// The sync is idempotent: a second run over the same snapshot writes nothing
// and reports every managed row as unchanged.
func SyncPeerProjection(db *gorm.DB, source RegistrationSource) (PeerSyncReport, error) {
	if db == nil {
		return PeerSyncReport{}, errors.New("peer projection sync: no database")
	}
	if source == nil {
		return PeerSyncReport{}, errors.New("peer projection sync: no registration source")
	}
	registrations, err := collectRegistrationSnapshot(source)
	if err != nil {
		return PeerSyncReport{}, fmt.Errorf("list HBBS registrations: %w", err)
	}
	registrationGuids, err := validatePeerRegistrations(registrations)
	if err != nil {
		return PeerSyncReport{}, err
	}
	prepared := make([]preparedPeerRegistration, 0, len(registrations))
	for _, registration := range registrations {
		ready, err := preparePeerRegistration(registration)
		if err != nil {
			return PeerSyncReport{}, err
		}
		prepared = append(prepared, ready)
	}
	// Absence is only trusted after a point read, so a source that cannot
	// confirm one registration fails before any write.
	lookup, ok := source.(RegistrationLookup)
	if !ok {
		return PeerSyncReport{}, errors.New("peer projection sync: registration source cannot confirm a single registration")
	}

	report := PeerSyncReport{Registrations: len(prepared)}
	if err := applyPeerRegistrationBatches(db, prepared, &report); err != nil {
		return PeerSyncReport{}, fmt.Errorf("apply peer projection sync: %w", err)
	}
	if err := reconcileAbsentPeerRegistrations(db, lookup, registrationGuids, &report); err != nil {
		return PeerSyncReport{}, fmt.Errorf("apply peer projection sync: %w", err)
	}
	report.buildLog()
	return report, nil
}

// applyPeerRegistrationBatches applies registrations in short bounded
// transactions. A failed batch rolls back only itself; earlier batches stay
// applied, which is safe because every row update is idempotent and the next
// run converges.
func applyPeerRegistrationBatches(db *gorm.DB, prepared []preparedPeerRegistration, report *PeerSyncReport) error {
	for start := 0; start < len(prepared); start += peerSyncWriteBatchSize {
		end := start + peerSyncWriteBatchSize
		if end > len(prepared) {
			end = len(prepared)
		}
		batch := prepared[start:end]
		var batchReport PeerSyncReport
		err := db.Transaction(func(tx *gorm.DB) error {
			for _, registration := range batch {
				if err := applyPeerRegistration(tx, registration, &batchReport); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		report.Created += batchReport.Created
		report.Updated += batchReport.Updated
		report.Unchanged += batchReport.Unchanged
	}
	return nil
}

// applyPeerRegistration updates or inserts the row for one registration. Only
// HBBS-owned identity columns are written.
func applyPeerRegistration(tx *gorm.DB, registration preparedPeerRegistration, report *PeerSyncReport) error {
	var rows []model.Peer
	if err := tx.Select("row_id", "id", "uuid", "match_state", "quarantine_reason").
		Where("guid = ?", registration.Guid).
		Limit(1).
		Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 1 {
		return syncPeerRegistrationRow(tx, rows[0], registration, report)
	}

	guid := registration.Guid
	created := model.Peer{
		Id:              registration.Id,
		Uuid:            registration.UuidStored,
		Guid:            &guid,
		MatchState:      model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateNone,
	}
	// The insert runs in a savepoint: when a concurrent writer inserted the
	// same unique GUID first, rolling back to the savepoint keeps the outer
	// transaction usable (PostgreSQL aborts a transaction after a failed
	// statement) and the update can be retried.
	createErr := tx.Transaction(func(savepoint *gorm.DB) error {
		return savepoint.Create(&created).Error
	})
	if createErr == nil {
		report.Created++
		return nil
	}
	var conflicting []model.Peer
	if err := tx.Select("row_id", "id", "uuid", "match_state", "quarantine_reason").
		Where("guid = ?", registration.Guid).
		Limit(1).
		Find(&conflicting).Error; err != nil {
		return err
	}
	if len(conflicting) == 0 {
		return createErr
	}
	return syncPeerRegistrationRow(tx, conflicting[0], registration, report)
}

// syncPeerRegistrationRow applies one registration to an existing row. It
// writes only HBBS-owned fields that actually differ, so the report
// distinguishes a change from an unchanged row and a second run writes
// nothing. Uuid is compared by bytes: a stored hex or base64 value with the
// same bytes is left in place, and only a real byte difference is rewritten as
// the client representation.
func syncPeerRegistrationRow(tx *gorm.DB, row model.Peer, registration preparedPeerRegistration, report *PeerSyncReport) error {
	updates := map[string]any{}
	if row.Id != registration.Id {
		updates["id"] = registration.Id
	}
	if registration.UuidHex != "" && !peerUuidBytesEqual(row.Uuid, registration.UuidHex) {
		updates["uuid"] = registration.UuidStored
	}
	if row.MatchState != model.PeerMatchStateMatched {
		updates["match_state"] = model.PeerMatchStateMatched
	}
	if row.QuarantineReason != "" {
		updates["quarantine_reason"] = ""
	}
	if len(updates) == 0 {
		report.Unchanged++
		return nil
	}
	if err := tx.Model(&model.Peer{}).Where("row_id = ?", row.RowId).
		UpdateColumns(updates).Error; err != nil {
		return err
	}
	report.Updated++
	return nil
}

// peerAbsence is one row confirmed absent from HBBS and pending the gone mark.
type peerAbsence struct {
	RowId uint
	Guid  string
}

// reconcileAbsentPeerRegistrations marks rows whose derived GUID is no longer
// at HBBS as registration_gone. It never trusts the paged snapshot alone:
//
//   - Phase 1 only point-reads (outside a write transaction) every GUID absent
//     from the snapshot. A registration the point read returns keeps the row
//     matched and its identity fields are re-applied. A not-found answer is
//     recorded. The first transport or malformed answer returns an error
//     before any gone mark is written, so all rows stay matched.
//   - Phase 2 marks the confirmed absences in short bounded transactions. The
//     update is guarded by the GUID seen during confirmation; a row that
//     changed meanwhile is left to the next run.
//
// Only match_state is written, so metadata, owner and assignment survive. The
// transition is reversible: the next complete snapshot containing the GUID
// sets the row back to matched. Rows without a GUID (quarantined legacy) are
// skipped. The confirmed-absence list is one small record per candidate row;
// the table itself is still streamed in batches.
func reconcileAbsentPeerRegistrations(
	db *gorm.DB,
	lookup RegistrationLookup,
	registrationGuids map[string]struct{},
	report *PeerSyncReport,
) error {
	var absent []peerAbsence
	if err := forEachPeerProjectionBatch(db, func(rows []model.Peer) error {
		for _, row := range rows {
			if row.Guid == nil {
				continue
			}
			guid := *row.Guid
			if _, present := registrationGuids[guid]; present {
				continue
			}
			registration, err := lookup.GetRegistration(guid)
			if err != nil {
				if !errors.Is(err, ErrPeerNotFound) {
					return fmt.Errorf("confirm registration by point read: %w", err)
				}
				if row.MatchState == model.PeerMatchStateRegistrationGone {
					report.Unchanged++
					continue
				}
				absent = append(absent, peerAbsence{RowId: row.RowId, Guid: guid})
				continue
			}
			if registration == nil || registration.Guid != guid {
				return fmt.Errorf("%w: point read answered a different registration", ErrPeerResponseMalformed)
			}
			ready, err := preparePeerRegistration(*registration)
			if err != nil {
				return err
			}
			if err := syncPeerRegistrationRow(db, row, ready, report); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for start := 0; start < len(absent); start += peerSyncWriteBatchSize {
		end := start + peerSyncWriteBatchSize
		if end > len(absent) {
			end = len(absent)
		}
		batch := absent[start:end]
		err := db.Transaction(func(tx *gorm.DB) error {
			for _, candidate := range batch {
				result := tx.Model(&model.Peer{}).
					Where("row_id = ? AND guid = ?", candidate.RowId, candidate.Guid).
					UpdateColumns(map[string]any{
						"match_state": model.PeerMatchStateRegistrationGone,
					})
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected == 0 {
					continue
				}
				report.Gone++
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// buildLog renders the compact, value-free report line.
func (r *PeerSyncReport) buildLog() {
	r.Log = fmt.Sprintf(
		"registrations=%d created=%d updated=%d gone=%d unchanged=%d",
		r.Registrations, r.Created, r.Updated, r.Gone, r.Unchanged,
	)
}
