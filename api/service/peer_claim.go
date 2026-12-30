package service

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// PeerClaimLookup is the HBBS point-read seam used by the pre-login device
// claim resolver and the admin registration import. ServerCmdRegistrationSource
// implements it over the typed loopback command client; unit tests substitute a
// fake so they never need a real HBBS process.
type PeerClaimLookup interface {
	GetRegistrationById(id string) (*PeerRegistration, error)
}

// Peer claim error classes. They are distinct so an HTTP boundary can choose
// the stock client contract per case instead of collapsing every failure into
// "not found". None of their texts contains a peer id, UUID or address.
var (
	// ErrPeerClaimInvalid rejects a malformed client claim before any lookup.
	ErrPeerClaimInvalid = errors.New("peer claim: invalid device claim")
	// ErrPeerClaimRegistrationNotFound means HBBS has no registration for the
	// claimed id.
	ErrPeerClaimRegistrationNotFound = errors.New("peer claim: HBBS registration not found")
	// ErrPeerClaimIdentityMismatch means the claimed UUID is not the identity
	// HBBS registered for the device.
	ErrPeerClaimIdentityMismatch = errors.New("peer claim: UUID does not match the HBBS registration")
	// ErrPeerClaimUnavailable means HBBS could not be reached or answered
	// unusably; retrying later may succeed.
	ErrPeerClaimUnavailable = errors.New("peer claim: HBBS registration lookup unavailable")
	// ErrPeerClaimStore means the API projection database failed.
	ErrPeerClaimStore = errors.New("peer claim: projection database error")
	// ErrPeerClaimRowMissing means the projection row for an established
	// registration is absent (never created, or vanished concurrently).
	ErrPeerClaimRowMissing = errors.New("peer claim: projection row missing")
)

// maxPeerClaimUuidBytes bounds the raw client UUID representation before it is
// normalized. It matches the wire bound HBBS applies to a registration UUID.
const maxPeerClaimUuidBytes = maxPeerUuidHexBytes

// PeerClaim is a validated client claim correlated with the authoritative HBBS
// registration and its API projection row.
type PeerClaim struct {
	Registration PeerRegistration
	Peer         model.Peer
}

// ResolvePeerClaim validates a client-claimed id/uuid pair, reads the HBBS
// registration by id and correlates the claim with the API projection.
//
// A missing projection row is created exactly as the projection sync creates
// it: HBBS identity, match state matched, assignment none, the registration's
// status marker with the confirming instant, UUID in client JSON form and no
// inventory or owner. A concurrent unique-GUID insert is retried as
// a read. It never creates an HBBS registration and never touches quarantined
// NULL-GUID rows.
func ResolvePeerClaim(db *gorm.DB, lookup PeerClaimLookup, id, uuid string) (*PeerClaim, error) {
	return resolvePeerClaim(db, lookup, id, uuid, true)
}

// FindPeerClaim is ResolvePeerClaim without the projection insert: it fails
// with ErrPeerClaimRowMissing when HBBS knows the device but the API has no
// projection row. Presence updates use it so they never create a row.
func FindPeerClaim(db *gorm.DB, lookup PeerClaimLookup, id, uuid string) (*PeerClaim, error) {
	return resolvePeerClaim(db, lookup, id, uuid, false)
}

// ResolvePeerClaimGuid validates a claim like ResolvePeerClaim, ensures its projection row exists, and returns the registration GUID.
func ResolvePeerClaimGuid(db *gorm.DB, lookup PeerClaimLookup, id, uuid string) (string, error) {
	registration, registrationUuid, err := resolvePeerClaimRegistration(lookup, id, uuid)
	if err != nil {
		return "", err
	}
	if db == nil {
		return "", fmt.Errorf("%w: no database", ErrPeerClaimStore)
	}
	row, found, err := findPeerProjectionForClaimGuid(db, registration.Guid)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	if found {
		if err := claimPeerProjectionFromReservation(db, *registration, registrationUuid, &row); err != nil {
			return "", err
		}
		return registration.Guid, nil
	}
	organizationID, err := consumedPeerDeploymentOrganization(db, registration.Id, registrationUuid, registration.Pk)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	if err := createLeanPeerProjectionRow(db, *registration, registrationUuid, organizationID); err != nil {
		return "", fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	return registration.Guid, nil
}

func resolvePeerClaim(db *gorm.DB, lookup PeerClaimLookup, id, uuid string, createMissing bool) (*PeerClaim, error) {
	registration, registrationUuid, err := resolvePeerClaimRegistration(lookup, id, uuid)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, fmt.Errorf("%w: no database", ErrPeerClaimStore)
	}

	claim := &PeerClaim{Registration: *registration}
	row, found, err := findPeerProjectionByGuid(db, registration.Guid)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	if found {
		if err := claimPeerProjectionFromReservation(db, *registration, registrationUuid, &row); err != nil {
			return nil, err
		}
		claim.Peer = row
		return claim, nil
	}
	if !createMissing {
		return nil, ErrPeerClaimRowMissing
	}

	organizationID, err := consumedPeerDeploymentOrganization(db, registration.Id, registrationUuid, registration.Pk)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	row, err = createPeerProjectionRow(db, *registration, registrationUuid, organizationID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	claim.Peer = row
	return claim, nil
}

// claimPeerProjectionFromReservation attributes an existing org=0 projection
// row from an exact consumed deployment reservation (id + uuid_hex + pk_hex).
// A conflicting existing owner/group is refused rather than reattributed; a
// disabled reservation organization leaves the row unassigned.
func claimPeerProjectionFromReservation(db *gorm.DB, registration PeerRegistration, registrationUuid string, row *model.Peer) error {
	if row == nil || row.OrganizationId != 0 {
		return nil
	}
	orgID, err := consumedPeerDeploymentOrganization(db, registration.Id, registrationUuid, registration.Pk)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	if orgID == 0 {
		return nil
	}
	claimed, ok, err := claimPeerOrganizationByRowID(db, row.RowId, orgID)
	if err != nil {
		if errors.Is(err, ErrPeerOrganizationMismatch) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	if ok {
		*row = claimed
	}
	return nil
}

func resolvePeerClaimRegistration(lookup PeerClaimLookup, id, uuid string) (*PeerRegistration, string, error) {
	normalizedUuid, err := validatePeerClaim(id, uuid)
	if err != nil {
		return nil, "", err
	}
	if lookup == nil {
		return nil, "", fmt.Errorf("%w: no registration lookup", ErrPeerClaimUnavailable)
	}
	registration, err := lookup.GetRegistrationById(id)
	if err != nil {
		return nil, "", classifyPeerClaimLookupError(err)
	}
	if registration == nil {
		return nil, "", fmt.Errorf("%w: empty registration", ErrPeerClaimUnavailable)
	}
	registrationUuid, err := normalizePeerUuid(registration.Uuid)
	if err != nil || registrationUuid == "" || registrationUuid != normalizedUuid {
		return nil, "", ErrPeerClaimIdentityMismatch
	}
	if registration.Id != id ||
		len(registration.Guid) != peerGuidHexChars || !isLowerHex(registration.Guid) {
		return nil, "", fmt.Errorf("%w: inconsistent registration", ErrPeerClaimUnavailable)
	}
	return registration, registrationUuid, nil
}

// validatePeerClaim enforces the client claim shape and returns the UUID in
// canonical lower-case hex for byte comparison with HBBS.
func validatePeerClaim(id, uuid string) (string, error) {
	if err := ruleServerPeerID(id); err != nil {
		return "", fmt.Errorf(
			"%w: id must be 1..%d characters from A-Z a-z 0-9 . _ -",
			ErrPeerClaimInvalid, maxServerPeerIDBytes,
		)
	}
	if uuid == "" || len(uuid) > maxPeerClaimUuidBytes {
		return "", fmt.Errorf(
			"%w: uuid must be 1..%d bytes",
			ErrPeerClaimInvalid, maxPeerClaimUuidBytes,
		)
	}
	normalized, err := normalizePeerUuid(uuid)
	if err != nil || normalized == "" || len(normalized) > maxPeerUuidHexBytes {
		return "", fmt.Errorf("%w: uuid is not a bounded, unambiguous UUID encoding", ErrPeerClaimInvalid)
	}
	return normalized, nil
}

// classifyPeerClaimLookupError maps the HBBS command boundary errors to claim
// classes. It deliberately drops the underlying text, which can echo the
// claimed id from a malformed HBBS answer.
func classifyPeerClaimLookupError(err error) error {
	switch {
	case errors.Is(err, ErrPeerNotFound):
		return ErrPeerClaimRegistrationNotFound
	case errors.Is(err, ErrPeerCommandFailed):
		return fmt.Errorf("%w: HBBS reported a command failure", ErrPeerClaimUnavailable)
	case errors.Is(err, ErrPeerResponseMalformed):
		return fmt.Errorf("%w: HBBS returned a malformed answer", ErrPeerClaimUnavailable)
	default:
		return fmt.Errorf("%w: HBBS command transport failed", ErrPeerClaimUnavailable)
	}
}

// findPeerProjectionByGuid reads the single projection row carrying guid.
func findPeerProjectionByGuid(db *gorm.DB, guid string) (model.Peer, bool, error) {
	var rows []model.Peer
	if err := db.Where("guid = ?", guid).Limit(1).Find(&rows).Error; err != nil {
		return model.Peer{}, false, err
	}
	if len(rows) == 0 {
		return model.Peer{}, false, nil
	}
	return rows[0], true, nil
}

// findPeerProjectionForClaimGuid reads the lean columns needed to attribute an
// existing projection row by GUID without loading inventory metadata.
func findPeerProjectionForClaimGuid(db *gorm.DB, guid string) (model.Peer, bool, error) {
	var rows []model.Peer
	if err := db.Select("row_id", "id", "organization_id", "user_id", "group_id", "guid").
		Where("guid = ?", guid).Limit(1).Find(&rows).Error; err != nil {
		return model.Peer{}, false, err
	}
	if len(rows) == 0 {
		return model.Peer{}, false, nil
	}
	return rows[0], true, nil
}

func peerProjectionExists(db *gorm.DB, guid string) (bool, error) {
	var rows []model.Peer
	if err := db.Select("row_id").Where("guid = ?", guid).Limit(1).Find(&rows).Error; err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

func newPeerProjectionRow(registration PeerRegistration, normalizedUuid string, organizationID uint) model.Peer {
	guid := registration.Guid
	status := registration.Status
	return model.Peer{
		Id:              registration.Id,
		OrganizationId:  organizationID,
		Uuid:            peerUuidStorageRepresentation(normalizedUuid),
		Guid:            &guid,
		MatchState:      model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateNone,
		HbbsOnline:      registration.Online,
		LastHbbsSeen:    registration.LastSeen,
		HbbsStatus:      &status,
		HbbsStatusAt:    time.Now().Unix(),
	}
}

func insertPeerProjectionRow(db *gorm.DB, registration PeerRegistration, normalizedUuid string, organizationID uint) (model.Peer, error) {
	if organizationID == 0 {
		created := newPeerProjectionRow(registration, normalizedUuid, 0)
		err := db.Session(&gorm.Session{SkipDefaultTransaction: true}).Create(&created).Error
		return created, err
	}
	var created model.Peer
	err := db.Transaction(func(tx *gorm.DB) error {
		created = newPeerProjectionRow(registration, normalizedUuid, organizationID)
		rows := []*model.Peer{&created}
		if err := lockPeerAttributionOrganizationsTx(tx, rows); err != nil {
			return err
		}
		return tx.Create(&created).Error
	})
	return created, err
}

// createPeerProjectionRow inserts the minimal projection row (HBBS identity,
// matched status/presence and this read's instant) and treats a lost unique-GUID
// race as a read. An unassigned insert is one autocommit statement; a
// reservation-attributed insert takes the organization SHARE lock in a short
// transaction. On failure the row is re-read in a fresh session, so MySQL
// REPEATABLE READ sees the winner. When no row is found, the original insert
// error is returned unchanged.
func createPeerProjectionRow(db *gorm.DB, registration PeerRegistration, normalizedUuid string, organizationID uint) (model.Peer, error) {
	created, insertErr := insertPeerProjectionRow(db, registration, normalizedUuid, organizationID)
	if insertErr == nil {
		return created, nil
	}
	conflicting, found, err := findPeerProjectionByGuid(db, registration.Guid)
	if err != nil {
		return model.Peer{}, err
	}
	if !found {
		return model.Peer{}, insertErr
	}
	return conflicting, nil
}

func createLeanPeerProjectionRow(db *gorm.DB, registration PeerRegistration, normalizedUuid string, organizationID uint) error {
	_, insertErr := insertPeerProjectionRow(db, registration, normalizedUuid, organizationID)
	if insertErr == nil {
		return nil
	}
	found, err := peerProjectionExists(db, registration.Guid)
	if err != nil {
		return err
	}
	if !found {
		return insertErr
	}
	return nil
}

// PeerSysinfoInventory is the client-reported inventory that /api/sysinfo may
// write to a projection row.
type PeerSysinfoInventory struct {
	Hostname string
	Cpu      string
	Memory   string
	Os       string
	Username string
	Version  string
}

// Peer inventory field caps, in bytes. They are the documented API contract for
// the unauthenticated /api/sysinfo report: a value over its cap is rejected,
// never truncated. The model columns are unbounded text, so these are not a
// database limit; 255 is the conventional varchar(255) identifier bound (a full
// host name is at most 253 bytes), 128 covers the short CPU and memory model
// strings, and 64 covers a version string.
const (
	PeerInventoryHostnameMaxBytes = 255
	PeerInventoryUsernameMaxBytes = 255
	PeerInventoryOsMaxBytes       = 255
	PeerInventoryCpuMaxBytes      = 128
	PeerInventoryMemoryMaxBytes   = 128
	PeerInventoryVersionMaxBytes  = 64
)

// ValidatePeerSysinfoInventory rejects inventory the API must not store: a
// field over its documented cap, or any NUL/control character. The returned
// error names the field and never includes the submitted value.
func ValidatePeerSysinfoInventory(inventory PeerSysinfoInventory) error {
	for _, field := range []struct {
		name  string
		value string
		max   int
	}{
		{"hostname", inventory.Hostname, PeerInventoryHostnameMaxBytes},
		{"username", inventory.Username, PeerInventoryUsernameMaxBytes},
		{"os", inventory.Os, PeerInventoryOsMaxBytes},
		{"cpu", inventory.Cpu, PeerInventoryCpuMaxBytes},
		{"memory", inventory.Memory, PeerInventoryMemoryMaxBytes},
		{"version", inventory.Version, PeerInventoryVersionMaxBytes},
	} {
		if len(field.value) > field.max {
			return fmt.Errorf("%w: %s exceeds %d bytes", ErrPeerClaimInvalid, field.name, field.max)
		}
		for i := 0; i < len(field.value); i++ {
			if b := field.value[i]; b < 0x20 || b == 0x7f {
				return fmt.Errorf("%w: %s contains a control character", ErrPeerClaimInvalid, field.name)
			}
		}
	}
	return nil
}

// UpdateSysinfoInventory applies one atomic inventory-only update to the
// projection row identified by guid. It writes exactly hostname, cpu, memory,
// os, username, version and last_sysinfo_at; identity, owner, group, alias,
// projection state and presence columns are never written. A vanished row is
// an error, never a silent success. The inventory is validated here as well as
// at the HTTP boundary: an over-cap or control-laden value is rejected before
// any write.
func (ps *PeerService) UpdateSysinfoInventory(guid string, inventory PeerSysinfoInventory, at int64) error {
	if guid == "" {
		return ErrPeerClaimRowMissing
	}
	if err := ValidatePeerSysinfoInventory(inventory); err != nil {
		return err
	}
	result := DB.Model(&model.Peer{}).Where("guid = ?", guid).UpdateColumns(map[string]any{
		"hostname":        inventory.Hostname,
		"cpu":             inventory.Cpu,
		"memory":          inventory.Memory,
		"os":              inventory.Os,
		"username":        inventory.Username,
		"version":         inventory.Version,
		"last_sysinfo_at": at,
	})
	if result.Error != nil {
		return fmt.Errorf("%w: %v", ErrPeerClaimStore, result.Error)
	}
	if result.RowsAffected > 0 {
		return nil
	}
	// MySQL reports changed rows, not matched rows: an update whose values
	// already equal the stored ones affects zero rows even though the row
	// exists. Distinguish that from a vanished row with a point read.
	var count int64
	if err := DB.Model(&model.Peer{}).Where("guid = ?", guid).Count(&count).Error; err != nil {
		return fmt.Errorf("%w: %v", ErrPeerClaimStore, err)
	}
	if count == 0 {
		return ErrPeerClaimRowMissing
	}
	return nil
}
