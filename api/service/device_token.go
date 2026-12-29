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

// CurDeviceToken returns the token set by the device-token middleware.
func (ds *DeviceTokenService) CurDeviceToken(c *gin.Context) *model.DeviceApiToken {
	value, _ := c.Get(DeviceTokenContextKey)
	token, ok := value.(*model.DeviceApiToken)
	if !ok {
		return nil
	}
	return token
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

// normalizeDeviceTokenCreateInput trims and validates the name, scopes and
// expiry shared by every creation path.
func normalizeDeviceTokenCreateInput(name string, scopes []string, expiresAt int64) (string, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > model.DeviceTokenNameMaxBytes {
		return "", "", ErrDeviceTokenNameInvalid
	}
	canonicalScopes, ok := model.CanonicalDeviceTokenScopes(scopes)
	if !ok {
		return "", "", ErrDeviceTokenScopeInvalid
	}
	if expiresAt < 0 || (expiresAt > 0 && expiresAt <= deviceTokenNow().Unix()) {
		// An expiry that already passed (or is exactly now) would create an
		// immediately dead credential; reject it instead of storing it.
		return "", "", ErrDeviceTokenExpiryInvalid
	}
	return name, canonicalScopes, nil
}

// lockEnabledOrganizationForTokenCreation locks and validates one enabled
// organization for organization-bound token insertion.
func lockEnabledOrganizationForTokenCreation(tx *gorm.DB, orgID uint) (*model.Organization, error) {
	if tx == nil || orgID == 0 {
		return nil, ErrOrgContextDenied
	}
	var org model.Organization
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&org, orgID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrOrgContextDenied
	}
	if err != nil {
		return nil, err
	}
	if org.Status != model.OrganizationStatusEnabled {
		return nil, ErrOrgContextDenied
	}
	return &org, nil
}

// lockDeviceTokenOperator locks the persisted operator row inside the token
// write transaction and returns the locked snapshot used for validation,
// CreatedByUserId and audit attribution.
func lockDeviceTokenOperator(tx *gorm.DB, operatorID uint) (*model.User, error) {
	if tx == nil || operatorID == 0 {
		return nil, ErrOrgContextDenied
	}
	var operator model.User
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "username", "role", "status", "organization_id", "org_role").
		First(&operator, operatorID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrOrgContextDenied
	}
	if err != nil {
		return nil, err
	}
	return &operator, nil
}

// persistedDeviceTokenGlobalOperator reports whether a locked persisted account
// may create server-scoped tokens: an enabled global administrator or operator.
// Auditors are read-only and organization accounts are not global staff.
func persistedDeviceTokenGlobalOperator(operator *model.User) bool {
	return operator != nil && operator.Status == model.COMMON_STATUS_ENABLE &&
		(operator.Role == model.RoleAdmin || operator.Role == model.RoleOperator)
}

// persistedDeviceTokenOrgOperator reports whether a locked persisted account
// may create tokens for orgID: a global administrator (matching OrgGuard
// selected-organization behavior) or an enabled organization administrator of
// that same enabled organization. Global operators, auditors, foreign-org and
// organization member accounts are rejected.
func persistedDeviceTokenOrgOperator(operator *model.User, orgID uint) bool {
	if operator == nil || operator.Status != model.COMMON_STATUS_ENABLE || orgID == 0 {
		return false
	}
	switch operator.Role {
	case model.RoleAdmin:
		return true
	case model.RoleSelfService:
		return operator.OrganizationId == orgID && operator.OrgRole == model.OrgRoleAdmin
	default:
		return false
	}
}

// bindDeviceTokenCreate locks and validates the persisted operator for the
// legacy Create path. Global staff create organization-zero tokens; a
// non-global organization administrator creates a token bound to its enabled
// organization after locking that organization row first.
func bindDeviceTokenCreate(tx *gorm.DB, operatorID uint) (uint, *model.User, error) {
	if tx == nil || operatorID == 0 {
		return 0, nil, ErrOrgContextDenied
	}
	var candidate model.User
	err := tx.Select("id", "role", "organization_id").First(&candidate, operatorID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil, ErrOrgContextDenied
	}
	if err != nil {
		return 0, nil, err
	}
	if isGlobalStaffRole(candidate.Role) {
		locked, err := lockDeviceTokenOperator(tx, operatorID)
		if err != nil {
			return 0, nil, err
		}
		if !persistedDeviceTokenGlobalOperator(locked) {
			return 0, nil, ErrOrgContextDenied
		}
		return 0, locked, nil
	}
	if candidate.OrganizationId == 0 {
		locked, err := lockDeviceTokenOperator(tx, operatorID)
		if err != nil {
			return 0, nil, err
		}
		if persistedDeviceTokenGlobalOperator(locked) {
			return 0, locked, nil
		}
		return 0, nil, ErrOrgContextDenied
	}
	org, err := lockEnabledOrganizationForTokenCreation(tx, candidate.OrganizationId)
	if err != nil {
		return 0, nil, err
	}
	locked, err := lockDeviceTokenOperator(tx, operatorID)
	if err != nil {
		return 0, nil, err
	}
	if org.Status != model.OrganizationStatusEnabled ||
		locked.Status != model.COMMON_STATUS_ENABLE ||
		locked.Role != model.RoleSelfService ||
		locked.OrgRole != model.OrgRoleAdmin ||
		locked.OrganizationId != org.Id {
		return 0, nil, ErrOrgContextDenied
	}
	return org.Id, locked, nil
}

// bindDeviceTokenCreateForScope locks and validates the target organization
// (for an organization scope) and persisted operator. Organization-bound
// creation locks the organization row before the operator row, then revalidates
// both locked rows before any token row is written.
func bindDeviceTokenCreateForScope(tx *gorm.DB, scope Scope, operatorID uint) (uint, *model.User, error) {
	if tx == nil || operatorID == 0 {
		return 0, nil, ErrOrgContextDenied
	}
	if scope.Global {
		locked, err := lockDeviceTokenOperator(tx, operatorID)
		if err != nil {
			return 0, nil, err
		}
		if !persistedDeviceTokenGlobalOperator(locked) {
			return 0, nil, ErrOrgContextDenied
		}
		return 0, locked, nil
	}
	org, err := lockEnabledOrganizationForTokenCreation(tx, scope.OrgId)
	if err != nil {
		return 0, nil, err
	}
	locked, err := lockDeviceTokenOperator(tx, operatorID)
	if err != nil {
		return 0, nil, err
	}
	if org.Status != model.OrganizationStatusEnabled ||
		!persistedDeviceTokenOrgOperator(locked, scope.OrgId) {
		return 0, nil, ErrOrgContextDenied
	}
	return org.Id, locked, nil
}

// deviceTokenBinder validates and resolves one token's organization binding and
// persisted operator attribution inside the token write transaction.
type deviceTokenBinder func(tx *gorm.DB) (uint, *model.User, error)

// storeDeviceToken inserts one token bound to the organization returned by
// bind and audits the creation in the same transaction. Expected binding
// rejections write no token row and no creation audit; flag-off callers bind
// organization 0 without extra queries so their behavior is unchanged.
func (ds *DeviceTokenService) storeDeviceToken(name, canonicalScopes string, expiresAt int64, bind deviceTokenBinder) (*model.DeviceApiToken, string, error) {
	secret, hash, err := newDeviceTokenSecret()
	if err != nil {
		return nil, "", err
	}
	var token *model.DeviceApiToken
	var auditOrgID uint
	var resolvedOperator *model.User
	writeAttempted := false
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		organizationID, boundOperator, err := bind(tx)
		if err != nil {
			return err
		}
		resolvedOperator = boundOperator
		auditOrgID = featureAuditOrganization(organizationID)
		token = &model.DeviceApiToken{
			OrganizationId: organizationID,
			Name:           name,
			TokenHash:      hash,
			Scopes:         canonicalScopes,
			ExpiresAt:      expiresAt,
		}
		if resolvedOperator != nil {
			token.CreatedByUserId = resolvedOperator.Id
		}
		writeAttempted = true
		if err := tx.Create(token).Error; err != nil {
			return err
		}
		entry := ServerAuditEntry{
			OrganizationId: auditOrgID,
			Operator:       resolvedOperator,
			Action:         model.ServerAuditActionDeviceTokenCreate,
			ObjectId:       strconv.FormatUint(uint64(token.Id), 10),
			Result:         model.ServerAuditResultSuccess,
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
	if !writeAttempted {
		if outcome.closureRan {
			return nil, "", outcome.closureErr
		}
		return nil, "", outcome.txErr
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && deviceTokenMutationRejected(outcome.closureErr) {
		return nil, "", outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: auditOrgID,
			Operator:       resolvedOperator,
			Action:         model.ServerAuditActionDeviceTokenCreate,
		},
		outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return nil, "", outcome.txErr
}

// Create stores one device API token and records a device_token_create audit
// entry in the same transaction. The plaintext secret is returned exactly once
// and is never stored; only its hash is persisted.
//
// With the organization feature enabled, the persisted enabled operator is
// validated and locked inside the write transaction and its locked snapshot is
// used for CreatedByUserId and audit attribution. Enabled global administrators
// and operators create server-scoped tokens (organization 0); an enabled
// non-global organization administrator creates a token bound to its enabled
// organization after the organization row is locked. Flag-off behavior is
// unchanged.
func (ds *DeviceTokenService) Create(name string, scopes []string, expiresAt int64, operator *model.User) (*model.DeviceApiToken, string, error) {
	name, canonicalScopes, err := normalizeDeviceTokenCreateInput(name, scopes, expiresAt)
	if err != nil {
		return nil, "", err
	}
	bind := func(tx *gorm.DB) (uint, *model.User, error) {
		if !organizationsFeatureEnabled() {
			return 0, operator, nil
		}
		if operator == nil || operator.Id == 0 {
			return 0, nil, ErrOrgContextDenied
		}
		return bindDeviceTokenCreate(tx, operator.Id)
	}
	return ds.storeDeviceToken(name, canonicalScopes, expiresAt, bind)
}

// CreateForScope stores a device API token explicitly scoped to scope. A global
// scope creates a server-scoped token (organization 0); an organization scope
// requires an existing enabled organization, locked inside the write
// transaction, and binds the token to it. With the flag on, every creation path
// validates and locks the persisted operator inside the write transaction and
// uses its locked snapshot for CreatedByUserId and audit attribution. No HTTP
// route exposes this yet; it is the service-level path for an org-scoped
// administrator surface.
func (ds *DeviceTokenService) CreateForScope(scope Scope, name string, scopes []string, expiresAt int64, operator *model.User) (*model.DeviceApiToken, string, error) {
	if err := scope.Validate(); err != nil {
		return nil, "", err
	}
	name, canonicalScopes, err := normalizeDeviceTokenCreateInput(name, scopes, expiresAt)
	if err != nil {
		return nil, "", err
	}
	bind := func(tx *gorm.DB) (uint, *model.User, error) {
		if !organizationsFeatureEnabled() {
			if scope.Global {
				return 0, operator, nil
			}
			org, err := lockEnabledOrganizationForTokenCreation(tx, scope.OrgId)
			if err != nil {
				return 0, nil, err
			}
			return org.Id, operator, nil
		}
		if operator == nil || operator.Id == 0 {
			return 0, nil, ErrOrgContextDenied
		}
		return bindDeviceTokenCreateForScope(tx, scope, operator.Id)
	}
	return ds.storeDeviceToken(name, canonicalScopes, expiresAt, bind)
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
	if organizationsFeatureEnabled() && token.OrganizationId > 0 {
		if _, err := loadEnabledOrganization(scopeSubqueryDB(DB), token.OrganizationId); err != nil {
			if errors.Is(err, ErrOrgContextDenied) {
				return nil, nil, ErrDeviceTokenInvalid
			}
			return nil, nil, err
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
func (ds *DeviceTokenService) Revoke(id uint, operator *model.User) error {
	return ds.revokeInScope(nil, id, operator)
}

// RevokeInScope revokes one token inside scope. A global scope delegates to
// Revoke; an organization scope requires an enabled organization and treats a
// foreign token id as not found. The idempotent update and deployment cleanup
// semantics are unchanged.
func (ds *DeviceTokenService) RevokeInScope(scope Scope, id uint, operator *model.User) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if scope.Global {
		return ds.Revoke(id, operator)
	}
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return err
	}
	return ds.revokeInScope(&scope, id, operator)
}

func (ds *DeviceTokenService) revokeInScope(scope *Scope, id uint, operator *model.User) error {
	if id == 0 {
		return ErrDeviceTokenNotFound
	}
	var auditOrgID uint
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		var token model.DeviceApiToken
		query := tx.Where("id = ?", id)
		if scope != nil && !scope.Global {
			query = query.Where("organization_id = ?", scope.OrgId)
		}
		if err := query.First(&token).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrDeviceTokenNotFound
			}
			return err
		}
		auditOrgID = featureAuditOrganization(token.OrganizationId)
		revoked := tx.Model(&model.DeviceApiToken{}).
			Where("id = ? AND revoked_at = 0", token.Id).
			Update("revoked_at", deviceTokenNow().Unix())
		if revoked.Error != nil {
			return revoked.Error
		}
		// A revoked token must not leave a usable deployment behind: an
		// unconsumed row would still pass the loopback deploy-consume check
		// (or the legacy deploy-policy check), so a stolen token could deploy
		// after revocation. Consumed rows are already unusable and stay as
		// history.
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
			OrganizationId: auditOrgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceTokenRevoke,
			ObjectId:       strconv.FormatUint(uint64(token.Id), 10),
			Result:         model.ServerAuditResultSuccess,
		}
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && deviceTokenMutationRejected(outcome.closureErr) {
		return outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: auditOrgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceTokenRevoke,
			ObjectId:       strconv.FormatUint(uint64(id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), false,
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
	return ds.listInScope(nil, page, pageSize)
}

// ListInScope returns one page of tokens inside scope. A global scope delegates
// to List; an organization scope requires an enabled organization and lists
// only its own tokens. The safe redaction projection is unchanged.
func (ds *DeviceTokenService) ListInScope(scope Scope, page, pageSize uint) (*model.DeviceApiTokenList, error) {
	if err := scope.Validate(); err != nil {
		return &model.DeviceApiTokenList{DeviceApiTokens: []model.DeviceApiToken{}}, err
	}
	if scope.Global {
		return ds.List(page, pageSize)
	}
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return &model.DeviceApiTokenList{DeviceApiTokens: []model.DeviceApiToken{}}, err
	}
	return ds.listInScope(&scope, page, pageSize)
}

func (ds *DeviceTokenService) listInScope(scope *Scope, page, pageSize uint) (*model.DeviceApiTokenList, error) {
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
	tx := DB.Model(&model.DeviceApiToken{})
	if scope != nil && !scope.Global {
		tx = tx.Where("organization_id = ?", scope.OrgId)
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
		errors.Is(err, ErrDeviceTokenExpiryInvalid)
}
