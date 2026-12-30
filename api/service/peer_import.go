package service

import (
	"errors"
	"time"

	"rustdesk-server/api/model"
)

// Peer import bounds. MaxRows bounds one request; the field caps are the
// documented /api/sysinfo inventory contract, applied here because import
// writes the same inventory columns. Alias has no inventory counterpart, so it
// uses the same conventional 255-byte identifier bound as hostname/username.
// Deadline bounds the total HBBS read time of one request, checked between
// reads (each read is itself bounded by the 2 s command timeout). The reads
// happen before any write, so an expired request aborts with
// ErrPeerImportUnavailable and writes nothing.
const (
	PeerImportMaxRows  = 1000
	PeerAliasMaxBytes  = 255
	PeerImportDeadline = 30 * time.Second
)

// peerImportNow is time.Now; tests replace it to exercise the deadline.
var peerImportNow = time.Now

// Peer import per-row result tokens.
const (
	// PeerImportResultUpdated means the registration's projection exists and
	// the requested metadata is now stored (an already-equal row included).
	PeerImportResultUpdated = "updated"
	// PeerImportResultNotFound means HBBS has no registration for the row id.
	PeerImportResultNotFound = "not_found"
	// PeerImportResultInvalid means the row was rejected before any read or
	// write: missing/malformed/duplicate id, or a field over its cap or with a
	// control character.
	PeerImportResultInvalid = "invalid"
	// PeerImportResultError means the row was valid but could not be applied.
	PeerImportResultError = "error"
)

// Peer import per-row reason classes. They are fixed tokens, never field
// values, so a result never echoes the submitted payload.
const (
	PeerImportReasonMissingId           = "missing_id"
	PeerImportReasonInvalidId           = "invalid_id"
	PeerImportReasonDuplicateId         = "duplicate_id"
	PeerImportReasonRegistrationMissing = "registration_not_found"
	PeerImportReasonRegistrationInvalid = "registration_invalid"
	PeerImportReasonProjectionConflict  = "projection_conflict"
	PeerImportReasonMutationFailed      = "mutation_failed"
)

// Peer import request-level error classes.
var (
	// ErrPeerImportTooManyRows rejects a payload over PeerImportMaxRows.
	ErrPeerImportTooManyRows = errors.New("peer import: too many rows")
	// ErrPeerImportUnavailable means HBBS could not be reached or answered
	// unusably. Nothing was written.
	ErrPeerImportUnavailable = errors.New("peer import: HBBS registration lookup unavailable")
	// ErrPeerImportStore means the API database failed before any write.
	ErrPeerImportStore = errors.New("peer import: projection database error")
)

// PeerImportRowInput is one admin import row. Pointer fields distinguish an
// omitted value from an explicit empty one; an explicit empty string clears the
// column.
//
// Uuid and GroupId are accepted for compatibility with the legacy CSV payload
// but are deliberately ignored: the HBBS registration is the identity authority
// (uuid is never written by an import) and device-group assignment goes through
// the audited AssignDevice only.
type PeerImportRowInput struct {
	Id       string
	Alias    *string
	GroupId  *uint
	Hostname *string
	Username *string
	Cpu      *string
	Memory   *string
	Os       *string
	Version  *string
	Uuid     *string
}

// PeerImportResult is one row's outcome, in request order.
type PeerImportResult struct {
	Index  int    `json:"index"`
	Id     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

// peerImportTextReason applies the shared inventory rules to one optional
// field: a value over its cap or containing a control character is rejected,
// never truncated. The reason names the field, never its value.
func peerImportTextReason(field string, value *string, max int) string {
	if value == nil {
		return ""
	}
	if len(*value) > max {
		return "invalid_" + field
	}
	for i := 0; i < len(*value); i++ {
		if b := (*value)[i]; b < 0x20 || b == 0x7f {
			return "invalid_" + field
		}
	}
	return ""
}

// validatePeerImportRow applies every local rule that needs no database or
// HBBS read. The first violation is the row's reason.
func validatePeerImportRow(row PeerImportRowInput, idCounts map[string]int) string {
	if row.Id == "" {
		return PeerImportReasonMissingId
	}
	if err := ruleServerPeerID(row.Id); err != nil {
		return PeerImportReasonInvalidId
	}
	if idCounts[row.Id] > 1 {
		// Every occurrence is rejected: no row of an ambiguous id is applied.
		return PeerImportReasonDuplicateId
	}
	for _, field := range []struct {
		name  string
		value *string
		max   int
	}{
		{"alias", row.Alias, PeerAliasMaxBytes},
		{"hostname", row.Hostname, PeerInventoryHostnameMaxBytes},
		{"username", row.Username, PeerInventoryUsernameMaxBytes},
		{"os", row.Os, PeerInventoryOsMaxBytes},
		{"cpu", row.Cpu, PeerInventoryCpuMaxBytes},
		{"memory", row.Memory, PeerInventoryMemoryMaxBytes},
		{"version", row.Version, PeerInventoryVersionMaxBytes},
	} {
		if reason := peerImportTextReason(field.name, field.value, field.max); reason != "" {
			return reason
		}
	}
	return ""
}

// peerImportError sets one failed result without changing its row identity.
func peerImportError(result PeerImportResult, reason string) PeerImportResult {
	result.Result = PeerImportResultError
	result.Reason = reason
	return result
}

// peerImportRegistrationValid reports whether a HBBS point-read answer is a
// consistent registration for the requested id. It is the import counterpart of
// the ResolvePeerClaim consistency check: a mismatched or malformed answer is a
// per-row error and is never projected.
func peerImportRegistrationValid(id string, registration PeerRegistration) bool {
	return registration.Id == id &&
		len(registration.Guid) == peerGuidHexChars && isLowerHex(registration.Guid)
}

// peerImportMetadata builds the metadata-only update of one row. Identity,
// projection, assignment, group and presence columns are never included:
// device-group assignment goes through the audited AssignDevice only.
func peerImportMetadata(row PeerImportRowInput) map[string]any {
	updates := map[string]any{}
	for _, field := range []struct {
		column string
		value  *string
	}{
		{"alias", row.Alias},
		{"hostname", row.Hostname},
		{"username", row.Username},
		{"cpu", row.Cpu},
		{"memory", row.Memory},
		{"os", row.Os},
		{"version", row.Version},
	} {
		if field.value != nil {
			updates[field.column] = *field.value
		}
	}
	return updates
}

// applyPeerImportRow writes one resolved registration's metadata. The
// projection is located by GUID and, for a known registration, created from it
// when absent: that is the established minimal derived projection, exactly as
// the claim resolver creates it. It never creates an HBBS registration or a
// device identity. An existing row in another match state is a conflict,
// because import must not write match state. The metadata update itself writes
// only editable columns and is conditioned on the matched projection read here,
// so a row concurrently quarantined or removed is reported as an error instead
// of being edited. A projection created here is valid derived state and is not
// rolled back if the later metadata update fails; the next import converges.
func applyPeerImportRow(result PeerImportResult, row PeerImportRowInput, registration PeerRegistration) PeerImportResult {
	if registration.Guid == "" {
		return peerImportError(result, PeerImportReasonRegistrationInvalid)
	}
	peer, found, err := findPeerProjectionByGuid(DB, registration.Guid)
	if err != nil {
		return peerImportError(result, PeerImportReasonMutationFailed)
	}
	if !found {
		normalized, normalizeErr := normalizePeerUuid(registration.Uuid)
		if normalizeErr != nil || normalized == "" {
			return peerImportError(result, PeerImportReasonRegistrationInvalid)
		}
		organizationID, orgErr := consumedPeerDeploymentOrganization(DB, registration.Id, normalized, registration.Pk)
		if orgErr != nil {
			return peerImportError(result, PeerImportReasonMutationFailed)
		}
		created, createErr := createPeerProjectionRow(DB, registration, normalized, organizationID)
		if createErr != nil {
			return peerImportError(result, PeerImportReasonMutationFailed)
		}
		peer = created
	}
	if peer.MatchState != model.PeerMatchStateMatched {
		return peerImportError(result, PeerImportReasonProjectionConflict)
	}
	updates := peerImportMetadata(row)
	if len(updates) == 0 {
		// Nothing editable was sent: the row is already in the requested
		// state, so this is an idempotent success without a write.
		result.Result = PeerImportResultUpdated
		return result
	}
	// The matched state read above is part of the UPDATE predicate: a row
	// quarantined or removed in between is not edited.
	matched := DB.Model(&model.Peer{}).
		Where("row_id = ? AND guid = ? AND match_state = ?",
			peer.RowId, registration.Guid, model.PeerMatchStateMatched)
	res := matched.UpdateColumns(updates)
	if res.Error != nil {
		return peerImportError(result, PeerImportReasonMutationFailed)
	}
	if res.RowsAffected == 0 {
		// MySQL reports changed rows, not matched rows: an update whose values
		// already equal the stored ones affects zero rows. A point read with the
		// same predicate tells that apart from a row that was concurrently
		// quarantined or removed.
		var count int64
		if err := DB.Model(&model.Peer{}).
			Where("row_id = ? AND guid = ? AND match_state = ?",
				peer.RowId, registration.Guid, model.PeerMatchStateMatched).
			Count(&count).Error; err != nil || count == 0 {
			return peerImportError(result, PeerImportReasonMutationFailed)
		}
	}
	result.Result = PeerImportResultUpdated
	return result
}

// ImportPeerRegistrations applies one bounded CSV import batch. Every row id is
// resolved with the typed HBBS point read before the first write, so an
// unavailable HBBS or an expired request deadline leaves the request without any
// write; an unknown id is a per-row not_found result. It never creates an HBBS
// registration or a device identity, but a known registration's missing derived
// projection is created (exactly as the claim resolver does). A registration
// answer whose id does not match the requested id is a per-row error and is
// never projected. Duplicate ids are all rejected. The returned slice is in
// request order; a request-level error means the results are not usable.
func (ps *PeerService) ImportPeerRegistrations(rows []PeerImportRowInput) ([]PeerImportResult, error) {
	if len(rows) == 0 {
		return []PeerImportResult{}, nil
	}
	if len(rows) > PeerImportMaxRows {
		return nil, ErrPeerImportTooManyRows
	}
	results := make([]PeerImportResult, len(rows))
	idCounts := make(map[string]int, len(rows))
	for _, row := range rows {
		if row.Id != "" {
			idCounts[row.Id]++
		}
	}
	pending := make([]int, 0, len(rows))
	for i, row := range rows {
		results[i] = PeerImportResult{Index: i, Id: row.Id}
		if reason := validatePeerImportRow(row, idCounts); reason != "" {
			results[i].Result = PeerImportResultInvalid
			results[i].Reason = reason
			continue
		}
		pending = append(pending, i)
	}
	// Resolve every registration before the first write. The underlying error
	// text is dropped: a malformed HBBS answer can echo a peer id. The total
	// read time is bounded: an expired request writes nothing.
	registrations := make(map[int]PeerRegistration, len(pending))
	lookup := ps.claimLookup()
	deadline := peerImportNow().Add(PeerImportDeadline)
	for _, i := range pending {
		if peerImportNow().After(deadline) {
			return nil, ErrPeerImportUnavailable
		}
		registration, err := lookup.GetRegistrationById(rows[i].Id)
		if errors.Is(err, ErrPeerNotFound) {
			results[i].Result = PeerImportResultNotFound
			results[i].Reason = PeerImportReasonRegistrationMissing
			continue
		}
		if err != nil || registration == nil {
			return nil, ErrPeerImportUnavailable
		}
		if !peerImportRegistrationValid(rows[i].Id, *registration) {
			results[i] = peerImportError(results[i], PeerImportReasonRegistrationInvalid)
			continue
		}
		registrations[i] = *registration
	}
	for _, i := range pending {
		registration, ok := registrations[i]
		if !ok {
			continue
		}
		results[i] = applyPeerImportRow(results[i], rows[i], registration)
	}
	return results, nil
}
