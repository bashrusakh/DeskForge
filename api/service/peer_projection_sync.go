package service

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// PeerSyncReport summarizes one synchronization of the derived HBBS GUID
// projection. Counts describe the rows the sync manages: registrations in the
// snapshot and API peer rows with a derived GUID. Quarantined legacy rows
// (NULL GUID) are outside the sync and are not counted. Log is safe for the
// application log because it contains no GUID, UUID, peer id or primary key.
// Created is nonzero when the sync inserted a projection row, including a row
// the legacy admin peer delete removed and the next tick recreated. Presence
// counts rows whose derived presence fields (HbbsOnline or LastHbbsSeen)
// changed, including rows also counted in Updated; it is not an identity
// change. A steady-state run reports no Created/Updated/Gone/Presence and
// writes no peer row.
type PeerSyncReport struct {
	Registrations int
	Created       int
	Updated       int
	Gone          int
	Unchanged     int
	Presence      int
	Log           string
}

// peerSyncWriteBatchSize bounds one write transaction. The sync never holds a
// transaction over the whole snapshot plus a full-table scan.
const peerSyncWriteBatchSize = 100

// preparedPeerRegistration is one validated registration ready to apply.
// UuidHex is the canonical lower-case hex HBBS uses on the wire; UuidStored is
// the client JSON representation persisted in Peer.Uuid (standard padded
// base64, see the representation contract on normalizePeerUuid). Online,
// LastSeen and Status are the registration's HBBS facts from the same
// snapshot; StatusAt is the snapshot instant that observed Status.
type preparedPeerRegistration struct {
	Guid       string
	Id         string
	UuidHex    string
	UuidStored string
	Online     bool
	LastSeen   int64
	Status     int
	StatusAt   int64
}

// preparePeerRegistration canonicalizes one HBBS registration for comparison
// and for storage.
func preparePeerRegistration(registration PeerRegistration, at int64) (preparedPeerRegistration, error) {
	normalized, err := normalizePeerUuid(registration.Uuid)
	if err != nil {
		return preparedPeerRegistration{}, fmt.Errorf("peer projection sync: canonicalize HBBS registration UUID: %w", err)
	}
	return preparedPeerRegistration{
		Guid:       registration.Guid,
		Id:         registration.Id,
		UuidHex:    normalized,
		UuidStored: peerUuidStorageRepresentation(normalized),
		Online:     registration.Online,
		LastSeen:   registration.LastSeen,
		Status:     registration.Status,
		StatusAt:   at,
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
// The API projection is then read once in bounded pages (GUID-bearing rows
// only, projection columns only) and the snapshot is diffed against it in
// memory. For every registration the row carrying that GUID is updated in
// place with the HBBS-owned identity fields only: Id, Uuid, MatchState matched
// and an empty QuarantineReason. Owner, assignment, group, alias, hostname,
// username, inventory, last-online and timestamp fields are never changed.
// Uuid keeps the stored client representation: an existing value whose bytes
// already equal the HBBS registration UUID is not written at all (legacy hex
// rows included), and differing bytes are rewritten as standard padded base64.
// An empty HBBS UUID asserts nothing and never clears the stored client UUID.
// A GUID without a row inserts a projection row with assignment none and no
// inventory; a concurrent insert of the same unique GUID is retried as an
// update.
//
// Afterwards rows with a GUID absent from the snapshot are confirmed with a
// point read (RegistrationLookup). A registration still present at HBBS keeps
// its row matched and is re-applied instead of being marked gone; a confirmed
// absence is marked registration_gone in bounded batches; a transport or
// malformed answer aborts the gone pass before any row is marked gone. This
// matters because HBBS paging is not a snapshot: a shifted window can omit a
// live registration. A row already marked registration_gone is not point-read
// again; a later complete snapshot containing the GUID restores it. NULL-GUID
// (quarantined legacy) rows are never touched.
//
// Writes run in short bounded transactions (peerSyncWriteBatchSize rows), not
// one transaction over the whole snapshot, and only rows whose HBBS-owned
// values actually change enter one. Partial completion is safe and convergent:
// every row update is idempotent and the next run repairs what a failed or
// interrupted run left behind.
//
// The sync is idempotent for peer rows: a second run over the same snapshot
// writes no peer row and reports every managed row as unchanged. The singleton
// snapshot instant is still recorded once per complete run.
func SyncPeerProjection(db *gorm.DB, source RegistrationSource) (PeerSyncReport, error) {
	return syncPeerProjectionAt(db, source, time.Now().Unix())
}

// syncPeerProjectionAt applies one registration snapshot at a single instant
// (unix seconds). The instant is written to the PresenceSnapshot singleton once
// per complete run, so every row classified by one run shares one clock:
//
//   - each registration row stores HbbsOnline (the registration's online flag),
//     LastHbbsSeen (the registration last_seen) and HbbsStatus/HbbsStatusAt (the
//     registration status marker and the snapshot instant that confirmed it); a
//     row is written only when one of those values needs confirmation. A status
//     already confirmed at the snapshot instant or later is never overwritten by
//     an older observation;
//   - the singleton records the instant after the whole snapshot (including
//     the absence pass) is applied. A failed run leaves the previous instant,
//     whose presence ages into unknown, never into offline.
//
// A registration confirmed absent keeps its row but clears presence. The
// caller passes a captured instant so tests can exercise the boundaries.
func syncPeerProjectionAt(db *gorm.DB, source RegistrationSource, snapshot int64) (PeerSyncReport, error) {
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
		ready, err := preparePeerRegistration(registration, snapshot)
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
	// One bounded paged read of the API projection; every later decision is
	// made against this in-memory set, so one tick costs one projection scan
	// instead of one query per registration plus a full-table pass.
	projection, err := loadPeerProjection(db)
	if err != nil {
		return PeerSyncReport{}, fmt.Errorf("load peer projection: %w", err)
	}

	report := PeerSyncReport{Registrations: len(prepared)}
	if err := applyPeerRegistrationBatches(db, projection, prepared, &report); err != nil {
		return PeerSyncReport{}, fmt.Errorf("apply peer projection sync: %w", err)
	}
	if err := reconcileAbsentPeerRegistrations(db, lookup, projection, registrationGuids, snapshot, &report); err != nil {
		return PeerSyncReport{}, fmt.Errorf("apply peer projection sync: %w", err)
	}
	if err := recordPresenceSnapshot(db, snapshot); err != nil {
		return PeerSyncReport{}, fmt.Errorf("record presence snapshot: %w", err)
	}
	report.buildLog()
	return report, nil
}

// peerSyncProjectionColumns are the columns one tick loads: the HBBS-owned
// identity and presence fields plus the projection state the sync must
// preserve or transition. Inventory, owner, assignment and metadata are never
// loaded.
const peerSyncProjectionColumns = "guid, " + peerProjectionSelectColumns

// peerProjectionState is the GUID-bearing API projection as read once per
// tick: rows in row_id order for a deterministic absence pass, and a GUID
// index for the snapshot diff.
type peerProjectionState struct {
	rows   []model.Peer
	byGuid map[string]int
}

// loadPeerProjection reads the projection in bounded pages ordered by row_id.
// Rows without a GUID (quarantined legacy rows) are outside the sync and are
// not retained; every retained row is one projection-managed row.
func loadPeerProjection(db *gorm.DB) (*peerProjectionState, error) {
	state := &peerProjectionState{byGuid: map[string]int{}}
	err := forEachPeerProjectionBatch(db, peerSyncProjectionColumns, func(rows []model.Peer) error {
		for _, row := range rows {
			if row.Guid == nil {
				continue
			}
			state.byGuid[*row.Guid] = len(state.rows)
			state.rows = append(state.rows, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

// applyPeerRegistrationBatches diffs the validated snapshot against the loaded
// projection in memory. Only registrations whose HBBS-owned values actually
// change enter a short bounded write transaction; unchanged rows are counted
// without touching the database. A registration without a projection row is
// inserted, or retried as an update after a concurrent insert of the same
// unique GUID.
func applyPeerRegistrationBatches(
	db *gorm.DB,
	projection *peerProjectionState,
	prepared []preparedPeerRegistration,
	report *PeerSyncReport,
) error {
	var plans []peerRegistrationPlan
	var creates []preparedPeerRegistration
	for _, registration := range prepared {
		index, exists := projection.byGuid[registration.Guid]
		if !exists {
			creates = append(creates, registration)
			continue
		}
		plan := planPeerRegistrationRow(projection.rows[index], registration)
		if plan.empty() {
			report.Unchanged++
			continue
		}
		plans = append(plans, plan)
	}
	if err := applyPeerRegistrationPlans(db, plans, report); err != nil {
		return err
	}
	return applyPeerCreateBatches(db, creates, report)
}

// applyPeerRegistrationPlans applies planned row writes in short bounded
// transactions. A failed batch rolls back only itself; earlier batches stay
// applied, which is safe because every row update is idempotent and the next
// run converges.
func applyPeerRegistrationPlans(db *gorm.DB, plans []peerRegistrationPlan, report *PeerSyncReport) error {
	for start := 0; start < len(plans); start += peerSyncWriteBatchSize {
		end := start + peerSyncWriteBatchSize
		if end > len(plans) {
			end = len(plans)
		}
		batch := plans[start:end]
		var batchReport PeerSyncReport
		err := db.Transaction(func(tx *gorm.DB) error {
			for _, plan := range batch {
				if err := applyPeerRegistrationPlan(tx, plan, &batchReport); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		report.Updated += batchReport.Updated
		report.Presence += batchReport.Presence
	}
	return nil
}

// applyPeerCreateBatches inserts registrations without a projection row in
// short bounded transactions.
func applyPeerCreateBatches(db *gorm.DB, creates []preparedPeerRegistration, report *PeerSyncReport) error {
	for start := 0; start < len(creates); start += peerSyncWriteBatchSize {
		end := start + peerSyncWriteBatchSize
		if end > len(creates) {
			end = len(creates)
		}
		batch := creates[start:end]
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
		report.Presence += batchReport.Presence
	}
	return nil
}

// peerProjectionSelectColumns are the columns the sync reads to classify and
// preserve a row: identity/match state plus the derived presence and status
// columns.
const peerProjectionSelectColumns = "row_id, id, uuid, match_state, quarantine_reason, " +
	"hbbs_online, last_hbbs_seen, hbbs_status, hbbs_status_at"

// recordPresenceSnapshot stores the instant of the completed snapshot in the
// singleton row. It is one UPDATE per run, never one write per device row. The
// first run creates the row; a missing row is repaired rather than silently
// disabling presence updates.
func recordPresenceSnapshot(db *gorm.DB, snapshot int64) error {
	result := db.Model(&model.PresenceSnapshot{}).
		Where("id = ?", model.PresenceSnapshotID).
		Update("synced_at", snapshot)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		return nil
	}
	// Some engines report no affected row when the stored value already
	// equals the new one, so distinguish that from a missing singleton.
	var existing int64
	if err := db.Model(&model.PresenceSnapshot{}).
		Where("id = ?", model.PresenceSnapshotID).
		Count(&existing).Error; err != nil {
		return err
	}
	if existing > 0 {
		return nil
	}
	return db.Create(&model.PresenceSnapshot{Id: model.PresenceSnapshotID, SyncedAt: snapshot}).Error
}

// applyPeerRegistration updates or inserts the row for one registration. Only
// HBBS-owned identity and presence columns are written.
func applyPeerRegistration(tx *gorm.DB, registration preparedPeerRegistration, report *PeerSyncReport) error {
	var rows []model.Peer
	if err := tx.Select(peerProjectionSelectColumns).
		Where("guid = ?", registration.Guid).
		Limit(1).
		Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 1 {
		return syncPeerRegistrationRow(tx, rows[0], registration, report)
	}

	guid := registration.Guid
	status := registration.Status
	created := model.Peer{
		Id:              registration.Id,
		Uuid:            registration.UuidStored,
		Guid:            &guid,
		MatchState:      model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateNone,
		HbbsOnline:      registration.Online,
		LastHbbsSeen:    registration.LastSeen,
		HbbsStatus:      &status,
		HbbsStatusAt:    registration.StatusAt,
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
	if err := tx.Select(peerProjectionSelectColumns).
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

// peerRegistrationPlan is the exact set of HBBS-owned writes one existing
// projection row needs. An empty plan means the row already carries every
// value the snapshot confirms, so no transaction is opened for it.
type peerRegistrationPlan struct {
	rowId           uint
	statusAt        int64
	updates         map[string]any
	statusUpdates   map[string]any
	identityChanged bool
	presenceChanged bool
}

// empty reports whether the row needs no write at all.
func (p peerRegistrationPlan) empty() bool {
	return len(p.updates) == 0 && p.statusUpdates == nil
}

// setUpdate records one column write in the plan.
func (p *peerRegistrationPlan) setUpdate(column string, value any) {
	if p.updates == nil {
		p.updates = map[string]any{}
	}
	p.updates[column] = value
}

// planPeerRegistrationRow classifies one existing row against one prepared
// registration and returns only the HBBS-owned writes that need confirmation.
// It writes nothing, so the same plan drives both the in-memory steady-state
// decision and the bounded transaction that applies a real change. The report
// distinguishes a change from an unchanged row and a second run at the same
// snapshot writes nothing. Uuid is compared by bytes: a stored hex or base64
// value with the same bytes is left in place, and only a real byte difference
// is rewritten as the client representation. Presence fields (including the
// registration status and its confirmation instant) are part of the same
// classification: a row that only changes them is counted in Presence, not
// Updated, because its identity did not change.
//
// Status rule: a status confirmed at the snapshot instant or later is at least
// as new as this snapshot and is never overwritten. Otherwise the registration
// confirms the value and both hbbs_status and hbbs_status_at are written when
// the marker differs, is still NULL (unknown), or has no confirmation instant
// yet. That includes a numeric value equal to the previous default, so a
// migrated row stops being unknown on its first confirmation. Once both fields
// are confirmed, an unchanged status writes nothing.
func planPeerRegistrationRow(row model.Peer, registration preparedPeerRegistration) peerRegistrationPlan {
	plan := peerRegistrationPlan{rowId: row.RowId, statusAt: registration.StatusAt}
	if row.Id != registration.Id {
		plan.setUpdate("id", registration.Id)
		plan.identityChanged = true
	}
	if registration.UuidHex != "" && !peerUuidBytesEqual(row.Uuid, registration.UuidHex) {
		plan.setUpdate("uuid", registration.UuidStored)
		plan.identityChanged = true
	}
	if row.MatchState != model.PeerMatchStateMatched {
		plan.setUpdate("match_state", model.PeerMatchStateMatched)
		plan.identityChanged = true
	}
	if row.QuarantineReason != "" {
		plan.setUpdate("quarantine_reason", "")
		plan.identityChanged = true
	}
	if row.HbbsOnline != registration.Online {
		plan.setUpdate("hbbs_online", registration.Online)
		plan.presenceChanged = true
	}
	if row.LastHbbsSeen != registration.LastSeen {
		plan.setUpdate("last_hbbs_seen", registration.LastSeen)
		plan.presenceChanged = true
	}
	if row.HbbsStatusAt < registration.StatusAt &&
		(row.HbbsStatus == nil || *row.HbbsStatus != registration.Status || row.HbbsStatusAt == 0) {
		plan.statusUpdates = map[string]any{
			"hbbs_status":    registration.Status,
			"hbbs_status_at": registration.StatusAt,
		}
	}
	return plan
}

// applyPeerRegistrationPlan writes one planned change and counts it. The
// status write repeats the instant guard in SQL (strictly older only) so a
// concurrent admin confirmation cannot be clobbered between the projection
// read and the update; a rejected guard counts no presence change.
func applyPeerRegistrationPlan(tx *gorm.DB, plan peerRegistrationPlan, report *PeerSyncReport) error {
	if len(plan.updates) > 0 {
		if err := tx.Model(&model.Peer{}).Where("row_id = ?", plan.rowId).
			UpdateColumns(plan.updates).Error; err != nil {
			return err
		}
	}
	presenceChanged := plan.presenceChanged
	if plan.statusUpdates != nil {
		result := tx.Model(&model.Peer{}).
			Where("row_id = ? AND hbbs_status_at < ?", plan.rowId, plan.statusAt).
			UpdateColumns(plan.statusUpdates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected > 0 {
			presenceChanged = true
		}
	}
	if plan.identityChanged {
		report.Updated++
	}
	if presenceChanged {
		report.Presence++
	}
	return nil
}

// syncPeerRegistrationRow applies one registration to an already-loaded row.
func syncPeerRegistrationRow(tx *gorm.DB, row model.Peer, registration preparedPeerRegistration, report *PeerSyncReport) error {
	plan := planPeerRegistrationRow(row, registration)
	if plan.empty() {
		report.Unchanged++
		return nil
	}
	return applyPeerRegistrationPlan(tx, plan, report)
}

// peerAbsence is one row confirmed absent from HBBS and pending the gone mark.
type peerAbsence struct {
	RowId uint
	Guid  string
}

// reconcileAbsentPeerRegistrations marks rows whose derived GUID is no longer
// at HBBS as registration_gone. It never trusts the paged snapshot alone:
//
//   - Phase 1 point-reads (outside a write transaction) every GUID absent from
//     the snapshot that is not already registration_gone. A registration the
//     point read returns keeps the row matched and is re-applied. A not-found
//     answer is recorded. The first transport or malformed answer returns an
//     error before any row is written, so all rows stay as they were.
//   - Phase 2 marks the confirmed absences in short bounded transactions. The
//     update is guarded by the GUID seen during confirmation; a row that
//     changed meanwhile is left to the next run.
//
// A row already marked registration_gone needs no per-tick confirmation: it is
// already out of the catalog, and a complete snapshot containing its GUID
// restores it. Skipping it keeps a stable set of gone registrations from
// costing one loopback point read per row on every tick forever.
//
// Only projection columns are written, so metadata, owner and assignment
// survive. The status projection is cleared to unknown: a gone registration
// has no status. The transition is reversible: the next complete snapshot
// containing the GUID sets the row back to matched. Rows without a GUID
// (quarantined legacy) are not loaded, so they are skipped. The
// confirmed-absence list is one small record per candidate row.
func reconcileAbsentPeerRegistrations(
	db *gorm.DB,
	lookup RegistrationLookup,
	projection *peerProjectionState,
	registrationGuids map[string]struct{},
	snapshot int64,
	report *PeerSyncReport,
) error {
	var absent []peerAbsence
	var restores []peerRegistrationPlan
	for _, row := range projection.rows {
		guid := *row.Guid
		if _, present := registrationGuids[guid]; present {
			continue
		}
		if row.MatchState == model.PeerMatchStateRegistrationGone {
			report.Unchanged++
			continue
		}
		registration, err := lookup.GetRegistration(guid)
		if err != nil {
			if !errors.Is(err, ErrPeerNotFound) {
				return fmt.Errorf("confirm registration by point read: %w", err)
			}
			absent = append(absent, peerAbsence{RowId: row.RowId, Guid: guid})
			continue
		}
		if registration == nil || registration.Guid != guid {
			return fmt.Errorf("%w: point read answered a different registration", ErrPeerResponseMalformed)
		}
		ready, err := preparePeerRegistration(*registration, snapshot)
		if err != nil {
			return err
		}
		plan := planPeerRegistrationRow(row, ready)
		if plan.empty() {
			report.Unchanged++
			continue
		}
		restores = append(restores, plan)
	}
	// A live registration omitted by a shifted window is re-applied before any
	// absence is marked. The writes are idempotent; a run that aborts before
	// this converges on the next tick.
	if err := applyPeerRegistrationPlans(db, restores, report); err != nil {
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
						"match_state":    model.PeerMatchStateRegistrationGone,
						"hbbs_online":    false,
						"last_hbbs_seen": 0,
						"hbbs_status":    nil,
						"hbbs_status_at": 0,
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
		"registrations=%d created=%d updated=%d gone=%d unchanged=%d presence=%d",
		r.Registrations, r.Created, r.Updated, r.Gone, r.Unchanged, r.Presence,
	)
}
