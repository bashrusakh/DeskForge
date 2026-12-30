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
// performs through the loopback deploy-policy command.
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
	// DeviceDeployResultServerError means the answer could not be decided: a
	// transport failure talking to HBBS or a database failure.
	DeviceDeployResultServerError DeviceDeployResult = "SERVER_ERROR"
)

// DeviceDeployTTL bounds how long an unconsumed deployment stays usable.
// Expiry is not a permission lifetime: the record is consumed once by a
// successful registration check, and a consumed or expired record is replaced
// by the next deployment of the same peer id.
const DeviceDeployTTL = 24 * time.Hour

// deviceDeployNow is the clock seam for deployment expiry and consumption.
var deviceDeployNow = time.Now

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
// The deployment never creates or changes an HBBS registration. Every answer
// is recorded as a device_deploy server audit entry carrying the token id and
// the result code, never the UUID, public key or secret.
func (ds *DeviceDeploymentService) Deploy(id, uuid, pk string, token *model.DeviceApiToken, lookup PeerClaimLookup) DeviceDeployResult {
	flagOn := organizationsFeatureEnabled()
	tokenId := uint(0)
	tokenOrg := uint(0)
	if token != nil {
		tokenId = token.Id
		if flagOn {
			tokenOrg = token.OrganizationId
		}
	}
	audit := func(objectId string, result DeviceDeployResult) {
		recordServerAuditBestEffort(deviceDeployAuditEntry(tokenOrg, tokenId, objectId, result))
	}
	normalizedUuid, pkHex, err := NormalizeDeviceDeployTuple(id, uuid, pk)
	if err != nil {
		audit("", DeviceDeployResultInvalidInput)
		return DeviceDeployResultInvalidInput
	}
	if flagOn && (token == nil || tokenOrg == 0) {
		audit(id, DeviceDeployResultServerError)
		return DeviceDeployResultServerError
	}
	if lookup == nil || DB == nil {
		audit(id, DeviceDeployResultServerError)
		return DeviceDeployResultServerError
	}
	registration, lookupErr := lookup.GetRegistrationById(id)
	switch {
	case lookupErr == nil:
		if registration == nil {
			audit(id, DeviceDeployResultServerError)
			return DeviceDeployResultServerError
		}
		registrationUuid, normalizeErr := normalizePeerUuid(registration.Uuid)
		if normalizeErr != nil || registrationUuid != normalizedUuid ||
			!strings.EqualFold(registration.Pk, pkHex) {
			audit(id, DeviceDeployResultIDTaken)
			return DeviceDeployResultIDTaken
		}
		if flagOn {
			allowed, err := deployRegistrationAllowedInOrganization(DB, registration.Guid, tokenOrg)
			if err != nil {
				audit(id, DeviceDeployResultServerError)
				return DeviceDeployResultServerError
			}
			if !allowed {
				audit(id, DeviceDeployResultIDTaken)
				return DeviceDeployResultIDTaken
			}
		}
		audit(id, DeviceDeployResultOK)
		return DeviceDeployResultOK
	case errors.Is(lookupErr, ErrPeerNotFound):
		// Not registered yet: the deployment row is what HBBS will check at
		// registration time.
	default:
		audit(id, DeviceDeployResultServerError)
		return DeviceDeployResultServerError
	}

	require, err := requireDeploymentEnabled(DB)
	if err != nil {
		audit(id, DeviceDeployResultServerError)
		return DeviceDeployResultServerError
	}
	if !require {
		audit(id, DeviceDeployResultNotEnabled)
		return DeviceDeployResultNotEnabled
	}
	if flagOn {
		return upsertDeviceDeploymentForOrg(id, normalizedUuid, pkHex, tokenId, tokenOrg, true)
	}
	return upsertDeviceDeployment(id, normalizedUuid, pkHex, tokenId)
}

// deployRegistrationAllowedInOrganization reports whether a matching existing
// HBBS registration may answer OK for a token of orgID. A projection row owned
// by another organization (positive organization id) rejects the answer;
// absent and unassigned rows are allowed and are never bound by this read.
func deployRegistrationAllowedInOrganization(db *gorm.DB, guid string, orgID uint) (bool, error) {
	var organizations []uint
	if err := db.Model(&model.Peer{}).
		Where("guid = ?", guid).
		Pluck("organization_id", &organizations).Error; err != nil {
		return false, err
	}
	for _, ownerOrg := range organizations {
		if ownerOrg > 0 && ownerOrg != orgID {
			return false, nil
		}
	}
	return true, nil
}

// loadDeviceDeployment returns the one deployment row for the peer id, or nil
// when it does not exist yet. The peer id is the unique external identity; the
// surrogate RowId is never used for lookup.
func loadDeviceDeployment(tx *gorm.DB, id string, lock bool) (*model.DeviceDeployment, error) {
	var row model.DeviceDeployment
	query := tx
	if lock {
		query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
	}
	err := query.Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// decideDeviceDeployment answers one deploy request against the stored row:
// the same live tuple is an idempotent OK, a different live tuple is ID_TAKEN,
// and a consumed or expired row is replaced with the new tuple.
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
func decideDeviceDeployment(tx *gorm.DB, row *model.DeviceDeployment, id, uuidHex, pkHex string, tokenId uint, now, expiresAt int64, orgID uint, flagOn bool) (DeviceDeployResult, error) {
	for attempt := 0; ; attempt++ {
		if flagOn && (orgID == 0 || row.OrganizationId != orgID) {
			return DeviceDeployResultIDTaken, nil
		}
		if row.ConsumedAt == 0 && row.ExpiresAt > now {
			if row.UuidHex == uuidHex && row.PkHex == pkHex {
				return DeviceDeployResultOK, nil
			}
			return DeviceDeployResultIDTaken, nil
		}
		replaceQuery := tx.Model(&model.DeviceDeployment{}).
			Where("row_id = ? AND consumed_at = ? AND expires_at = ?", row.RowId, row.ConsumedAt, row.ExpiresAt)
		if flagOn {
			replaceQuery = replaceQuery.Where("organization_id = ?", orgID)
		}
		res := replaceQuery.Updates(map[string]any{
			"uuid_hex":    uuidHex,
			"pk_hex":      pkHex,
			"token_id":    tokenId,
			"expires_at":  expiresAt,
			"consumed_at": 0,
		})
		if res.Error != nil {
			return DeviceDeployResultServerError, res.Error
		}
		if res.RowsAffected == 1 {
			return DeviceDeployResultOK, nil
		}
		next, err := loadDeviceDeployment(tx, id, flagOn)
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

// requireDeployTokenActive re-checks the presenting token inside the deploy
// transaction, before any deployment row is written. The token was
// authenticated before the request, but a revoke can commit between that
// answer and this write, and a retry runs in a fresh transaction after it:
// without this check the retry could recreate the row the revoke deleted and
// answer OK for a revoked token. The check is repeated by every attempt
// because each attempt is a new transaction. tokenId 0 means no token row was
// presented (internal callers), so there is no credential to check.
func requireDeployTokenActive(tx *gorm.DB, tokenId uint, now int64, flagOn bool, orgID uint) error {
	if tokenId == 0 {
		if flagOn {
			return ErrDeviceTokenInvalid
		}
		return nil
	}
	var token model.DeviceApiToken
	// Find, not First: a token revoked and removed before this attempt is an
	// expected answer, not a query error to log.
	query := tx.Select("id", "organization_id", "revoked_at", "expires_at")
	if flagOn {
		query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthShare})
	}
	if err := query.Where("id = ?", tokenId).Limit(1).Find(&token).Error; err != nil {
		return err
	}
	switch {
	case token.Id == 0:
		return ErrDeviceTokenInvalid
	case token.RevokedAt != 0:
		return ErrDeviceTokenRevoked
	case token.ExpiresAt > 0 && token.ExpiresAt <= now:
		return ErrDeviceTokenExpired
	}
	if flagOn {
		if orgID == 0 || token.OrganizationId != orgID {
			return ErrDeviceTokenInvalid
		}
		enabled, err := deviceTokenOrganizationEnabled(tx, orgID)
		if err != nil {
			return err
		}
		if !enabled {
			return ErrOrganizationDisabled
		}
	}
	return nil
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
	return upsertDeviceDeploymentForOrg(id, uuidHex, pkHex, tokenId, 0, organizationsFeatureEnabled())
}

func upsertDeviceDeploymentForOrg(id, uuidHex, pkHex string, tokenId, orgID uint, flagOn bool) DeviceDeployResult {
	for attempt := 0; ; attempt++ {
		result, outcome := auditedDeviceDeploymentUpsert(id, uuidHex, pkHex, tokenId, orgID, flagOn)
		switch {
		case errors.Is(outcome.closureErr, errDeviceDeployRace) && attempt == 0:
			continue
		case outcome.txErr == nil:
			return result
		}
		recordServerAuditBestEffort(serverAuditFailedEntry(
			deviceDeployAuditEntry(orgID, tokenId, id, DeviceDeployResultServerError),
			outcome, serverAuditFailureReason(outcome.closureErr), false,
		))
		return DeviceDeployResultServerError
	}
}

// auditedDeviceDeploymentUpsert is one attempt of upsertDeviceDeployment; the
// returned answer is meaningful only when the outcome carries no error.
func auditedDeviceDeploymentUpsert(id, uuidHex, pkHex string, tokenId, orgID uint, flagOn bool) (DeviceDeployResult, serverAuditTxResult) {
	result := DeviceDeployResultServerError
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		now := deviceDeployNow().Unix()
		if flagOn {
			if _, err := LockOrganizationForShare(tx, orgID); err != nil {
				return err
			}
		}
		if err := requireDeployTokenActive(tx, tokenId, now, flagOn, orgID); err != nil {
			return err
		}
		expiresAt := now + int64(DeviceDeployTTL/time.Second)
		row, err := loadDeviceDeployment(tx, id, flagOn)
		if err != nil {
			return err
		}
		if row == nil {
			deployment := &model.DeviceDeployment{
				Id: id, UuidHex: uuidHex, PkHex: pkHex, TokenId: tokenId, ExpiresAt: expiresAt,
			}
			if flagOn {
				deployment.OrganizationId = orgID
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(deployment).Error; err != nil {
				return err
			}
			row, err = loadDeviceDeployment(tx, id, flagOn)
			if err != nil {
				return err
			}
			if row == nil {
				return errDeviceDeployRace
			}
		}
		result, err = decideDeviceDeployment(tx, row, id, uuidHex, pkHex, tokenId, now, expiresAt, orgID, flagOn)
		if err != nil {
			return err
		}
		return recordServerAudit(tx, deviceDeployAuditEntry(orgID, tokenId, id, result))
	})
	return result, outcome
}

// deviceDeployAuditEntry builds the bounded audit entry of one deploy answer:
// the organization of the deploying token, the token id and the result code,
// never the UUID, public key or secret.
func deviceDeployAuditEntry(orgID, tokenId uint, id string, result DeviceDeployResult) ServerAuditEntry {
	entry := ServerAuditEntry{
		OrganizationId: orgID,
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
// The guarded update is the concurrency control: concurrent queries for one
// record serialize on the row and exactly one observes consumed_at = 0.
func DeployPolicyDecision(ctx context.Context, db *gorm.DB, id, uuidHex, pkHex string) (bool, error) {
	if db == nil {
		return false, errors.New("deploy policy: no database")
	}
	if err := validateDeployPolicyTuple(id, uuidHex, pkHex); err != nil {
		return false, err
	}
	require, err := requireDeploymentEnabled(db.WithContext(ctx))
	if err != nil {
		return false, fmt.Errorf("deploy policy: read policy: %w", err)
	}
	if !require {
		return true, nil
	}
	if organizationsFeatureEnabled() {
		return deployPolicyDecisionWithOrganizations(ctx, db, id, uuidHex, pkHex)
	}
	allow := false
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := deviceDeployNow().Unix()
		res := tx.Model(&model.DeviceDeployment{}).
			Where(
				"id = ? AND consumed_at = 0 AND expires_at > ? AND uuid_hex = ? AND pk_hex = ?",
				id, now, uuidHex, pkHex,
			).
			Updates(map[string]any{"consumed_at": now})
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
			Action:   model.ServerAuditActionDeviceDeployConsume,
			ObjectId: id,
			Result:   model.ServerAuditResultSuccess,
		}
		entry.Context.Count("token_id", int64(row.TokenId))
		if err := recordServerAudit(tx, entry); err != nil {
			return err
		}
		allow = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("deploy policy: consume deployment: %w", err)
	}
	return allow, nil
}

// deployPolicyDecisionWithOrganizations is the flag-on required-deployment
// decision. The deployment row's organization and token are determined first,
// then the short transaction acquires org SHARE -> token SHARE -> deployment
// guarded UPDATE. The organization must be enabled and the announcing token
// must be active and belong to the same organization; only one guarded update
// that changed exactly one row allows and writes the consume audit in the same
// transaction. Invalid, revoked, expired, organization-0 or mismatching states
// deny without a write; database failures are errors so HBBS fails closed.
func deployPolicyDecisionWithOrganizations(ctx context.Context, db *gorm.DB, id, uuidHex, pkHex string) (bool, error) {
	var probe model.DeviceDeployment
	if err := db.WithContext(ctx).Select("row_id", "id", "organization_id", "token_id").
		Where("id = ?", id).Limit(1).Find(&probe).Error; err != nil {
		return false, fmt.Errorf("deploy policy: load deployment: %w", err)
	}
	if probe.RowId == 0 || probe.OrganizationId == 0 {
		return false, nil
	}
	orgID := probe.OrganizationId
	allow := false
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := LockOrganizationForShare(tx, orgID); err != nil {
			if errors.Is(err, ErrOrganizationDisabled) || errors.Is(err, ErrOrgContextDenied) || errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		var token model.DeviceApiToken
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthShare}).
			Select("id", "organization_id", "revoked_at", "expires_at").
			Where("id = ?", probe.TokenId).Limit(1).Find(&token).Error; err != nil {
			return err
		}
		now := deviceDeployNow().Unix()
		switch {
		case token.Id == 0,
			token.RevokedAt != 0,
			token.ExpiresAt > 0 && token.ExpiresAt <= now,
			token.OrganizationId == 0 || token.OrganizationId != orgID:
			return nil
		}
		res := tx.Model(&model.DeviceDeployment{}).
			Where(
				"id = ? AND consumed_at = 0 AND expires_at > ? AND uuid_hex = ? AND pk_hex = ? "+
					"AND organization_id > 0 AND organization_id = ? AND token_id = ?",
				id, now, uuidHex, pkHex, orgID, probe.TokenId,
			).
			Updates(map[string]any{"consumed_at": now})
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
			OrganizationId: orgID,
			Action:         model.ServerAuditActionDeviceDeployConsume,
			ObjectId:       id,
			Result:         model.ServerAuditResultSuccess,
		}
		entry.Context.Count("token_id", int64(row.TokenId))
		if err := recordServerAudit(tx, entry); err != nil {
			return err
		}
		allow = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("deploy policy: consume deployment: %w", err)
	}
	return allow, nil
}

// DeployPolicy is the loopback handler entry point: the same decision as
// DeployPolicyDecision, bounded by the caller's context deadline.
func (ds *DeviceDeploymentService) DeployPolicy(ctx context.Context, id, uuidHex, pkHex string) (bool, error) {
	return DeployPolicyDecision(ctx, DB, id, uuidHex, pkHex)
}
