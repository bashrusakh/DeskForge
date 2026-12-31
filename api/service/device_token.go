package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// DeviceTokenService owns device API credentials: creation (the only time the
// plaintext secret exists), hash-only authentication, revocation and the
// administrator list. It never logs or returns a stored hash.
type DeviceTokenService struct{}

// Device token error classes. Their texts never contain a secret or hash.
var (
	// ErrDeviceTokenInvalid rejects an unknown or malformed secret.
	ErrDeviceTokenInvalid = errors.New("device token: invalid")
	// ErrDeviceTokenRevoked rejects a revoked token.
	ErrDeviceTokenRevoked = errors.New("device token: revoked")
	// ErrDeviceTokenExpired rejects a token whose expiry passed.
	ErrDeviceTokenExpired = errors.New("device token: expired")
	// ErrDeviceTokenNameInvalid rejects an empty or overlong name.
	ErrDeviceTokenNameInvalid = errors.New("device token: invalid name")
	// ErrDeviceTokenScopeInvalid rejects an empty or unknown scope set.
	ErrDeviceTokenScopeInvalid = errors.New("device token: invalid scopes")
	// ErrDeviceTokenExpiryInvalid rejects a negative expiry or one that has
	// already passed (an immediately dead token).
	ErrDeviceTokenExpiryInvalid = errors.New("device token: invalid expiry")
	// ErrDeviceTokenNotFound rejects a revocation of an unknown row.
	ErrDeviceTokenNotFound = errors.New("device token: not found")
)

// DeviceTokenLastUsedThrottle bounds how often authentication writes
// LastUsedAt: at most once per interval per token.
const DeviceTokenLastUsedThrottle = 5 * time.Minute

// deviceTokenNow is the clock seam for expiry and LastUsedAt tests.
var deviceTokenNow = time.Now

// DeviceTokenContextKey is the gin context key of the authenticated token.
const DeviceTokenContextKey = "deviceToken"

// DeviceTokenScopeContextKey is the gin context key of the authenticated
// device token's organization scope while organizations are enabled.
const DeviceTokenScopeContextKey = "deviceTokenScope"

// CurDeviceToken returns the token set by the device-token middleware.
func (ds *DeviceTokenService) CurDeviceToken(c *gin.Context) *model.DeviceApiToken {
	value, _ := c.Get(DeviceTokenContextKey)
	token, ok := value.(*model.DeviceApiToken)
	if !ok {
		return nil
	}
	return token
}

// CurDeviceTokenScope returns the organization scope attached to the request
// by DeviceTokenAuth while organizations are enabled.
func (ds *DeviceTokenService) CurDeviceTokenScope(c *gin.Context) (Scope, error) {
	value, ok := c.Get(DeviceTokenScopeContextKey)
	if !ok {
		return Scope{}, ErrOrgScopeRequired
	}
	scope, _ := value.(Scope)
	if err := scope.Validate(); err != nil {
		return Scope{}, err
	}
	return scope, nil
}

// DeviceTokenScope builds the organization scope of an authenticated device
// token principal. A flag-on token with organization 0 has no valid scope.
func DeviceTokenScope(token *model.DeviceApiToken) (Scope, error) {
	if token == nil || token.OrganizationId == 0 {
		return Scope{}, ErrOrgScopeRequired
	}
	return OrgScope(token.OrganizationId)
}

// deviceTokenOrganizationEnabled reports whether orgID exists and is enabled.
func deviceTokenOrganizationEnabled(db *gorm.DB, orgID uint) (bool, error) {
	if db == nil || orgID == 0 {
		return false, nil
	}
	var org model.Organization
	err := db.Select("id", "status").First(&org, orgID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return org.Status == model.OrganizationStatusEnabled, nil
}

// HashDeviceTokenSecret returns the stored SHA-256 hex digest of a secret.
func HashDeviceTokenSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// newDeviceTokenSecret generates a fresh secret and its stored hash. The
// secret is 32 random bytes in unpadded base64url behind the public prefix.
func newDeviceTokenSecret() (secret, hash string, err error) {
	raw := make([]byte, model.DeviceTokenSecretBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	secret = model.DeviceTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	return secret, HashDeviceTokenSecret(secret), nil
}

// Create stores one device API token and records a device_token_create audit
// entry in the same transaction. The plaintext secret is returned exactly once
// and is never stored; only its hash is persisted.
//
// Flag-off keeps the legacy org-0 behavior. Flag-on derives the organization
// from a persisted organization principal; global staff must select an
// organization through CreateInScope, so this legacy entry point rejects them.
func (ds *DeviceTokenService) Create(name string, scopes []string, expiresAt int64, operator *model.User) (*model.DeviceApiToken, string, error) {
	if organizationsFeatureEnabled() {
		if operator == nil || operator.Id == 0 {
			return nil, "", ErrOrgSelectionRequired
		}
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return nil, "", err
		}
		if scope.Global {
			return nil, "", ErrOrgSelectionRequired
		}
		return ds.CreateInScope(scope, scope.OrgId, name, scopes, expiresAt, operator)
	}
	return ds.createDeviceToken(GlobalScope(), false, 0, name, scopes, expiresAt, operator)
}

// CreateInScope creates a device API token in the selected organization while
// organizations are enabled. An organization principal always targets its own
// organization; global staff use the validated organization selected by the
// controller. Under the organization SHARE lock the expiration gate is checked
// and the row plus its audit entry commit together with the token's
// organization. Flag-off delegates to the legacy org-0 path.
func (ds *DeviceTokenService) CreateInScope(scope Scope, orgID uint, name string, scopes []string, expiresAt int64, operator *model.User) (*model.DeviceApiToken, string, error) {
	if !organizationsFeatureEnabled() {
		return ds.createDeviceToken(GlobalScope(), false, 0, name, scopes, expiresAt, operator)
	}
	if err := scope.Validate(); err != nil {
		return nil, "", err
	}
	if !scope.Global {
		orgID = scope.OrgId
	}
	if orgID == 0 {
		return nil, "", ErrOrgSelectionRequired
	}
	return ds.createDeviceToken(scope, true, orgID, name, scopes, expiresAt, operator)
}

func (ds *DeviceTokenService) createDeviceToken(scope Scope, flagOn bool, orgID uint, name string, scopes []string, expiresAt int64, operator *model.User) (*model.DeviceApiToken, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > model.DeviceTokenNameMaxBytes {
		return nil, "", ErrDeviceTokenNameInvalid
	}
	canonicalScopes, ok := model.CanonicalDeviceTokenScopes(scopes)
	if !ok {
		return nil, "", ErrDeviceTokenScopeInvalid
	}
	if expiresAt < 0 || (expiresAt > 0 && expiresAt <= deviceTokenNow().Unix()) {
		// An expiry that already passed (or is exactly now) would create an
		// immediately dead credential; reject it instead of storing it.
		return nil, "", ErrDeviceTokenExpiryInvalid
	}
	secret, hash, err := newDeviceTokenSecret()
	if err != nil {
		return nil, "", err
	}
	token := &model.DeviceApiToken{
		Name:      name,
		TokenHash: hash,
		Scopes:    canonicalScopes,
		ExpiresAt: expiresAt,
	}
	if flagOn {
		token.OrganizationId = orgID
	}
	if operator != nil {
		token.CreatedByUserId = operator.Id
	}
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		if flagOn {
			if _, err := LockOrganizationForShare(tx, orgID); err != nil {
				return err
			}
			if _, err := evaluateMutationEntitlementsTx(tx, false, false); err != nil {
				return err
			}
		}
		if err := tx.Create(token).Error; err != nil {
			return err
		}
		entry := ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceTokenCreate,
			ObjectId:       strconv.FormatUint(uint64(token.Id), 10),
			Result:         model.ServerAuditResultSuccess,
		}
		if !flagOn {
			entry.OrganizationId = 0
		}
		entry.Context.Count("scopes", int64(len(model.ParseDeviceTokenScopes(canonicalScopes))))
		if expiresAt > 0 {
			entry.Context.State("expiry", "set")
		} else {
			entry.Context.State("expiry", "none")
		}
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return token, secret, nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && deviceTokenMutationRejected(outcome.closureErr) {
		return nil, "", outcome.closureErr
	}
	entry := ServerAuditEntry{Operator: operator, Action: model.ServerAuditActionDeviceTokenCreate}
	if flagOn {
		entry.OrganizationId = orgID
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		entry, outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return nil, "", outcome.txErr
}

// Authenticate resolves a plaintext secret by its hash and returns the token
// with its scope list. A missing, malformed, revoked or expired token is a
// typed error; a database failure is returned as-is. User session tokens never
// match because only the device token table is read.
//
// LastUsedAt is refreshed at most once per DeviceTokenLastUsedThrottle; the
// conditional update makes that true across concurrent requests. A failed
// bookkeeping update does not fail authentication.
func (ds *DeviceTokenService) Authenticate(secret string) (*model.DeviceApiToken, []string, error) {
	if secret == "" || !strings.HasPrefix(secret, model.DeviceTokenPrefix) {
		return nil, nil, ErrDeviceTokenInvalid
	}
	token := &model.DeviceApiToken{}
	// Find, not First: an unknown token is an expected answer, and First's
	// ErrRecordNotFound would make the default GORM logger print the query
	// with the presented hash. Find returns no error for an empty result.
	if err := DB.Where("token_hash = ?", HashDeviceTokenSecret(secret)).Limit(1).Find(token).Error; err != nil {
		return nil, nil, err
	}
	if token.Id == 0 {
		return nil, nil, ErrDeviceTokenInvalid
	}
	now := deviceTokenNow()
	if token.RevokedAt != 0 {
		return nil, nil, ErrDeviceTokenRevoked
	}
	if token.ExpiresAt > 0 && token.ExpiresAt <= now.Unix() {
		return nil, nil, ErrDeviceTokenExpired
	}
	if organizationsFeatureEnabled() {
		active, err := deviceTokenOrganizationEnabled(DB, token.OrganizationId)
		if err != nil {
			return nil, nil, err
		}
		if !active {
			return nil, nil, ErrDeviceTokenInvalid
		}
	}
	ds.touchLastUsed(token, now)
	return token, model.ParseDeviceTokenScopes(token.Scopes), nil
}

// touchLastUsed writes LastUsedAt only when the stored value is older than the
// throttle. UpdateColumn skips the UpdatedAt timestamp: usage is bookkeeping,
// not a token mutation.
func (ds *DeviceTokenService) touchLastUsed(token *model.DeviceApiToken, now time.Time) {
	threshold := now.Add(-DeviceTokenLastUsedThrottle).Unix()
	res := DB.Model(&model.DeviceApiToken{}).
		Where("id = ? AND (last_used_at = 0 OR last_used_at <= ?)", token.Id, threshold).
		UpdateColumn("last_used_at", now.Unix())
	if res.Error == nil && res.RowsAffected > 0 {
		token.LastUsedAt = now.Unix()
	}
}

// Revoke marks one token revoked, invalidates its outstanding deployments and
// records a device_token_revoke audit entry, all in the same transaction.
// Revoking an already revoked token is an idempotent success without a second
// audit entry, but it still reconciles leftover deployment rows.
//
// The revocation is one conditional UPDATE (WHERE id = ? AND revoked_at = 0):
// of two simultaneous revokes only the one that actually changes the row writes
// the success audit, so a concurrent pair cannot audit success twice.
//
// Flag-off keeps the legacy behavior. Flag-on derives the scope of a persisted
// actor for this legacy entry point; the HTTP controller uses RevokeInScope.
func (ds *DeviceTokenService) Revoke(id uint, operator *model.User) error {
	if organizationsFeatureEnabled() {
		scope := GlobalScope()
		if operator != nil && operator.Id != 0 {
			derived, err := derivedScopeForActor(operator)
			if err != nil {
				return err
			}
			scope = derived
		}
		return ds.revokeDeviceToken(scope, true, id, operator)
	}
	return ds.revokeDeviceToken(GlobalScope(), false, id, operator)
}

// RevokeInScope revokes one token inside the caller's organization scope while
// organizations are enabled. Foreign, missing, organization-0 and disabled
// organization tokens return ErrDeviceTokenNotFound without any change. The
// organization SHARE lock is taken before the token row update so revoke
// serializes with organization disable and with the token SHARE checks of
// deploy, deploy-policy and CLI.
func (ds *DeviceTokenService) RevokeInScope(scope Scope, id uint, operator *model.User) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if !organizationsFeatureEnabled() {
		return ds.revokeDeviceToken(GlobalScope(), false, id, operator)
	}
	return ds.revokeDeviceToken(scope, true, id, operator)
}

func (ds *DeviceTokenService) revokeDeviceToken(scope Scope, flagOn bool, id uint, operator *model.User) error {
	if id == 0 {
		return ErrDeviceTokenNotFound
	}
	orgID := uint(0)
	if flagOn {
		var probe model.DeviceApiToken
		if err := DB.Select("id", "organization_id").Where("id = ?", id).Limit(1).Find(&probe).Error; err != nil {
			return err
		}
		if probe.Id == 0 {
			return ErrDeviceTokenNotFound
		}
		orgID = probe.OrganizationId
		if orgID == 0 || (!scope.Global && orgID != scope.OrgId) {
			return ErrDeviceTokenNotFound
		}
	}
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		var token model.DeviceApiToken
		if flagOn {
			if _, err := LockOrganizationForShare(tx, orgID); err != nil {
				if errors.Is(err, ErrOrganizationDisabled) || errors.Is(err, ErrOrgContextDenied) || errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrDeviceTokenNotFound
				}
				return err
			}
			tokenQuery, err := ScopeQuery(tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}), scope)
			if err != nil {
				return err
			}
			if err := tokenQuery.Where("id = ?", id).First(&token).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrDeviceTokenNotFound
				}
				return err
			}
			if token.OrganizationId != orgID {
				return ErrDeviceTokenNotFound
			}
		} else if err := tx.Where("id = ?", id).First(&token).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrDeviceTokenNotFound
			}
			return err
		}
		revokedQuery := tx.Model(&model.DeviceApiToken{}).
			Where("id = ? AND revoked_at = 0", token.Id)
		if flagOn {
			revokedQuery = revokedQuery.Where("organization_id = ?", orgID)
		}
		revoked := revokedQuery.Update("revoked_at", deviceTokenNow().Unix())
		if revoked.Error != nil {
			return revoked.Error
		}
		// A revoked token must not leave a usable deployment behind: an
		// unconsumed row would still pass the loopback deploy-policy check,
		// so a stolen token could deploy after revocation. Consumed rows are
		// already unusable and stay as history.
		if err := tx.Where("token_id = ? AND consumed_at = 0", token.Id).
			Delete(&model.DeviceDeployment{}).Error; err != nil {
			return err
		}
		if revoked.RowsAffected == 0 {
			// Another transaction revoked it first: idempotent success with
			// no second audit row.
			return nil
		}
		entry := ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceTokenRevoke,
			ObjectId:       strconv.FormatUint(uint64(token.Id), 10),
			Result:         model.ServerAuditResultSuccess,
		}
		if !flagOn {
			entry.OrganizationId = 0
		}
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && deviceTokenMutationRejected(outcome.closureErr) {
		return outcome.closureErr
	}
	entry := ServerAuditEntry{
		Operator: operator,
		Action:   model.ServerAuditActionDeviceTokenRevoke,
		ObjectId: strconv.FormatUint(uint64(id), 10),
	}
	if flagOn {
		entry.OrganizationId = orgID
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		entry, outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return outcome.txErr
}

// deviceTokenListDefaultPageSize matches the shared pagination default.
const deviceTokenListDefaultPageSize uint = 10

// deviceTokenListMaxPageSize caps an administrator list request.
const deviceTokenListMaxPageSize uint = 100

// List returns one page of tokens, newest first. The page echoes the effective
// values after the same default and cap the query applies.
func (ds *DeviceTokenService) List(page, pageSize uint) (*model.DeviceApiTokenList, error) {
	return ds.listTokens(GlobalScope(), page, pageSize)
}

// ListInScope returns one page of tokens inside scope. While organizations are
// enabled an organization scope reads only its own organization's tokens; the
// global scope keeps the legacy unfiltered page. Flag-off is the legacy page.
func (ds *DeviceTokenService) ListInScope(scope Scope, page, pageSize uint) (*model.DeviceApiTokenList, error) {
	if err := scope.Validate(); err != nil {
		return &model.DeviceApiTokenList{DeviceApiTokens: []model.DeviceApiToken{}}, err
	}
	if !organizationsFeatureEnabled() {
		scope = GlobalScope()
	}
	return ds.listTokens(scope, page, pageSize)
}

func (ds *DeviceTokenService) listTokens(scope Scope, page, pageSize uint) (*model.DeviceApiTokenList, error) {
	res := &model.DeviceApiTokenList{DeviceApiTokens: []model.DeviceApiToken{}}
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = deviceTokenListDefaultPageSize
	}
	if pageSize > deviceTokenListMaxPageSize {
		pageSize = deviceTokenListMaxPageSize
	}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx, err := ScopeQuery(DB.Model(&model.DeviceApiToken{}), scope)
	if err != nil {
		return res, err
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Order("id desc").Scopes(Paginate(page, pageSize)).Find(&res.DeviceApiTokens).Error; err != nil {
		return res, err
	}
	return res, nil
}

// deviceTokenMutationRejected reports whether err is a request rejection
// decided before any row was written. Such a request has no mutation to audit.
func deviceTokenMutationRejected(err error) bool {
	return errors.Is(err, ErrDeviceTokenNotFound) ||
		errors.Is(err, ErrDeviceTokenNameInvalid) ||
		errors.Is(err, ErrDeviceTokenScopeInvalid) ||
		errors.Is(err, ErrDeviceTokenExpiryInvalid) ||
		errors.Is(err, ErrOrgSelectionRequired) ||
		errors.Is(err, ErrOrgSelectionInvalid) ||
		errors.Is(err, ErrOrgContextDenied) ||
		errors.Is(err, ErrOrganizationDisabled) ||
		errors.Is(err, ErrScopeInvalid) ||
		IsEntitlementError(err)
}
