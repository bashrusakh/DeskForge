package service

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// RegistrationSource supplies the complete HBBS registration snapshot used by
// the one-shot peer GUID projection and the ongoing projection sync. A partial
// snapshot would make the uniqueness decisions unsound, so an implementation
// must fail rather than return a truncated list.
type RegistrationSource interface {
	ListRegistrations() ([]PeerRegistration, error)
}

// ServerCmdRegistrationSource pages the local HBBS registration table over the
// typed loopback command boundary.
type ServerCmdRegistrationSource struct {
	Cmd *ServerCmdService
}

// ListRegistrations reads every HBBS registration in bounded pages.
func (s ServerCmdRegistrationSource) ListRegistrations() ([]PeerRegistration, error) {
	return collectPeerRegistrations(s.listRegistrationPage)
}

// listRegistrationPage exposes the underlying page function to
// collectRegistrationSnapshot.
func (s ServerCmdRegistrationSource) listRegistrationPage(offset, limit int) (*PeerRegistrationPage, error) {
	if s.Cmd == nil {
		return nil, errors.New("peer registration source: server command service is not configured")
	}
	return s.Cmd.PeerListPage(offset, limit)
}

// leanRegistrationPageSource is optionally implemented by a RegistrationSource
// that can page without the registration total. The sync uses it and stops on
// a short page; the one-shot projection keeps the total-stability rules of
// collectRegistrationSnapshot.
type leanRegistrationPageSource interface {
	listRegistrationPageLean(offset, limit int) (*PeerRegistrationLeanPage, error)
}

// listRegistrationPageLean exposes the lean page to the projection sync.
func (s ServerCmdRegistrationSource) listRegistrationPageLean(offset, limit int) (*PeerRegistrationLeanPage, error) {
	if s.Cmd == nil {
		return nil, errors.New("peer registration source: server command service is not configured")
	}
	return s.Cmd.PeerListLeanPage(offset, limit)
}

// registrationPageSource is optionally implemented by a RegistrationSource
// that can page directly. collectRegistrationSnapshot collects through it so
// the shared complete-snapshot rules (total stability, non-advancing pages)
// apply to every pageable source instead of only to ServerCmdRegistrationSource;
// the sync prefers the lean page when available.
type registrationPageSource interface {
	listRegistrationPage(offset, limit int) (*PeerRegistrationPage, error)
}

// RegistrationLookup is implemented by a RegistrationSource that can confirm a
// single registration by GUID with a point read. SyncPeerProjection requires it
// before marking any row registration_gone: HBBS paging is not a snapshot, so a
// shifted window can omit a live registration and absence from the collected
// list alone is not proof. A source without it fails the sync before writes.
// The sync confirms one page with bounded concurrent point reads, so an
// implementation must be safe for concurrent calls; ServerCmdRegistrationSource
// opens one loopback connection per command and is.
type RegistrationLookup interface {
	GetRegistration(guid string) (*PeerRegistration, error)
}

// GetRegistration reads one HBBS registration by its canonical GUID.
func (s ServerCmdRegistrationSource) GetRegistration(guid string) (*PeerRegistration, error) {
	if s.Cmd == nil {
		return nil, errors.New("peer registration source: server command service is not configured")
	}
	return s.Cmd.PeerGetByGuid(guid)
}

// GetRegistrationById reads one HBBS registration by peer id for the pre-login
// device claim resolver.
func (s ServerCmdRegistrationSource) GetRegistrationById(id string) (*PeerRegistration, error) {
	if s.Cmd == nil {
		return nil, errors.New("peer registration source: server command service is not configured")
	}
	return s.Cmd.PeerGetById(id)
}

// GetDeployReceiptByGuid reads one stored deployment receipt by registration
// GUID for the organization claim/assignment verification.
func (s ServerCmdRegistrationSource) GetDeployReceiptByGuid(guid string) (string, error) {
	if s.Cmd == nil {
		return "", errors.New("peer registration source: server command service is not configured")
	}
	return s.Cmd.GetPeerDeployReceipt(guid)
}

var _ DeployReceiptLookup = ServerCmdRegistrationSource{}

// collectRegistrationSnapshot returns the complete registration snapshot for
// source. A pageable source goes through collectPeerRegistrations; any other
// source must honor the RegistrationSource completeness contract.
func collectRegistrationSnapshot(source RegistrationSource) ([]PeerRegistration, error) {
	if pager, ok := source.(registrationPageSource); ok {
		return collectPeerRegistrations(pager.listRegistrationPage)
	}
	return source.ListRegistrations()
}

// collectRegistrationSnapshotLean returns the complete registration snapshot
// for the ongoing sync. A source that offers the lean page is collected with a
// short-page stop, so no registration total is read; every other source keeps
// the complete-snapshot rules of collectRegistrationSnapshot.
func collectRegistrationSnapshotLean(source RegistrationSource) ([]PeerRegistration, error) {
	if pager, ok := source.(leanRegistrationPageSource); ok {
		return collectPeerRegistrationsLean(pager.listRegistrationPageLean)
	}
	return collectRegistrationSnapshot(source)
}

// validatePeerRegistrations rejects a snapshot that cannot be applied
// unambiguously: every GUID must be canonical lower-case hex and must appear
// once. It returns the GUID set for callers that need membership checks.
func validatePeerRegistrations(registrations []PeerRegistration) (map[string]struct{}, error) {
	guids := make(map[string]struct{}, len(registrations))
	for _, registration := range registrations {
		if len(registration.Guid) != peerGuidHexChars || !isLowerHex(registration.Guid) {
			return nil, errors.New("peer projection: HBBS returned a registration with a non-canonical GUID")
		}
		if _, duplicate := guids[registration.Guid]; duplicate {
			return nil, errors.New("peer projection: HBBS returned duplicate GUID registrations")
		}
		guids[registration.Guid] = struct{}{}
	}
	return guids, nil
}

const (
	// peerRegistrationPageSize keeps each HBBS answer bounded; it must not
	// exceed the peer-list grammar's maximum page (500 items in the Rust
	// command parser).
	peerRegistrationPageSize = 500
	// maxPeerRegistrationPages bounds the paging loop even if a source keeps
	// answering without advancing.
	maxPeerRegistrationPages = 100000
	// peerProjectionBatchSize bounds how many API peer rows are held in
	// memory at once; the projection only streams the table.
	peerProjectionBatchSize = 500
)

// Quarantine reasons stored in Peer.QuarantineReason. They are short,
// machine-readable and never contain a UUID or public key.
const (
	PeerQuarantineReasonEmptyId          = "empty_id"
	PeerQuarantineReasonEmptyUuid        = "empty_uuid"
	PeerQuarantineReasonInvalidUuid      = "invalid_uuid"
	PeerQuarantineReasonDuplicateApiId   = "duplicate_api_id"
	PeerQuarantineReasonDuplicateApiUuid = "duplicate_api_uuid"
	PeerQuarantineReasonUnregistered     = "unregistered"
	PeerQuarantineReasonHbbsDuplicateId  = "hbbs_duplicate_id"
	PeerQuarantineReasonUuidMismatch     = "uuid_mismatch"
)

// PeerProjectionReport summarizes one projection run. Counts describe the API
// peer rows processed by that run; the Log line is safe to write to the
// application log because it contains no UUID or key material.
type PeerProjectionReport struct {
	Total                int
	Matched              int
	Quarantined          int
	QuarantineReasons    map[string]int
	AssignmentNone       int
	AssignmentUnverified int
	Log                  string
}

// MigratePeerProjection reconciles the derived HBBS GUID projection on the API
// peer rows. It only writes Peer.Guid, Peer.MatchState,
// Peer.QuarantineReason and Peer.AssignmentState: it never merges, deletes or
// reassigns a row, and never changes Id, Uuid, UserId, GroupId or inventory
// metadata. It is idempotent; a row quarantined by one run can become matched
// by a later run once the source data is unambiguous.
func MigratePeerProjection(db *gorm.DB, source RegistrationSource) (PeerProjectionReport, error) {
	return migratePeerProjection(db, source, nil)
}

// migratePeerProjection applies the projection. complete, when non-nil, runs
// inside the projection transaction after the row writes; its error rolls the
// projection back too. The one-shot startup migration records its completion
// marker through it so the marker commits with the projected data.
func migratePeerProjection(db *gorm.DB, source RegistrationSource, complete func(*gorm.DB) error) (PeerProjectionReport, error) {
	report := PeerProjectionReport{QuarantineReasons: map[string]int{}}
	if db == nil {
		return report, errors.New("peer projection: no database")
	}
	if source == nil {
		return report, errors.New("peer projection: no registration source")
	}
	registrations, err := collectRegistrationSnapshot(source)
	if err != nil {
		return report, fmt.Errorf("list HBBS registrations: %w", err)
	}
	if _, err := validatePeerRegistrations(registrations); err != nil {
		return report, err
	}
	registrationsById := make(map[string][]PeerRegistration, len(registrations))
	for _, registration := range registrations {
		registrationsById[registration.Id] = append(registrationsById[registration.Id], registration)
	}

	// First bounded pass: global uniqueness facts needed to decide a row
	// unambiguously. Only small maps are retained, not the rows themselves.
	idCounts := map[string]int{}
	uuidCounts := map[string]int{}
	if err := forEachPeerProjectionBatch(db, peerMigrationSelectColumns, func(rows []model.Peer) error {
		for _, row := range rows {
			if row.Id != "" {
				idCounts[row.Id]++
			}
			if normalized, normalizeErr := normalizePeerUuid(row.Uuid); normalizeErr == nil && normalized != "" {
				uuidCounts[normalized]++
			}
		}
		return nil
	}); err != nil {
		return report, fmt.Errorf("inspect API peers: %w", err)
	}

	err = db.Transaction(func(tx *gorm.DB) error {
		// Clear the derived column before rewriting it. A GUID that moved
		// between rows since the previous run must not collide with the unique
		// index while rows are updated in row_id order. Guid is derived data,
		// so this preserves every source field; the transaction hides the
		// intermediate state.
		if err := tx.Model(&model.Peer{}).Where("guid IS NOT NULL").
			UpdateColumns(map[string]any{"guid": nil}).Error; err != nil {
			return err
		}
		// Second bounded pass: classify and write one row at a time.
		if err := forEachPeerProjectionBatch(tx, peerMigrationSelectColumns, func(rows []model.Peer) error {
			for _, row := range rows {
				disposition := classifyPeerProjection(row, idCounts, uuidCounts, registrationsById)
				assignmentState := peerAssignmentState(row)
				updates := map[string]any{
					"guid":              nil,
					"match_state":       model.PeerMatchStateQuarantined,
					"quarantine_reason": disposition.reason,
					"assignment_state":  assignmentState,
				}
				if disposition.guid != nil {
					updates["guid"] = *disposition.guid
					updates["match_state"] = model.PeerMatchStateMatched
					updates["quarantine_reason"] = ""
				}
				if err := tx.Model(&model.Peer{}).Where("row_id = ?", row.RowId).
					UpdateColumns(updates).Error; err != nil {
					return err
				}
				report.Total++
				if assignmentState == model.PeerAssignmentStateUnverified {
					report.AssignmentUnverified++
				} else {
					report.AssignmentNone++
				}
				if disposition.guid != nil {
					report.Matched++
				} else {
					report.Quarantined++
					report.QuarantineReasons[disposition.reason]++
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if complete != nil {
			return complete(tx)
		}
		return nil
	})
	if err != nil {
		return report, fmt.Errorf("apply peer projection: %w", err)
	}
	report.buildLog()
	return report, nil
}

// peerProjectionDisposition is one row's classification. Exactly one of guid
// and reason is set: guid for a matched row, reason for a quarantined one.
type peerProjectionDisposition struct {
	guid   *string
	reason string
}

// classifyPeerProjection applies the fail-closed matching rules in a fixed
// precedence order so repeated runs are deterministic:
// empty Id, empty UUID, undecodable/ambiguous UUID, duplicate API Id,
// duplicate API UUID, duplicate HBBS Id, missing HBBS registration, UUID
// mismatch. A row matches only when exactly one API row and exactly one HBBS
// registration carry its Id and the normalized UUIDs are non-empty and equal.
func classifyPeerProjection(
	row model.Peer,
	idCounts, uuidCounts map[string]int,
	registrationsById map[string][]PeerRegistration,
) peerProjectionDisposition {
	if row.Id == "" {
		return peerProjectionDisposition{reason: PeerQuarantineReasonEmptyId}
	}
	if row.Uuid == "" {
		return peerProjectionDisposition{reason: PeerQuarantineReasonEmptyUuid}
	}
	normalized, err := normalizePeerUuid(row.Uuid)
	if err != nil {
		return peerProjectionDisposition{reason: PeerQuarantineReasonInvalidUuid}
	}
	if idCounts[row.Id] > 1 {
		return peerProjectionDisposition{reason: PeerQuarantineReasonDuplicateApiId}
	}
	if uuidCounts[normalized] > 1 {
		return peerProjectionDisposition{reason: PeerQuarantineReasonDuplicateApiUuid}
	}
	registrations := registrationsById[row.Id]
	if len(registrations) > 1 {
		return peerProjectionDisposition{reason: PeerQuarantineReasonHbbsDuplicateId}
	}
	if len(registrations) == 0 {
		return peerProjectionDisposition{reason: PeerQuarantineReasonUnregistered}
	}
	registration := registrations[0]
	if registration.Uuid == "" || registration.Uuid != normalized {
		return peerProjectionDisposition{reason: PeerQuarantineReasonUuidMismatch}
	}
	guid := registration.Guid
	return peerProjectionDisposition{guid: &guid}
}

// peerAssignmentState maps a row to the assignment state the one-shot
// projection may write. A verified assignment is authoritative and is never
// downgraded. Otherwise the retained legacy owner is mapped: a login-derived
// owner is unverified, not a permission, and a row without an owner is
// "none", not verified. Nothing in this one-shot projection sets
// PeerAssignmentStateVerified: only an explicit authoritative action may.
func peerAssignmentState(row model.Peer) int {
	if row.AssignmentState == model.PeerAssignmentStateVerified {
		return model.PeerAssignmentStateVerified
	}
	if row.UserId > 0 {
		return model.PeerAssignmentStateUnverified
	}
	return model.PeerAssignmentStateNone
}

// peerMigrationSelectColumns are the columns the one-shot projection migration
// classifies: identity, the current projection state and assignment ownership.
const peerMigrationSelectColumns = "row_id, id, uuid, user_id, guid, match_state, " +
	"quarantine_reason, assignment_state, hbbs_online, last_hbbs_seen, hbbs_status, hbbs_status_at"

// forEachPeerProjectionBatch streams peers ordered by row_id in bounded
// batches. The callback must not change row_id; projection writes do not, so
// the cursor stays stable. The caller supplies the selected columns: the
// one-shot migration needs identity and assignment fields, the ongoing sync
// needs the HBBS-owned projection columns plus the GUID. A short page ends the
// stream without one more empty read; a row inserted concurrently beyond the
// cursor is left to the next run, as it was when the stream ended on an empty
// page.
func forEachPeerProjectionBatch(db *gorm.DB, columns string, visit func([]model.Peer) error) error {
	lastRowId := uint(0)
	for {
		var rows []model.Peer
		if err := db.Select(columns).
			Where("row_id > ?", lastRowId).
			Order("row_id ASC").
			Limit(peerProjectionBatchSize).
			Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		if err := visit(rows); err != nil {
			return err
		}
		if len(rows) < peerProjectionBatchSize {
			return nil
		}
		lastRowId = rows[len(rows)-1].RowId
	}
}

var (
	errPeerUuidUndecodable = errors.New("uuid is not hex or base64")
	errPeerUuidAmbiguous   = errors.New("uuid decodes differently in different encodings")
)

// Stored UUID representation contract:
//
//   - HBBS speaks canonical lower-case hex on its loopback command boundary;
//     hex is a wire form, not the stored API form.
//   - Peer.Uuid and UserToken.device_uuid store the client JSON form:
//     standard padded base64 of the UUID bytes, exactly what /api/sysinfo and
//     the login request send. Writers of Peer.Uuid must keep that form.
//   - normalizePeerUuid compares representations by bytes. It also accepts
//     legacy hex rows (and URL-safe/raw base64) for matching, but a sync leaves
//     a stored value untouched when its bytes already agree with HBBS and
//     otherwise rewrites it as standard padded base64, never as hex.
//
// normalizePeerUuid converts a stored API UUID to canonical lower-case hex of
// its bytes. Hex is tried first because a 32-character legacy hex UUID is also
// syntactically valid base64, and legacy rows are hex. Otherwise standard and
// URL-safe base64 (padded or raw) are attempted; several distinct decodings
// are ambiguous and rejected rather than guessed.
func normalizePeerUuid(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if decoded, err := hex.DecodeString(raw); err == nil {
		return hex.EncodeToString(decoded), nil
	}
	candidates := map[string]struct{}{}
	for _, encoding := range []*base64.Encoding{
		base64.StdEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.RawURLEncoding,
	} {
		if decoded, err := encoding.DecodeString(raw); err == nil {
			candidates[string(decoded)] = struct{}{}
		}
	}
	switch len(candidates) {
	case 0:
		return "", errPeerUuidUndecodable
	case 1:
		for decoded := range candidates {
			return hex.EncodeToString([]byte(decoded)), nil
		}
	}
	return "", errPeerUuidAmbiguous
}

// peerUuidStorageRepresentation converts a normalized UUID (canonical hex) to
// the representation stored in API rows: standard padded base64 of the UUID
// bytes, the client JSON form documented on normalizePeerUuid.
func peerUuidStorageRepresentation(normalized string) string {
	raw, err := hex.DecodeString(normalized)
	if err != nil {
		// normalizePeerUuid only returns canonical hex or the empty string.
		return ""
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// peerUuidBytesEqual reports whether a stored UUID denotes the same bytes as
// the normalized HBBS UUID. An undecodable stored value is not equal, so the
// sync repairs it to the client representation.
func peerUuidBytesEqual(stored, normalized string) bool {
	storedNormalized, err := normalizePeerUuid(stored)
	return err == nil && storedNormalized == normalized
}

// collectPeerRegistrations pages one registration source to completion. A page
// that returns no items while HBBS still reports unread registrations is a
// non-advancing source and fails instead of silently producing a partial
// snapshot. HBBS paging is not a snapshot, so the reported total is compared
// across every page and a change aborts with a retryable diagnostic.
//
// Residual: a concurrent delete and insert that keeps the total unchanged can
// still shift a window, so the collected list may miss or repeat a
// registration. The projection stays fail-closed against that: a repeated GUID
// aborts the migration, a missing registration quarantines the API row, and a
// match requires the API row's Id and normalized UUID to agree with exactly one
// registration, so affected rows are only quarantined, never falsely matched.
func collectPeerRegistrations(page func(offset, limit int) (*PeerRegistrationPage, error)) ([]PeerRegistration, error) {
	var registrations []PeerRegistration
	offset := 0
	total := -1
	for pages := 0; pages < maxPeerRegistrationPages; pages++ {
		current, err := page(offset, peerRegistrationPageSize)
		if err != nil {
			return nil, err
		}
		if current == nil {
			return nil, fmt.Errorf("%w: nil registration page", ErrPeerResponseMalformed)
		}
		if current.Offset != offset || current.Limit != peerRegistrationPageSize {
			return nil, fmt.Errorf(
				"%w: paging window %d/%d, want %d/%d",
				ErrPeerResponseMalformed, current.Offset, current.Limit, offset, peerRegistrationPageSize,
			)
		}
		if current.Total < 0 {
			return nil, fmt.Errorf("%w: negative registration total", ErrPeerResponseMalformed)
		}
		if total < 0 {
			total = current.Total
		} else if current.Total != total {
			return nil, fmt.Errorf(
				"%w: registration total changed from %d to %d while paging; retry the migration",
				ErrPeerResponseMalformed, total, current.Total,
			)
		}
		if len(current.Items) == 0 {
			if offset < current.Total {
				return nil, fmt.Errorf(
					"%w: page at offset %d did not advance (total %d)",
					ErrPeerResponseMalformed, offset, current.Total,
				)
			}
			return registrations, nil
		}
		if current.Total < offset+len(current.Items) {
			return nil, fmt.Errorf(
				"%w: page at offset %d returned %d items beyond total %d",
				ErrPeerResponseMalformed, offset, len(current.Items), current.Total,
			)
		}
		registrations = append(registrations, current.Items...)
		offset += len(current.Items)
		if offset >= current.Total {
			return registrations, nil
		}
	}
	return nil, fmt.Errorf("%w: registration paging exceeded %d pages", ErrPeerResponseMalformed, maxPeerRegistrationPages)
}

// collectPeerRegistrationsLean pages a lean registration source to completion.
// The lean page carries no registration total, so the end is a short page:
// fewer items than the requested limit (an exact multiple costs one empty
// page). The echoed window is checked on every page. HBBS paging is not a
// snapshot, so a concurrent insert or delete can still shift a window; the
// caller's point-read absence confirmation keeps that fail-closed.
func collectPeerRegistrationsLean(page func(offset, limit int) (*PeerRegistrationLeanPage, error)) ([]PeerRegistration, error) {
	var registrations []PeerRegistration
	offset := 0
	for pages := 0; pages < maxPeerRegistrationPages; pages++ {
		current, err := page(offset, peerRegistrationPageSize)
		if err != nil {
			return nil, err
		}
		if current == nil {
			return nil, fmt.Errorf("%w: nil registration page", ErrPeerResponseMalformed)
		}
		if current.Offset != offset || current.Limit != peerRegistrationPageSize {
			return nil, fmt.Errorf(
				"%w: paging window %d/%d, want %d/%d",
				ErrPeerResponseMalformed, current.Offset, current.Limit, offset, peerRegistrationPageSize,
			)
		}
		registrations = append(registrations, current.Items...)
		if len(current.Items) < peerRegistrationPageSize {
			return registrations, nil
		}
		offset += len(current.Items)
	}
	return nil, fmt.Errorf("%w: registration paging exceeded %d pages", ErrPeerResponseMalformed, maxPeerRegistrationPages)
}

// buildLog renders the compact, value-free report line.
func (r *PeerProjectionReport) buildLog() {
	parts := []string{
		fmt.Sprintf("total=%d", r.Total),
		fmt.Sprintf("matched=%d", r.Matched),
		fmt.Sprintf("quarantined=%d", r.Quarantined),
		fmt.Sprintf("assignment_none=%d", r.AssignmentNone),
		fmt.Sprintf("assignment_unverified=%d", r.AssignmentUnverified),
	}
	reasons := make([]string, 0, len(r.QuarantineReasons))
	for reason := range r.QuarantineReasons {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	for _, reason := range reasons {
		parts = append(parts, fmt.Sprintf("%s=%d", reason, r.QuarantineReasons[reason]))
	}
	r.Log = strings.Join(parts, " ")
}
