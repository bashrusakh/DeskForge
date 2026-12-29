package service

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// DeviceDeploymentService owns the stock client deployment handshake: the
// pending identity tuple of one peer id and the one-shot consumption HBBS
// performs through the loopback deploy-consume command (or the legacy
// deploy-policy command).
type DeviceDeploymentService struct{}

// DeviceDeployResult is one stock-client deployment answer code. The answer
// body is exactly {"result":"<CODE>"}.
type DeviceDeployResult string

const (
	// DeviceDeployResultOK means the identity is deployed: a matching HBBS
	// registration exists, or the deployment row now carries this tuple.
	DeviceDeployResultOK DeviceDeployResult = "OK"
	// DeviceDeployResultNotEnabled means RequireDeployment is off, so no
	// deployment row is needed.
	DeviceDeployResultNotEnabled DeviceDeployResult = "NOT_ENABLED"
	// DeviceDeployResultInvalidInput means the id, UUID or public key is
	// malformed.
	DeviceDeployResultInvalidInput DeviceDeployResult = "INVALID_INPUT"
	// DeviceDeployResultIDTaken means the peer id is already bound to a
	// different identity (an HBBS registration or an unconsumed deployment).
	DeviceDeployResultIDTaken DeviceDeployResult = "ID_TAKEN"
	// DeviceDeployResultServerError means the server could not complete the
	// request, including an organization-bound retry after its deployment token
	// has expired.
	DeviceDeployResultServerError DeviceDeployResult = "SERVER_ERROR"
)

// DeviceDeployTTL bounds how long an unconsumed deployment stays usable.
// Expiry is not a permission lifetime: the record is consumed once by a
// successful registration check, and a consumed or expired record is replaced
// by the next deployment of the same peer id.
const DeviceDeployTTL = 24 * time.Hour

// deviceDeployNow is the clock seam for deployment expiry and consumption.
var deviceDeployNow = time.Now

// deployPolicyTransaction runs one deployment policy transaction. Tests
// replace it to inject a lost commit acknowledgement.
var deployPolicyTransaction = func(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
	return db.WithContext(ctx).Transaction(fn)
}

// NormalizeDeviceDeployTuple validates one stock deploy body and returns the
// stored forms: the UUID as canonical lower-case hex and the 32-byte public key
// as lower-case hex. The id uses the peer-id grammar, the UUID accepts the same
// bounded hex/base64 representations as a device claim, and the public key must
// be standard base64 of exactly 32 bytes.
func NormalizeDeviceDeployTuple(id, uuid, pk string) (normalizedUuid, pkHex string, err error) {
	normalizedUuid, err = validatePeerClaim(id, uuid)
	if err != nil {
		return "", "", err
	}
	if len(pk) == 0 || len(pk) > 64 {
		return "", "", fmt.Errorf("%w: pk must be standard base64 of 32 bytes", ErrPeerClaimInvalid)
	}
	raw, err := base64.StdEncoding.DecodeString(pk)
	if err != nil || len(raw) != 32 {
		return "", "", fmt.Errorf("%w: pk must be standard base64 of 32 bytes", ErrPeerClaimInvalid)
	}
	return normalizedUuid, hex.EncodeToString(raw), nil
}

// requireDeploymentEnabled reads the singleton gate. An absent policy row is
// the zero policy, so the gate is off.
func requireDeploymentEnabled(db *gorm.DB) (bool, error) {
	var policy model.AccessPolicy
	err := db.Select("require_deployment").Where("id = ?", model.AccessPolicyID).First(&policy).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return policy.RequireDeployment, nil
}

// validateDeployTokenState classifies the persisted token row state shared by
// the pre-transaction check and the locking transaction re-check.
func validateDeployTokenState(token *model.DeviceApiToken, tokenOrg uint, now int64, orgIsolation bool) error {
	if token.Id == 0 {
		return ErrDeviceTokenInvalid
	}
	switch {
	case token.RevokedAt != 0:
		return ErrDeviceTokenRevoked
	case token.ExpiresAt > 0 && token.ExpiresAt <= now:
		return ErrDeviceTokenExpired
	}
	if orgIsolation && token.OrganizationId != tokenOrg {
		return ErrDeviceTokenInvalid
	}
	return nil
}

// Deploy handles one POST /api/devices/deploy request and returns the answer
// code. token is the authenticated device API token; lookup is the HBBS
// point-read seam.
//
// Rules, in order:
//
//  1. A malformed id, UUID or public key is INVALID_INPUT and writes nothing.
//  2. An HBBS registration for the id decides the identity: a different UUID
//     or public key is ID_TAKEN, a matching one is OK (idempotent), and an
//     unreachable HBBS is SERVER_ERROR.
//  3. With RequireDeployment off the answer is NOT_ENABLED: no row is written.
//  4. Otherwise the one row for the id is created or reused in one audited
//     transaction: the presenting token is re-checked there (still existing,
//     unrevoked and unexpired) before any row is written, the same tuple is
//     OK, a different unconsumed tuple is ID_TAKEN, and a consumed or expired
//     row is replaced with a bounded expiry. A database failure or a token
//     revoked in flight is SERVER_ERROR.
//
// With organizations enabled, the existing-registration answer is also decided
// in an audited transaction that locks and re-checks the persisted token before
// any success audit, and the no-registration decision validates the token
// before ID_TAKEN or NOT_ENABLED.
//
// The deployment never creates or changes an HBBS registration. Every answer
// is recorded as a device_deploy server audit entry carrying the token id and
// the result code, never the UUID, public key or secret.
func (ds *DeviceDeploymentService) Deploy(id, uuid, pk string, token *model.DeviceApiToken, lookup PeerClaimLookup) DeviceDeployResult {
	tokenId := uint(0)
	tokenOrg := uint(0)
	if token != nil {
		tokenId = token.Id
		if organizationsFeatureEnabled() {
			if tokenId == 0 {
				recordServerAuditBestEffort(deviceDeployAuditEntry(0, 0, id, DeviceDeployResultServerError))
				return DeviceDeployResultServerError
			}
			tokenOrg = token.OrganizationId
			if DB == nil {
				tokenOrg = 0
				recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
				return DeviceDeployResultServerError
			}
			var stored model.DeviceApiToken
			err := DB.Select("id", "organization_id", "revoked_at", "expires_at").
				Where("id = ?", tokenId).Limit(1).Find(&stored).Error
			if err != nil || stored.Id == 0 {
				tokenOrg = 0
				recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
				return DeviceDeployResultServerError
			}
			tokenOrg = stored.OrganizationId
			if token.OrganizationId != 0 && token.OrganizationId != stored.OrganizationId {
				recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
				return DeviceDeployResultServerError
			}
			now := deviceDeployNow().Unix()
			if err := validateDeployTokenState(&stored, tokenOrg, now, true); err != nil {
				recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
				return DeviceDeployResultServerError
			}
			if tokenOrg > 0 {
				if err := requireDeviceDeployOrgEnabled(DB, tokenOrg); err != nil {
					recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
					return DeviceDeployResultServerError
				}
			}
		}
	}
	normalizedUuid, pkHex, err := NormalizeDeviceDeployTuple(id, uuid, pk)
	if err != nil {
		recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, "", DeviceDeployResultInvalidInput))
		return DeviceDeployResultInvalidInput
	}
	if lookup == nil || DB == nil {
		recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
		return DeviceDeployResultServerError
	}
	registration, lookupErr := lookup.GetRegistrationById(id)
	switch {
	case lookupErr == nil:
		if registration == nil {
			recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
			return DeviceDeployResultServerError
		}
		registrationUuid, normalizeErr := normalizePeerUuid(registration.Uuid)
		tupleMismatch := normalizeErr != nil || registrationUuid != normalizedUuid ||
			!strings.EqualFold(registration.Pk, pkHex)
		if organizationsFeatureEnabled() {
			return deployRegisteredPeerForOrg(id, registration.Guid, tokenId, tokenOrg, tupleMismatch, lookup)
		}
		if tupleMismatch {
			recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultIDTaken))
			return DeviceDeployResultIDTaken
		}
		recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultOK))
		return DeviceDeployResultOK
	case errors.Is(lookupErr, ErrPeerNotFound):
		// Not registered yet: the deployment row is what HBBS will check at
		// registration time.
	default:
		recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
		return DeviceDeployResultServerError
	}

	if organizationsFeatureEnabled() {
		return deployNewDeviceForOrg(id, normalizedUuid, pkHex, tokenId, tokenOrg)
	}
	require, err := requireDeploymentEnabled(DB)
	if err != nil {
		recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError))
		return DeviceDeployResultServerError
	}
	if !require {
		recordServerAuditBestEffort(deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultNotEnabled))
		return DeviceDeployResultNotEnabled
	}
	return upsertDeviceDeploymentForOrg(id, normalizedUuid, pkHex, tokenId, tokenOrg)
}

// deployRegisteredPeerForOrg answers an existing HBBS registration with
// organizations enabled. It locks and re-checks the persisted token before
// deciding the peer attribution and writes the answer audit in the same
// transaction, serializing with token revoke and organization disable cleanup.
func deployRegisteredPeerForOrg(id, registrationGuid string, tokenId, tokenOrg uint, tupleMismatch bool, lookup PeerClaimLookup) DeviceDeployResult {
	result := DeviceDeployResultServerError
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		now := deviceDeployNow().Unix()
		if err := requireDeployTokenActive(tx, tokenId, tokenOrg, now); err != nil {
			return err
		}
		if tupleMismatch {
			result = DeviceDeployResultIDTaken
		} else {
			allowed, err := registrationPeerOrgAllowed(tx, id, registrationGuid, tokenOrg, lookup)
			if err != nil {
				return err
			}
			if allowed {
				result = DeviceDeployResultOK
			} else {
				result = DeviceDeployResultIDTaken
			}
		}
		return recordServerAudit(tx, deviceDeployAuditEntry(tokenId, tokenOrg, id, result))
	})
	if outcome.txErr == nil {
		return result
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError),
		outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return DeviceDeployResultServerError
}

// deployNewDeviceForOrg decides a not-yet-registered deployment with
// organizations enabled. Token validation, peer-conflict and policy checks,
// the deployment write and its audit all share one transaction with retry for
// an invisible concurrent winner.
func deployNewDeviceForOrg(id, uuidHex, pkHex string, tokenId, tokenOrg uint) DeviceDeployResult {
	for attempt := 0; ; attempt++ {
		result, outcome := auditedNewDeviceDeployment(id, uuidHex, pkHex, tokenId, tokenOrg)
		switch {
		case errors.Is(outcome.closureErr, errDeviceDeployRace) && attempt == 0:
			continue
		case outcome.txErr == nil:
			return result
		}
		recordServerAuditBestEffort(serverAuditFailedEntry(
			deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError),
			outcome, serverAuditFailureReason(outcome.closureErr), false,
		))
		return DeviceDeployResultServerError
	}
}

func auditedNewDeviceDeployment(id, uuidHex, pkHex string, tokenId, tokenOrg uint) (DeviceDeployResult, serverAuditTxResult) {
	result := DeviceDeployResultServerError
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		now := deviceDeployNow().Unix()
		if err := requireDeployTokenActive(tx, tokenId, tokenOrg, now); err != nil {
			return err
		}
		conflict, err := existingDeployPeerOrgConflict(tx, id, tokenOrg)
		if err != nil {
			return err
		}
		if conflict {
			result = DeviceDeployResultIDTaken
			return recordServerAudit(tx, deviceDeployAuditEntry(tokenId, tokenOrg, id, result))
		}
		require, err := requireDeploymentEnabled(tx)
		if err != nil {
			return err
		}
		if !require {
			result = DeviceDeployResultNotEnabled
			return recordServerAudit(tx, deviceDeployAuditEntry(tokenId, tokenOrg, id, result))
		}
		result, err = decideDeviceDeploymentTx(tx, id, uuidHex, pkHex, tokenId, tokenOrg, now)
		return err
	})
	return result, outcome
}

// registrationPeerOrgAllowed checks an existing HBBS registration's projection
// attribution against the presenting token organization. With organizations
// enabled, a token may reuse an already attributed peer only for the same
// organization; an unowned/org-zero projection row requires a matched
// projection row whose GUID equals the captured registration GUID and a valid
// receipt binding that GUID to the token organization. A missing projection row
// grants no right. Server-scoped legacy tokens (org 0) keep accepting unowned
// rows but never an org-attributed row.
func registrationPeerOrgAllowed(db *gorm.DB, id, registrationGuid string, tokenOrg uint, lookup PeerClaimLookup) (bool, error) {
	var peers []model.Peer
	if err := db.Select("row_id", "id", "user_id", "group_id", "assignment_state", "guid", "match_state").
		Where("id = ?", id).Find(&peers).Error; err != nil {
		return false, err
	}
	if len(peers) == 0 {
		if tokenOrg == 0 {
			return true, nil
		}
		return false, nil
	}
	for i := range peers {
		org, err := PeerOrganizationID(db, &peers[i])
		if err != nil {
			return false, err
		}
		if org > 0 {
			if org != tokenOrg {
				return false, nil
			}
			continue
		}
		if tokenOrg == 0 {
			continue
		}
		if !hasValidDeployReceiptProof(&peers[i], registrationGuid, tokenOrg, lookup) {
			return false, nil
		}
	}
	return true, nil
}

// existingDeployPeerOrgConflict reports whether any existing projection peer
// row for id is attributed to an organization other than tokenOrg. Unowned and
// own-organization rows continue through the existing registration policy.
func existingDeployPeerOrgConflict(db *gorm.DB, id string, tokenOrg uint) (bool, error) {
	if db == nil {
		return false, errors.New("device deploy: database is nil")
	}
	var peers []model.Peer
	if err := db.Select("row_id", "id", "user_id", "group_id", "assignment_state").
		Where("id = ?", id).Find(&peers).Error; err != nil {
		return false, err
	}
	for i := range peers {
		org, err := PeerOrganizationID(db, &peers[i])
		if err != nil {
			return false, err
		}
		if org > 0 && org != tokenOrg {
			return true, nil
		}
	}
	return false, nil
}

// loadDeviceDeployment returns the one deployment row for the peer id, or nil
// when it does not exist yet. The peer id is the unique external identity; the
// surrogate RowId is never used for lookup.
func loadDeviceDeployment(tx *gorm.DB, id string) (*model.DeviceDeployment, error) {
	var row model.DeviceDeployment
	err := tx.Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// requireOrgDeploymentMutationEntitled rejects an organization-bound
// deployment row create or replace when commercial enforcement is active and
// the effective license is expired.
func requireOrgDeploymentMutationEntitled(tx *gorm.DB, tokenOrg uint) error {
	if !organizationsFeatureEnabled() || tokenOrg == 0 {
		return nil
	}
	_, err := orgMutationEntitlements(tx)
	return err
}

// decideDeviceDeployment answers one deploy request against the stored row:
// the same live tuple is an idempotent OK unless its organization-bound token
// has expired, a different live tuple is ID_TAKEN, and a consumed or expired
// row is replaced with the new tuple.
//
// The replacement is a compare-and-swap on the state that was read (row id,
// consumption instant and expiry): a concurrent deploy that already replaced
// the row makes it match zero rows, so this request cannot overwrite it and
// audit OK for a tuple the table no longer stores. On zero rows the row is
// re-read and the request answers for the stored state; a row removed by a
// concurrent revocation is answered as unavailable and is never recreated.
// When the re-read still shows the pre-update snapshot (MySQL REPEATABLE
// READ), the whole transaction is retried once. A replacement failure is
// returned as an error, never as an answer.
func decideDeviceDeployment(tx *gorm.DB, row *model.DeviceDeployment, id, uuidHex, pkHex string, tokenId, tokenOrg uint, now, expiresAt int64) (DeviceDeployResult, error) {
	for attempt := 0; ; attempt++ {
		if organizationsFeatureEnabled() && row.OrganizationId != tokenOrg {
			return DeviceDeployResultIDTaken, nil
		}
		if row.ConsumedAt == 0 && row.ExpiresAt > now {
			if row.UuidHex == uuidHex && row.PkHex == pkHex {
				if organizationsFeatureEnabled() && row.TokenId != tokenId {
					var boundToken model.DeviceApiToken
					if err := tx.Select("id", "expires_at").
						Where("id = ?", row.TokenId).Limit(1).Find(&boundToken).Error; err != nil {
						return DeviceDeployResultServerError, err
					}
					if boundToken.Id != 0 && boundToken.ExpiresAt > 0 && boundToken.ExpiresAt <= now {
						return DeviceDeployResultServerError, nil
					}
				}
				return DeviceDeployResultOK, nil
			}
			return DeviceDeployResultIDTaken, nil
		}
		if err := requireOrgDeploymentMutationEntitled(tx, tokenOrg); err != nil {
			return DeviceDeployResultServerError, err
		}
		updates := map[string]any{
			"uuid_hex":    uuidHex,
			"pk_hex":      pkHex,
			"token_id":    tokenId,
			"expires_at":  expiresAt,
			"consumed_at": 0,
		}
		if organizationsFeatureEnabled() {
			updates["organization_id"] = tokenOrg
		}
		res := tx.Model(&model.DeviceDeployment{}).
			Where("row_id = ? AND consumed_at = ? AND expires_at = ?", row.RowId, row.ConsumedAt, row.ExpiresAt).
			Updates(updates)
		if res.Error != nil {
			return DeviceDeployResultServerError, res.Error
		}
		if res.RowsAffected == 1 {
			return DeviceDeployResultOK, nil
		}
		next, err := loadDeviceDeployment(tx, id)
		if err != nil {
			return DeviceDeployResultServerError, err
		}
		if next == nil {
			// Revocation is the only remover of a deployment row, and it
			// runs in the same transaction as the token revoke. Recreating
			// the row here would undo that revocation, so answer with the
			// undecidable failure code instead and leave it removed.
			return DeviceDeployResultServerError, nil
		}
		if attempt == 1 {
			return DeviceDeployResultServerError, errDeviceDeployRace
		}
		row = next
	}
}

// errDeviceDeployRace asks for one retry of the deployment transaction in a
// fresh snapshot: a concurrent deploy won the unique-id insert or replaced the
// row this request was deciding, and the winner is not visible to this
// transaction's snapshot (MySQL REPEATABLE READ keeps the snapshot of the
// first read). A fresh transaction reads the committed row.
var errDeviceDeployRace = errors.New("device deployment: concurrent update")

// requireDeployTokenActive locks and re-checks the presenting token inside the
// deploy transaction, before any deployment row is written. The token was
// authenticated before the request, but a revoke or organization disable can
// commit between that answer and this write; locking the persisted token row
// serializes this deployment with those cleanups, which update the token row
// before deleting unconsumed deployments. The token row lock is always taken
// before any deployment row lock. The check is repeated by every attempt
// because each attempt is a new transaction. tokenId 0 means no token row was
// presented (internal callers), so there is no credential to check, but an
// organization-scoped internal deployment still requires an enabled
// organization.
func requireDeployTokenActive(tx *gorm.DB, tokenId, tokenOrg uint, now int64) error {
	orgIsolation := organizationsFeatureEnabled()
	if tokenId == 0 {
		if orgIsolation && tokenOrg > 0 {
			return requireDeviceDeployOrgEnabled(tx, tokenOrg)
		}
		return nil
	}
	var token model.DeviceApiToken
	// Find, not First: a token revoked and removed before this attempt is an
	// expected answer, not a query error to log.
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "organization_id", "revoked_at", "expires_at").
		Where("id = ?", tokenId).Limit(1).Find(&token).Error; err != nil {
		return err
	}
	if err := validateDeployTokenState(&token, tokenOrg, now, orgIsolation); err != nil {
		return err
	}
	if orgIsolation && token.OrganizationId > 0 {
		if err := requireDeviceDeployOrgEnabled(tx, token.OrganizationId); err != nil {
			return err
		}
	}
	return nil
}

// requireDeviceDeployOrgEnabled validates an organization referenced by a
// deployment token or row. Missing or disabled organizations are invalid
// credentials for this operation.
func requireDeviceDeployOrgEnabled(db *gorm.DB, orgID uint) error {
	_, err := loadEnabledOrganization(scopeSubqueryDB(db), orgID)
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrOrgContextDenied) {
		return ErrDeviceTokenInvalid
	}
	return err
}

// upsertDeviceDeployment keeps exactly one row per peer id. The row and its
// audit entry commit together, so a failed audit write does not leave a
// deployment that was never recorded.
//
// A concurrent first deploy of the same id is decided by the unique peer id
// index, not by the preceding read: the losing insert writes nothing, and the
// row is re-read so the request answers for the stored tuple (idempotent OK or
// ID_TAKEN) instead of a database error. The insert itself never fails on the
// duplicate: ON CONFLICT DO NOTHING also keeps a PostgreSQL or SQLite
// transaction usable after the conflict, where a unique violation would abort
// it. On MySQL, GORM renders the same clause as ON DUPLICATE KEY UPDATE
// row_id = row_id, which likewise swallows a duplicate on any unique key, not
// just the peer id. That is acceptable for this table because it has exactly
// two unique keys: the surrogate row_id primary key (auto-assigned; the insert
// never supplies it) and id (the peer id, the one conflict this insert is
// meant to absorb). When the winner is still invisible to the snapshot, the
// whole transaction is retried once.
func upsertDeviceDeployment(id, uuidHex, pkHex string, tokenId uint) DeviceDeployResult {
	tokenOrg := uint(0)
	if organizationsFeatureEnabled() && tokenId > 0 && DB != nil {
		var token model.DeviceApiToken
		if err := DB.Select("id", "organization_id").Where("id = ?", tokenId).Limit(1).Find(&token).Error; err == nil {
			tokenOrg = token.OrganizationId
		}
	}
	return upsertDeviceDeploymentForOrg(id, uuidHex, pkHex, tokenId, tokenOrg)
}

func upsertDeviceDeploymentForOrg(id, uuidHex, pkHex string, tokenId, tokenOrg uint) DeviceDeployResult {
	for attempt := 0; ; attempt++ {
		result, outcome := auditedDeviceDeploymentUpsert(id, uuidHex, pkHex, tokenId, tokenOrg)
		switch {
		case errors.Is(outcome.closureErr, errDeviceDeployRace) && attempt == 0:
			continue
		case outcome.txErr == nil:
			return result
		}
		recordServerAuditBestEffort(serverAuditFailedEntry(
			deviceDeployAuditEntry(tokenId, tokenOrg, id, DeviceDeployResultServerError),
			outcome, serverAuditFailureReason(outcome.closureErr), false,
		))
		return DeviceDeployResultServerError
	}
}

// decideDeviceDeploymentTx applies one deployment upsert to tx and records its
// answer audit in the same transaction.
func decideDeviceDeploymentTx(tx *gorm.DB, id, uuidHex, pkHex string, tokenId, tokenOrg uint, now int64) (DeviceDeployResult, error) {
	expiresAt := now + int64(DeviceDeployTTL/time.Second)
	row, err := loadDeviceDeployment(tx, id)
	if err != nil {
		return DeviceDeployResultServerError, err
	}
	if row == nil {
		if err := requireOrgDeploymentMutationEntitled(tx, tokenOrg); err != nil {
			return DeviceDeployResultServerError, err
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.DeviceDeployment{
			Id: id, UuidHex: uuidHex, PkHex: pkHex, TokenId: tokenId,
			OrganizationId: tokenOrg, ExpiresAt: expiresAt,
		}).Error; err != nil {
			return DeviceDeployResultServerError, err
		}
		row, err = loadDeviceDeployment(tx, id)
		if err != nil {
			return DeviceDeployResultServerError, err
		}
		if row == nil {
			return DeviceDeployResultServerError, errDeviceDeployRace
		}
	}
	result, err := decideDeviceDeployment(tx, row, id, uuidHex, pkHex, tokenId, tokenOrg, now, expiresAt)
	if err != nil {
		return DeviceDeployResultServerError, err
	}
	if err := recordServerAudit(tx, deviceDeployAuditEntry(tokenId, tokenOrg, id, result)); err != nil {
		return DeviceDeployResultServerError, err
	}
	return result, nil
}

// auditedDeviceDeploymentUpsert is one attempt of upsertDeviceDeployment; the
// returned answer is meaningful only when the outcome carries no error.
func auditedDeviceDeploymentUpsert(id, uuidHex, pkHex string, tokenId, tokenOrg uint) (DeviceDeployResult, serverAuditTxResult) {
	result := DeviceDeployResultServerError
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		now := deviceDeployNow().Unix()
		if err := requireDeployTokenActive(tx, tokenId, tokenOrg, now); err != nil {
			return err
		}
		var err error
		result, err = decideDeviceDeploymentTx(tx, id, uuidHex, pkHex, tokenId, tokenOrg, now)
		return err
	})
	return result, outcome
}

// deviceDeployAuditEntry builds the bounded audit entry of one deploy answer:
// the token id and the result code, never the UUID, public key or secret.
func deviceDeployAuditEntry(tokenId, tokenOrg uint, id string, result DeviceDeployResult) ServerAuditEntry {
	entry := ServerAuditEntry{
		OrganizationId: featureAuditOrganization(tokenOrg),
		Action:         model.ServerAuditActionDeviceDeploy,
		ObjectId:       id,
		Result:         model.ServerAuditResultFailure,
	}
	if result == DeviceDeployResultOK {
		entry.Result = model.ServerAuditResultSuccess
	}
	entry.Context.Count("token_id", int64(tokenId))
	entry.Context.State("deploy_result", string(result))
	return entry
}

// validateDeployPolicyTuple checks the canonical hex tuple HBBS presents on
// the loopback channel. The empty UUID is the "-" form.
func validateDeployPolicyTuple(id, uuidHex, pkHex string) error {
	if err := ruleServerPeerID(id); err != nil {
		return fmt.Errorf("%w: invalid peer id", ErrPeerClaimInvalid)
	}
	if uuidHex != "" && (len(uuidHex) > maxPeerUuidHexBytes || len(uuidHex)%2 != 0 || !isLowerHex(uuidHex)) {
		return fmt.Errorf("%w: uuid must be 1..%d lower-case hex characters", ErrPeerClaimInvalid, maxPeerUuidHexBytes)
	}
	if len(pkHex) != peerPkHexChars || !isLowerHex(pkHex) {
		return fmt.Errorf("%w: pk must be %d lower-case hex characters", ErrPeerClaimInvalid, peerPkHexChars)
	}
	return nil
}

// DeployPolicyDecision answers one loopback deploy-policy query.
//
// With RequireDeployment off it allows (Auto mode) and writes nothing. With it
// on, exactly one unconsumed unexpired row for the id must match both the UUID
// and the public key; a guarded update consumes it and only an update that
// consumed exactly one row allows. The consumption and its
// device_deploy_consume audit entry commit together. A mismatching, missing,
// expired or already consumed row denies. A database failure is an error so
// HBBS answers ERROR and fails closed.
//
// With organizations enabled the transaction first validates and locks the
// deployment row's persisted token (token row before deployment row), requires
// an active organization-matching token and enabled organization for
// organization-owned rows, and retries once if a concurrent deploy replaced
// the candidate row. Missing, revoked, expired or mismatched tokens deny
// without consuming or auditing.
//
// The guarded update is the concurrency control: concurrent queries for one
// record serialize on the row and exactly one observes consumed_at = 0.
func DeployPolicyDecision(ctx context.Context, db *gorm.DB, id, uuidHex, pkHex string) (bool, error) {
	decision, err := deployPolicyDecisionCore(ctx, db, id, uuidHex, pkHex)
	return decision.allow, err
}

// DeployConsumeDecision answers one v1 deploy-consume query. It shares the
// deploy-policy transaction rules and returns a grant only for a confirmed
// committed consume of an organization-owned row while organizations are
// enabled.
func DeployConsumeDecision(ctx context.Context, db *gorm.DB, id, uuidHex, pkHex string) (model.DeployConsumeAnswer, error) {
	deny := model.DeployConsumeAnswer{Version: 1}
	decision, err := deployPolicyDecisionCore(ctx, db, id, uuidHex, pkHex)
	if err != nil {
		return deny, err
	}
	answer := model.DeployConsumeAnswer{Version: 1, Allow: decision.allow}
	if !decision.allow || !decision.consumed || !decision.orgScoped ||
		decision.row.OrganizationId == 0 {
		return answer, nil
	}
	guid, err := newDeployConsumeGuid()
	if err != nil {
		return deny, fmt.Errorf("deploy policy: generate grant guid: %w", err)
	}
	receipt, err := buildDeployReceipt(guid, decision.row, decision.consumedAt)
	if err != nil {
		return deny, fmt.Errorf("deploy policy: build grant receipt: %w", err)
	}
	answer.Guid = guid
	answer.Receipt = receipt
	return answer, nil
}

// deployConsumeDecision is the internal outcome of one deploy decision shared
// by the old deploy-policy and v1 deploy-consume entry points.
type deployConsumeDecision struct {
	allow      bool
	consumed   bool
	orgScoped  bool
	row        model.DeviceDeployment
	consumedAt int64
}

func deployPolicyDecisionCore(ctx context.Context, db *gorm.DB, id, uuidHex, pkHex string) (deployConsumeDecision, error) {
	if db == nil {
		return deployConsumeDecision{}, errors.New("deploy policy: no database")
	}
	if err := validateDeployPolicyTuple(id, uuidHex, pkHex); err != nil {
		return deployConsumeDecision{}, err
	}
	require, err := requireDeploymentEnabled(db.WithContext(ctx))
	if err != nil {
		return deployConsumeDecision{}, fmt.Errorf("deploy policy: read policy: %w", err)
	}
	if !require {
		return deployConsumeDecision{allow: true}, nil
	}
	if organizationsFeatureEnabled() {
		for attempt := 0; attempt < 2; attempt++ {
			decision, retry, err := deployPolicyDecisionOrgOnce(ctx, db, id, uuidHex, pkHex)
			if err != nil {
				return deployConsumeDecision{}, fmt.Errorf("deploy policy: consume deployment: %w", err)
			}
			if !retry {
				return decision, nil
			}
		}
		return deployConsumeDecision{}, nil
	}
	decision, err := deployPolicyDecisionNonOrgOnce(ctx, db, id, uuidHex, pkHex)
	if err != nil {
		return deployConsumeDecision{}, fmt.Errorf("deploy policy: consume deployment: %w", err)
	}
	return decision, nil
}

func deployPolicyDecisionNonOrgOnce(ctx context.Context, db *gorm.DB, id, uuidHex, pkHex string) (deployConsumeDecision, error) {
	decision := deployConsumeDecision{}
	err := deployPolicyTransaction(ctx, db, func(tx *gorm.DB) error {
		now := deviceDeployNow().Unix()
		guarded := tx.Model(&model.DeviceDeployment{}).
			Where(
				"id = ? AND consumed_at = 0 AND expires_at > ? AND uuid_hex = ? AND pk_hex = ?",
				id, now, uuidHex, pkHex,
			)
		res := guarded.Updates(map[string]any{"consumed_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}
		var row model.DeviceDeployment
		if err := tx.Where("id = ?", id).First(&row).Error; err != nil {
			return err
		}
		entry := ServerAuditEntry{
			OrganizationId: featureAuditOrganization(row.OrganizationId),
			Action:         model.ServerAuditActionDeviceDeployConsume,
			ObjectId:       id,
			Result:         model.ServerAuditResultSuccess,
		}
		entry.Context.Count("token_id", int64(row.TokenId))
		if err := recordServerAudit(tx, entry); err != nil {
			return err
		}
		decision.allow = true
		decision.consumed = true
		decision.row = row
		decision.consumedAt = now
		return nil
	})
	if err != nil {
		return deployConsumeDecision{}, err
	}
	return decision, nil
}

// errDeployPolicyCandidateChanged asks for one retry with a fresh transaction
// when a concurrent deploy replaced the deployment candidate after its
// non-locking read but before the locked re-read.
var errDeployPolicyCandidateChanged = errors.New("deploy policy: deployment candidate changed")

// deployPolicyDecisionOrgOnce decides one organization-isolated consume. The
// non-locking deployment read identifies the persisted token; the token row is
// then locked before the deployment row (the shared token -> deployment lock
// order), and the deployment candidate is re-read under its row lock so a
// concurrent replacement is retried instead of consuming a mismatched row.
func deployPolicyDecisionOrgOnce(ctx context.Context, db *gorm.DB, id, uuidHex, pkHex string) (deployConsumeDecision, bool, error) {
	decision := deployConsumeDecision{}
	err := deployPolicyTransaction(ctx, db, func(tx *gorm.DB) error {
		now := deviceDeployNow().Unix()
		var candidate model.DeviceDeployment
		if err := tx.Select("row_id", "id", "token_id", "organization_id", "consumed_at", "expires_at", "uuid_hex", "pk_hex").
			Where("id = ?", id).Limit(1).Find(&candidate).Error; err != nil {
			return err
		}
		if candidate.RowId == 0 || candidate.ConsumedAt != 0 || candidate.ExpiresAt <= now ||
			candidate.UuidHex != uuidHex || candidate.PkHex != pkHex {
			return nil
		}
		token, err := validateDeployPolicyTokenBinding(tx, &candidate, now)
		if err != nil {
			if errors.Is(err, ErrDeviceTokenInvalid) || errors.Is(err, ErrDeviceTokenRevoked) ||
				errors.Is(err, ErrDeviceTokenExpired) {
				return nil
			}
			return err
		}
		var row model.DeviceDeployment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("row_id", "id", "token_id", "organization_id", "consumed_at", "expires_at", "uuid_hex", "pk_hex").
			Where("id = ?", id).Limit(1).Find(&row).Error; err != nil {
			return err
		}
		if row.RowId == 0 || row.RowId != candidate.RowId || row.TokenId != candidate.TokenId ||
			row.OrganizationId != candidate.OrganizationId || row.ConsumedAt != candidate.ConsumedAt ||
			row.ExpiresAt != candidate.ExpiresAt || row.UuidHex != candidate.UuidHex || row.PkHex != candidate.PkHex {
			return errDeployPolicyCandidateChanged
		}
		// Locks and post-lock reads can cross expiry; re-check row and token
		// expiry with the consume timestamp immediately before the guarded write.
		consumable := func(at int64) (bool, error) {
			if row.ConsumedAt != 0 || row.ExpiresAt <= at ||
				row.UuidHex != uuidHex || row.PkHex != pkHex {
				return false, nil
			}
			if token != nil {
				if err := validateDeployTokenState(token, row.OrganizationId, at, true); err != nil {
					if errors.Is(err, ErrDeviceTokenInvalid) || errors.Is(err, ErrDeviceTokenRevoked) ||
						errors.Is(err, ErrDeviceTokenExpired) {
						return false, nil
					}
					return false, err
				}
			}
			return true, nil
		}
		now = deviceDeployNow().Unix()
		ok, err := consumable(now)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		var peers []model.Peer
		if err := tx.Select("row_id", "id", "user_id", "group_id", "assignment_state").
			Where("id = ?", id).Find(&peers).Error; err != nil {
			return err
		}
		for i := range peers {
			peerOrg, err := PeerOrganizationID(tx, &peers[i])
			if err != nil {
				return err
			}
			if peerOrg > 0 && peerOrg != row.OrganizationId {
				return nil
			}
		}
		if row.OrganizationId > 0 {
			if _, err := orgMutationEntitlements(tx); err != nil {
				if errors.Is(err, ErrOrgLicenseExpired) {
					return nil
				}
				return err
			}
		}
		now = deviceDeployNow().Unix()
		ok, err = consumable(now)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		res := tx.Model(&model.DeviceDeployment{}).
			Where(
				"id = ? AND consumed_at = 0 AND expires_at > ? AND uuid_hex = ? AND pk_hex = ? AND organization_id = ? AND token_id = ?",
				id, now, uuidHex, pkHex, row.OrganizationId, row.TokenId,
			).
			Updates(map[string]any{"consumed_at": now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}
		entry := ServerAuditEntry{
			OrganizationId: featureAuditOrganization(row.OrganizationId),
			Action:         model.ServerAuditActionDeviceDeployConsume,
			ObjectId:       id,
			Result:         model.ServerAuditResultSuccess,
		}
		entry.Context.Count("token_id", int64(row.TokenId))
		if err := recordServerAudit(tx, entry); err != nil {
			return err
		}
		decision.allow = true
		decision.consumed = true
		decision.orgScoped = true
		decision.row = row
		decision.consumedAt = now
		return nil
	})
	if err != nil {
		if errors.Is(err, errDeployPolicyCandidateChanged) {
			return deployConsumeDecision{}, true, nil
		}
		return deployConsumeDecision{}, false, err
	}
	return decision, false, nil
}

// validateDeployPolicyTokenBinding locks and validates the token persisted on
// the deployment row before any deployment lock or consume write. An
// organization-owned row without a persisted token fails closed; an internal
// organization-zero row with token_id 0 keeps the legacy no-token path. The
// locked token is returned so the caller can re-check its expiry after the
// deployment lock is acquired with the current clock.
func validateDeployPolicyTokenBinding(tx *gorm.DB, row *model.DeviceDeployment, now int64) (*model.DeviceApiToken, error) {
	if row.TokenId == 0 {
		if row.OrganizationId != 0 {
			return nil, ErrDeviceTokenInvalid
		}
		return nil, nil
	}
	var token model.DeviceApiToken
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "organization_id", "revoked_at", "expires_at").
		Where("id = ?", row.TokenId).Limit(1).Find(&token).Error; err != nil {
		return nil, err
	}
	if err := validateDeployTokenState(&token, row.OrganizationId, now, true); err != nil {
		return nil, err
	}
	if token.OrganizationId > 0 {
		if err := requireDeviceDeployOrgEnabled(tx, token.OrganizationId); err != nil {
			return nil, err
		}
	}
	return &token, nil
}

// DeployPolicy is the loopback handler entry point: the same decision as
// DeployPolicyDecision, bounded by the caller's context deadline.
func (ds *DeviceDeploymentService) DeployPolicy(ctx context.Context, id, uuidHex, pkHex string) (bool, error) {
	return DeployPolicyDecision(ctx, DB, id, uuidHex, pkHex)
}

// DeployConsume is the v1 loopback handler entry point: the same decision as
// DeployConsumeDecision, bounded by the caller's context deadline.
func (ds *DeviceDeploymentService) DeployConsume(ctx context.Context, id, uuidHex, pkHex string) (model.DeployConsumeAnswer, error) {
	return DeployConsumeDecision(ctx, DB, id, uuidHex, pkHex)
}
