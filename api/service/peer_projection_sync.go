package service

import (
	"errors"
	"fmt"
	"strings"
	"sync"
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
// change. A steady-state run reports no Created/Updated/Gone but normally
// reports Presence: HBBS advances last_seen for online registrations, and
// those writes are batched (see flushPeerPresenceUpdates). The presence
// snapshot singleton is still written once per complete run.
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

// peerSyncConfirmWorkers bounds the concurrent HBBS point reads for one page:
// each read is a loopback connection that HBBS serves as its own task.
const peerSyncConfirmWorkers = 8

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
// The snapshot is collected from the source's lean page when it has one (a
// short page ends the collection, so no registration total is read; otherwise
// the shared complete-snapshot rules apply) and validated for canonical,
// unique GUIDs before anything is written. Any source or validation error
// returns without touching the database.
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
// Rows with a GUID absent from the snapshot are confirmed with a point read
// (RegistrationLookup) in the same pass. A registration still present at HBBS
// keeps its row matched and is re-applied instead of being marked gone; a
// confirmed absence is marked registration_gone in bounded batches; a
// transport or malformed answer aborts before any row is marked gone. This
// matters because HBBS paging is not a snapshot: a shifted window can omit a
// live registration. A row already marked registration_gone is not point-read
// again; a later complete snapshot containing the GUID restores it. NULL-GUID
// (quarantined legacy) rows are never touched.
//
// Writes run in short bounded transactions (peerSyncWriteBatchSize rows), not
// one transaction over the whole snapshot. Identity and status columns are
// written per changed row; changed presence columns are written one statement
// per bounded chunk. Partial completion is safe and convergent: every row
// update is idempotent and the next run repairs what a failed or interrupted
// run left behind.
//
// The sync is idempotent for peer identity: a second run over the same
// snapshot writes no identity row and reports every managed row as unchanged
// (a changed HBBS last_seen still counts as Presence). The singleton snapshot
// instant is recorded once per complete run.
func SyncPeerProjection(db *gorm.DB, source RegistrationSource) (PeerSyncReport, error) {
	return syncPeerProjectionAt(db, source, time.Now().Unix())
}

// syncPeerProjectionAt applies one registration snapshot at a single instant
// (unix seconds). One bounded pass over the API peer table serves both the
// match pass and the absence pass: every row is classified against the same
// in-memory snapshot, so the table is read once and no registration costs its
// own SELECT. The pass holds the prepared snapshot and the set of seen GUIDs
// (both bounded by the registered peers), the pending absence candidates and
// one page of rows.
//
// The instant is written to the PresenceSnapshot singleton once per complete
// run, so every row classified by one run shares one clock:
//
//   - each registration row stores HbbsOnline (the registration's online flag),
//     LastHbbsSeen (the registration last_seen) and HbbsStatus/HbbsStatusAt (the
//     registration status marker and the snapshot instant that confirmed it); a
//     row is written only when one of those values needs confirmation. A status
//     already confirmed at the snapshot instant or later is never overwritten by
//     an older observation;
//   - a registration the pass did not see is inserted afterwards;
//   - a GUID absent from the snapshot is confirmed with a point read before its
//     row is marked gone;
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
	registrations, err := collectRegistrationSnapshotLean(source)
	if err != nil {
		return PeerSyncReport{}, fmt.Errorf("list HBBS registrations: %w", err)
	}
	if _, err := validatePeerRegistrations(registrations); err != nil {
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

	// The prepared snapshot is held in memory: one entry per HBBS
	// registration, the same bound as the collected snapshot. byGuid resolves
	// each streamed API row in constant time so the table is read once instead
	// of once per registration, and seen (bounded by the same registrations)
	// proves which registrations still need an inserted row.
	byGuid := make(map[string]preparedPeerRegistration, len(prepared))
	for _, registration := range prepared {
		byGuid[registration.Guid] = registration
	}
	seen := make(map[string]struct{}, len(prepared))
	var absent []peerAbsence

	report := PeerSyncReport{Registrations: len(prepared)}
	err = forEachPeerProjectionBatch(db, peerSyncProjectionColumns, func(rows []model.Peer) error {
		confirmGuids := make([]string, 0, len(rows))
		for _, row := range rows {
			if row.Guid == nil {
				continue
			}
			guid := *row.Guid
			if _, present := byGuid[guid]; present {
				continue
			}
			if row.MatchState == model.PeerMatchStateRegistrationGone {
				continue
			}
			confirmGuids = append(confirmGuids, guid)
		}
		confirmations := confirmPeerRegistrations(lookup, confirmGuids)

		matches := make([]peerRegistrationMatch, 0, len(rows))
		confirmIndex := 0
		for _, row := range rows {
			if row.Guid == nil {
				continue
			}
			guid := *row.Guid
			if registration, present := byGuid[guid]; present {
				seen[guid] = struct{}{}
				matches = append(matches, peerRegistrationMatch{row: row, registration: registration})
				continue
			}
			if row.MatchState == model.PeerMatchStateRegistrationGone {
				report.Unchanged++
				continue
			}
			confirmation := confirmations[confirmIndex]
			confirmIndex++
			if confirmation.skipped {
				continue
			}
			if confirmation.err != nil {
				if !errors.Is(confirmation.err, ErrPeerNotFound) {
					return fmt.Errorf("confirm registration by point read: %w", confirmation.err)
				}
				absent = append(absent, peerAbsence{RowId: row.RowId, Guid: guid})
				continue
			}
			registration := confirmation.registration
			if registration == nil || registration.Guid != guid {
				return fmt.Errorf("%w: point read answered a different registration", ErrPeerResponseMalformed)
			}
			ready, err := preparePeerRegistration(*registration, snapshot)
			if err != nil {
				return err
			}
			matches = append(matches, peerRegistrationMatch{row: row, registration: ready})
		}
		return applyPeerProjectionBatch(db, matches, &report)
	})
	if err != nil {
		return PeerSyncReport{}, fmt.Errorf("apply peer projection sync: %w", err)
	}
	if err := insertUnseenPeerRegistrations(db, source, prepared, seen, &report); err != nil {
		return PeerSyncReport{}, fmt.Errorf("apply peer projection sync: %w", err)
	}
	if err := markAbsentPeerRegistrations(db, absent, &report); err != nil {
		return PeerSyncReport{}, fmt.Errorf("apply peer projection sync: %w", err)
	}
	if err := recordPresenceSnapshot(db, snapshot); err != nil {
		return PeerSyncReport{}, fmt.Errorf("record presence snapshot: %w", err)
	}
	report.buildLog()
	return report, nil
}

// peerConfirmationResult is one candidate GUID's point-read answer; skipped
// marks a read not started because another read in the page failed fatally.
type peerConfirmationResult struct {
	registration *PeerRegistration
	err          error
	skipped      bool
}

// peerConfirmationFailed reports whether one point-read answer must abort the page.
func peerConfirmationFailed(guid string, registration *PeerRegistration, err error) bool {
	if err != nil {
		return !errors.Is(err, ErrPeerNotFound)
	}
	return registration == nil || registration.Guid != guid
}

// confirmPeerRegistrations resolves one page's point reads with a bounded
// worker pool. A fatal answer stops scheduling; results stay indexed by
// candidate order so the caller applies rows deterministically.
func confirmPeerRegistrations(lookup RegistrationLookup, guids []string) []peerConfirmationResult {
	results := make([]peerConfirmationResult, len(guids))
	for i := range results {
		results[i].skipped = true
	}
	if len(guids) == 0 {
		return results
	}
	workers := peerSyncConfirmWorkers
	if workers > len(guids) {
		workers = len(guids)
	}
	jobs := make(chan int)
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopScheduling := func() { stopOnce.Do(func() { close(stop) }) }
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				case index, ok := <-jobs:
					if !ok {
						return
					}
					select {
					case <-stop:
						continue
					default:
					}
					registration, err := lookup.GetRegistration(guids[index])
					results[index] = peerConfirmationResult{registration: registration, err: err}
					if peerConfirmationFailed(guids[index], registration, err) {
						stopScheduling()
					}
				}
			}
		}()
	}
schedule:
	for index := range guids {
		select {
		case <-stop:
			break schedule
		case jobs <- index:
		}
	}
	close(jobs)
	wg.Wait()
	return results
}

// peerRegistrationMatch is one API row paired with the snapshot registration
// that carries its GUID.
type peerRegistrationMatch struct {
	row          model.Peer
	registration preparedPeerRegistration
}

// applyPeerProjectionBatch applies one page of matches in a short bounded
// transaction. Rows whose HBBS-owned values already agree are counted without
// opening one. A failed page rolls back only itself; earlier pages stay
// applied, which is safe because every row update is idempotent and the next
// run converges.
func applyPeerProjectionBatch(db *gorm.DB, matches []peerRegistrationMatch, report *PeerSyncReport) error {
	if len(matches) == 0 {
		return nil
	}
	changes := make([]peerRowChange, 0, len(matches))
	for _, match := range matches {
		change := classifyPeerRegistrationRow(match.row, match.registration)
		if change.empty() {
			report.Unchanged++
			continue
		}
		changes = append(changes, change)
	}
	if len(changes) == 0 {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		return applyPeerRowChanges(tx, changes, report)
	})
}

// peerRowChange is one existing row's classified differences from its
// registration. A nil field means that column group already agrees.
type peerRowChange struct {
	rowId    uint
	statusAt int64
	identity map[string]any
	status   map[string]any
	presence *peerPresenceUpdate
}

// empty reports whether the row needs no write at all.
func (c peerRowChange) empty() bool {
	return len(c.identity) == 0 && c.status == nil && c.presence == nil
}

// setIdentity records one HBBS-owned identity column that differs.
func (c *peerRowChange) setIdentity(column string, value any) {
	if c.identity == nil {
		c.identity = map[string]any{}
	}
	c.identity[column] = value
}

// classifyPeerRegistrationRow compares one registration with an existing row
// and returns only the HBBS-owned columns that need confirmation, so a second
// run at the same snapshot writes nothing. Uuid is compared by bytes: a stored
// hex or base64 value with the same bytes is left in place, and only a real
// byte difference is rewritten as the client representation. A row that only
// changes presence is counted in Presence, not Updated, because its identity
// did not change.
//
// Status rule: a status confirmed at the snapshot instant or later is at least
// as new as this snapshot and is never overwritten. Otherwise both hbbs_status
// and hbbs_status_at are written when the marker differs, is still NULL
// (unknown), or has no confirmation instant yet. That includes a numeric value
// equal to the previous default, so a migrated row stops being unknown on its
// first confirmation. Once both fields are confirmed, an unchanged status
// writes nothing. The caller repeats the instant guard in SQL so a concurrent
// admin confirmation cannot be clobbered between the row read and the update.
func classifyPeerRegistrationRow(row model.Peer, registration preparedPeerRegistration) peerRowChange {
	change := peerRowChange{rowId: row.RowId, statusAt: registration.StatusAt}
	if row.Id != registration.Id {
		change.setIdentity("id", registration.Id)
	}
	if registration.UuidHex != "" && !peerUuidBytesEqual(row.Uuid, registration.UuidHex) {
		change.setIdentity("uuid", registration.UuidStored)
	}
	if row.MatchState != model.PeerMatchStateMatched {
		change.setIdentity("match_state", model.PeerMatchStateMatched)
	}
	if row.QuarantineReason != "" {
		change.setIdentity("quarantine_reason", "")
	}
	if row.HbbsOnline != registration.Online || row.LastHbbsSeen != registration.LastSeen {
		change.presence = &peerPresenceUpdate{
			RowId:    row.RowId,
			Online:   registration.Online,
			LastSeen: registration.LastSeen,
		}
	}
	if row.HbbsStatusAt < registration.StatusAt &&
		(row.HbbsStatus == nil || *row.HbbsStatus != registration.Status || row.HbbsStatusAt == 0) {
		change.status = map[string]any{
			"hbbs_status":    registration.Status,
			"hbbs_status_at": registration.StatusAt,
		}
	}
	return change
}

// applyPeerRowChanges writes one transaction's classified changes. Identity
// and status columns are written per row; the changed presence columns of the
// whole set are written as one batched statement per bounded chunk. The status
// write repeats the instant guard in SQL (strictly older only) so a concurrent
// admin confirmation cannot be clobbered between the row read and the update; a
// rejected guard counts no presence change.
func applyPeerRowChanges(tx *gorm.DB, changes []peerRowChange, report *PeerSyncReport) error {
	pending := make([]peerPresenceUpdate, 0, len(changes))
	for _, change := range changes {
		if len(change.identity) > 0 {
			if err := tx.Model(&model.Peer{}).Where("row_id = ?", change.rowId).
				UpdateColumns(change.identity).Error; err != nil {
				return err
			}
			report.Updated++
		}
		if change.presence != nil {
			pending = append(pending, *change.presence)
		}
		if change.status != nil {
			result := tx.Model(&model.Peer{}).
				Where("row_id = ? AND hbbs_status_at < ?", change.rowId, change.statusAt).
				UpdateColumns(change.status)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected > 0 && change.presence == nil {
				report.Presence++
			}
		}
	}
	if err := flushPeerPresenceUpdates(tx, pending); err != nil {
		return err
	}
	report.Presence += len(pending)
	return nil
}

// peerPresenceUpdate is one row's changed presence columns.
type peerPresenceUpdate struct {
	RowId    uint
	Online   bool
	LastSeen int64
}

// flushPeerPresenceUpdates writes the changed presence columns of many rows
// with one statement per bounded chunk instead of one UPDATE per row. HBBS
// advances last_seen for online registrations at most once per its 30 s write
// interval, so at 10k devices about a third of the rows change every 10 s tick;
// the per-row form was thousands of statements per tick.
func flushPeerPresenceUpdates(tx *gorm.DB, updates []peerPresenceUpdate) error {
	for start := 0; start < len(updates); start += peerProjectionBatchSize {
		end := start + peerProjectionBatchSize
		if end > len(updates) {
			end = len(updates)
		}
		if err := writePeerPresenceChunk(tx, updates[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// writePeerPresenceChunk writes one chunk as a single portable UPDATE
// (SQLite, MySQL, PostgreSQL): each column is a CASE over row_id, restricted to
// the row ids that actually changed, so no other row is touched. The ELSE
// branch repeats the column itself: it never runs for a listed row, but it
// gives the CASE the column's type, which PostgreSQL needs because the bound
// parameters alone carry no type in a CASE branch.
func writePeerPresenceChunk(tx *gorm.DB, updates []peerPresenceUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	ids := make([]uint, len(updates))
	var onlineCase, lastSeenCase strings.Builder
	onlineCase.WriteString("CASE row_id")
	lastSeenCase.WriteString("CASE row_id")
	onlineArgs := make([]any, 0, len(updates)*2)
	lastSeenArgs := make([]any, 0, len(updates)*2)
	for i, update := range updates {
		ids[i] = update.RowId
		onlineCase.WriteString(" WHEN ? THEN ?")
		onlineArgs = append(onlineArgs, update.RowId, update.Online)
		lastSeenCase.WriteString(" WHEN ? THEN ?")
		lastSeenArgs = append(lastSeenArgs, update.RowId, update.LastSeen)
	}
	onlineCase.WriteString(" ELSE hbbs_online END")
	lastSeenCase.WriteString(" ELSE last_hbbs_seen END")
	return tx.Model(&model.Peer{}).
		Where("row_id IN ?", ids).
		UpdateColumns(map[string]any{
			"hbbs_online":    gorm.Expr(onlineCase.String(), onlineArgs...),
			"last_hbbs_seen": gorm.Expr(lastSeenCase.String(), lastSeenArgs...),
		}).Error
}

// peerSyncProjectionColumns are the columns one tick loads: the HBBS-owned
// identity and presence fields plus the projection state the sync must
// preserve or transition. Inventory, owner, assignment and metadata are never
// loaded.
const peerSyncProjectionColumns = "guid, " + peerProjectionSelectColumns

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

// peerInsertionCandidate pairs an unseen registration with the consumed
// deployment reservation whose id and canonical UUID match it.
type peerInsertionCandidate struct {
	registration preparedPeerRegistration
	deployment   model.DeviceDeployment
}

// peerInsertionOrganizations resolves the organization for unseen registration
// rows from consumed deployment reservations. Only a consumed reservation with
// exact id + canonical lower uuid_hex and an enabled positive organization is a
// candidate. The public key is then confirmed with a bounded peer-get point
// read before any insert transaction; an unavailable, unmatched or empty-pk
// answer leaves the row unassigned so it can be claimed later. No network call
// happens inside a database transaction.
func peerInsertionOrganizations(db *gorm.DB, source RegistrationSource, batch []preparedPeerRegistration) (map[string]uint, error) {
	organizations := make(map[string]uint, len(batch))
	if len(batch) == 0 {
		return organizations, nil
	}
	ids := make([]string, 0, len(batch))
	seenIDs := make(map[string]struct{}, len(batch))
	for _, registration := range batch {
		if _, ok := seenIDs[registration.Id]; ok {
			continue
		}
		seenIDs[registration.Id] = struct{}{}
		ids = append(ids, registration.Id)
	}
	var deployments []model.DeviceDeployment
	if err := db.Select("id", "uuid_hex", "pk_hex", "organization_id", "consumed_at").
		Where("id IN ?", ids).Find(&deployments).Error; err != nil {
		return nil, err
	}
	byID := make(map[string]model.DeviceDeployment, len(deployments))
	for _, deployment := range deployments {
		byID[deployment.Id] = deployment
	}
	orgSet := map[uint]struct{}{}
	candidates := make([]peerInsertionCandidate, 0, len(batch))
	for _, registration := range batch {
		deployment, ok := byID[registration.Id]
		if !ok || deployment.Id != registration.Id || deployment.UuidHex != registration.UuidHex ||
			deployment.ConsumedAt <= 0 || deployment.OrganizationId == 0 ||
			!isCanonicalPeerUuidHex(deployment.UuidHex) || !isCanonicalPeerPkHex(deployment.PkHex) {
			continue
		}
		orgSet[deployment.OrganizationId] = struct{}{}
		candidates = append(candidates, peerInsertionCandidate{registration: registration, deployment: deployment})
	}
	if len(candidates) == 0 {
		return organizations, nil
	}
	orgIDs := make([]uint, 0, len(orgSet))
	for orgID := range orgSet {
		orgIDs = append(orgIDs, orgID)
	}
	var orgs []model.Organization
	if err := db.Select("id", "status").Where("id IN ?", orgIDs).Find(&orgs).Error; err != nil {
		return nil, err
	}
	enabled := make(map[uint]bool, len(orgs))
	for _, org := range orgs {
		if org.Status == model.OrganizationStatusEnabled {
			enabled[org.Id] = true
		}
	}
	eligible := make([]peerInsertionCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if enabled[candidate.deployment.OrganizationId] {
			eligible = append(eligible, candidate)
		}
	}
	if len(eligible) == 0 {
		return organizations, nil
	}
	lookup, ok := source.(PeerClaimLookup)
	if !ok {
		return organizations, nil
	}
	confirmed := confirmPeerInsertionPublicKeys(lookup, eligible)
	for index, candidate := range eligible {
		if confirmed[index] {
			organizations[candidate.registration.Guid] = candidate.deployment.OrganizationId
		}
	}
	return organizations, nil
}

// confirmPeerInsertionPublicKeys verifies each candidate's deployment public key
// with a bounded worker pool of peer-get lookups. Any lookup failure, malformed
// answer, inconsistent identity or mismatched/empty public key leaves the row
// unconfirmed (organization 0).
func confirmPeerInsertionPublicKeys(lookup PeerClaimLookup, candidates []peerInsertionCandidate) []bool {
	confirmed := make([]bool, len(candidates))
	if len(candidates) == 0 {
		return confirmed
	}
	workers := peerSyncConfirmWorkers
	if workers > len(candidates) {
		workers = len(candidates)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for index := range jobs {
				candidate := candidates[index]
				registration, err := lookup.GetRegistrationById(candidate.registration.Id)
				if err != nil || registration == nil {
					continue
				}
				normalized, err := normalizePeerUuid(registration.Uuid)
				if err != nil || normalized != candidate.registration.UuidHex {
					continue
				}
				if registration.Id != candidate.registration.Id ||
					registration.Guid != candidate.registration.Guid ||
					!isCanonicalPeerPkHex(registration.Pk) ||
					registration.Pk != candidate.deployment.PkHex {
					continue
				}
				confirmed[index] = true
			}
		}()
	}
	for index := range candidates {
		jobs <- index
	}
	close(jobs)
	wg.Wait()
	return confirmed
}

// insertUnseenPeerRegistrations creates the projection row for every
// registration the table pass did not see. It runs after the pass because only
// a complete pass proves a GUID has no row. The missing list is bounded by the
// registered peers and is normally empty, so a steady-state tick opens no
// insert transaction. Reservation attribution is resolved before the short
// insert transaction; the network confirmation never runs inside it.
func insertUnseenPeerRegistrations(db *gorm.DB, source RegistrationSource, prepared []preparedPeerRegistration, seen map[string]struct{}, report *PeerSyncReport) error {
	var missing []preparedPeerRegistration
	for _, registration := range prepared {
		if _, ok := seen[registration.Guid]; !ok {
			missing = append(missing, registration)
		}
	}
	for start := 0; start < len(missing); start += peerSyncWriteBatchSize {
		end := start + peerSyncWriteBatchSize
		if end > len(missing) {
			end = len(missing)
		}
		batch := missing[start:end]
		organizations, err := peerInsertionOrganizations(db, source, batch)
		if err != nil {
			return err
		}
		err = db.Transaction(func(tx *gorm.DB) error {
			return insertPeerRegistrationBatch(tx, batch, organizations, report)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// newPeerRegistrationRow builds the projection row for one unseen registration.
func newPeerRegistrationRow(registration preparedPeerRegistration, organizationID uint) model.Peer {
	guid := registration.Guid
	status := registration.Status
	return model.Peer{
		Id:              registration.Id,
		OrganizationId:  organizationID,
		Uuid:            registration.UuidStored,
		Guid:            &guid,
		MatchState:      model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateNone,
		HbbsOnline:      registration.Online,
		LastHbbsSeen:    registration.LastSeen,
		HbbsStatus:      &status,
		HbbsStatusAt:    registration.StatusAt,
	}
}

// insertPeerRegistrationBatch creates one bounded chunk with one INSERT. A
// unique conflict rolls back to its savepoint (PostgreSQL aborts the transaction
// on a failed statement) and falls back to the per-row path, which retries as
// updates. Attributed rows take organization SHARE locks in ascending id order
// before the insert; rows whose organization became disabled are inserted
// unassigned.
func insertPeerRegistrationBatch(tx *gorm.DB, batch []preparedPeerRegistration, organizations map[string]uint, report *PeerSyncReport) error {
	if len(batch) == 0 {
		return nil
	}
	rows := make([]model.Peer, 0, len(batch))
	for _, registration := range batch {
		rows = append(rows, newPeerRegistrationRow(registration, organizations[registration.Guid]))
	}
	rowPointers := make([]*model.Peer, len(rows))
	for i := range rows {
		rowPointers[i] = &rows[i]
	}
	if err := lockPeerAttributionOrganizationsTx(tx, rowPointers); err != nil {
		return err
	}
	createErr := tx.Transaction(func(savepoint *gorm.DB) error {
		return savepoint.Create(&rows).Error
	})
	if createErr == nil {
		report.Created += len(batch)
		return nil
	}
	for _, registration := range batch {
		if err := insertPeerRegistration(tx, registration, organizations[registration.Guid], report); err != nil {
			return err
		}
	}
	return nil
}

// insertPeerRegistration retries one conflicting row insert as an update
// through the same savepoint path as the batch.
func insertPeerRegistration(tx *gorm.DB, registration preparedPeerRegistration, organizationID uint, report *PeerSyncReport) error {
	created := newPeerRegistrationRow(registration, organizationID)
	if err := lockPeerAttributionOrganizationsTx(tx, []*model.Peer{&created}); err != nil {
		return err
	}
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
	change := classifyPeerRegistrationRow(conflicting[0], registration)
	if change.empty() {
		report.Unchanged++
		return nil
	}
	return applyPeerRowChanges(tx, []peerRowChange{change}, report)
}

// peerAbsence is one row confirmed absent from HBBS and pending the gone mark.
type peerAbsence struct {
	RowId uint
	Guid  string
}

// markAbsentPeerRegistrations marks rows confirmed absent from HBBS as
// registration_gone in short bounded transactions, one UPDATE per chunk. The
// update is guarded per row by the (row_id, guid) pair seen during
// confirmation; a row that changed meanwhile is left to the next run. Only
// projection columns are written, so metadata, owner and assignment survive.
// The status projection is cleared to unknown: a gone registration has no
// status. The transition is reversible: the next complete snapshot containing
// the GUID sets the row back to matched.
func markAbsentPeerRegistrations(db *gorm.DB, absent []peerAbsence, report *PeerSyncReport) error {
	for start := 0; start < len(absent); start += peerSyncWriteBatchSize {
		end := start + peerSyncWriteBatchSize
		if end > len(absent) {
			end = len(absent)
		}
		batch := absent[start:end]
		var gone int64
		err := db.Transaction(func(tx *gorm.DB) error {
			affected, err := markPeerAbsentChunk(tx, batch)
			if err != nil {
				return err
			}
			gone = affected
			return nil
		})
		if err != nil {
			return err
		}
		report.Gone += int(gone)
	}
	return nil
}

// markPeerAbsentChunk marks one bounded chunk with one portable UPDATE. Each row
// keeps its (row_id, guid) guard; RowsAffected reports only rows actually marked.
func markPeerAbsentChunk(tx *gorm.DB, absent []peerAbsence) (int64, error) {
	if len(absent) == 0 {
		return 0, nil
	}
	var guard strings.Builder
	guard.WriteString("(")
	args := make([]any, 0, len(absent)*2)
	for i, candidate := range absent {
		if i > 0 {
			guard.WriteString(" OR ")
		}
		guard.WriteString("(row_id = ? AND guid = ?)")
		args = append(args, candidate.RowId, candidate.Guid)
	}
	guard.WriteString(")")
	result := tx.Model(&model.Peer{}).
		Where(guard.String(), args...).
		UpdateColumns(map[string]any{
			"match_state":    model.PeerMatchStateRegistrationGone,
			"hbbs_online":    false,
			"last_hbbs_seen": 0,
			"hbbs_status":    nil,
			"hbbs_status_at": 0,
		})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

// buildLog renders the compact, value-free report line.
func (r *PeerSyncReport) buildLog() {
	r.Log = fmt.Sprintf(
		"registrations=%d created=%d updated=%d gone=%d unchanged=%d presence=%d",
		r.Registrations, r.Created, r.Updated, r.Gone, r.Unchanged, r.Presence,
	)
}
