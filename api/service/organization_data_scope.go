package service

import (
	"errors"
	"fmt"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// ScopeContextKey is the gin context key storing the persisted-principal scope
// resolved once by the organization scope middleware.
const ScopeContextKey = "organizationScope"

// ScopedPrincipalContextKey is the gin context key storing the persisted
// principal resolved once by the organization scope middleware.
const ScopedPrincipalContextKey = "organizationScopedPrincipal"

// ScopedPrincipal pairs a reloaded active account with its derived scope.
type ScopedPrincipal struct {
	User  *model.User
	Scope Scope
}

// StoreRequestScope saves a validated scope for the current request.
func StoreRequestScope(c *gin.Context, scope Scope) {
	if c == nil || !scope.Valid() {
		return
	}
	c.Set(ScopeContextKey, scope)
}

func validScopedPrincipal(principal *ScopedPrincipal) bool {
	return principal != nil && principal.User != nil && principal.User.Id != 0 && principal.Scope.Valid()
}

// StoreRequestPrincipal saves a validated persisted principal and its scope
// for the current request so handlers reuse middleware resolution.
func StoreRequestPrincipal(c *gin.Context, principal *ScopedPrincipal) {
	if c == nil || !validScopedPrincipal(principal) {
		return
	}
	StoreRequestScope(c, principal.Scope)
	c.Set(ScopedPrincipalContextKey, principal)
}

// ResolveScopedPrincipal reloads an account and derives its data scope with the
// same fail-closed rules as ResolvePrincipalScope while also returning the
// persisted account row.
func ResolveScopedPrincipal(db *gorm.DB, actorUserID uint) (*ScopedPrincipal, error) {
	if db == nil || actorUserID == 0 {
		return nil, ErrOrgScopeRequired
	}
	var user model.User
	if err := db.First(&user, actorUserID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOrgContextDenied
		}
		return nil, fmt.Errorf("load scope principal: %w", err)
	}
	if user.Status != model.COMMON_STATUS_ENABLE {
		return nil, ErrOrgContextDenied
	}
	role := effectiveUserRole(&user)
	if isGlobalStaffRole(role) {
		return &ScopedPrincipal{User: &user, Scope: GlobalScope()}, nil
	}
	if user.OrganizationId == 0 || !validOrganizationRole(user.OrgRole) {
		return nil, ErrOrgScopeRequired
	}
	org, err := loadEnabledOrganization(db, user.OrganizationId)
	if err != nil {
		return nil, err
	}
	return &ScopedPrincipal{
		User:  &user,
		Scope: Scope{OrgId: org.Id},
	}, nil
}

// IsOrgScopeDenial reports whether err is an expected principal or scope
// denial rather than a database or availability failure. Callers map expected
// denials to their bounded denial response and propagate other errors as 5xx.
func IsOrgScopeDenial(err error) bool {
	return errors.Is(err, ErrOrgContextDenied) ||
		errors.Is(err, ErrOrgScopeRequired) ||
		errors.Is(err, ErrScopeInvalid) ||
		errors.Is(err, ErrOrganizationDisabled) ||
		errors.Is(err, gorm.ErrRecordNotFound)
}

// RequestScopedPrincipal resolves the scope for a controller request. A valid
// principal stored by middleware is reused without another database query
// after checking it matches the actor and any stored scope. Direct controller
// tests without middleware fall back to resolving the persisted principal and
// cross-checking the stored scope.
func RequestScopedPrincipal(c *gin.Context, actor *model.User) (*ScopedPrincipal, error) {
	if actor == nil || actor.Id == 0 {
		return nil, ErrOrgContextDenied
	}
	if c != nil {
		if stored, ok := c.Get(ScopedPrincipalContextKey); ok {
			principal, ok := stored.(*ScopedPrincipal)
			if !ok || !validScopedPrincipal(principal) || principal.User.Id != actor.Id {
				return nil, ErrScopeInvalid
			}
			if storedScope, ok := c.Get(ScopeContextKey); ok {
				scope, ok := storedScope.(Scope)
				if !ok || !scope.Valid() {
					return nil, ErrScopeInvalid
				}
				if scope.Global != principal.Scope.Global || scope.OrgId != principal.Scope.OrgId {
					return nil, ErrScopeInvalid
				}
			}
			return principal, nil
		}
	}
	principal, err := ResolveScopedPrincipal(DB, actor.Id)
	if err != nil {
		return nil, err
	}
	if c != nil {
		if stored, ok := c.Get(ScopeContextKey); ok {
			scope, ok := stored.(Scope)
			if !ok || !scope.Valid() {
				return nil, ErrScopeInvalid
			}
			if scope.Global != principal.Scope.Global || scope.OrgId != principal.Scope.OrgId {
				return nil, ErrScopeInvalid
			}
		}
	}
	return principal, nil
}

// RequestScope returns the resolved scope only.
func RequestScope(c *gin.Context, actor *model.User) (Scope, error) {
	principal, err := RequestScopedPrincipal(c, actor)
	if err != nil {
		return Scope{}, err
	}
	return principal.Scope, nil
}

// RequireEnabledOrganizationForScope validates scope structure and, for an
// organization scope, requires an existing enabled organization. Global scope
// returns a nil organization.
func RequireEnabledOrganizationForScope(db *gorm.DB, scope Scope) (*model.Organization, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database is nil", ErrScopeInvalid)
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return nil, nil
	}
	return loadEnabledOrganization(scopeSubqueryDB(db), scope.OrgId)
}

func scopeSubqueryDB(db *gorm.DB) *gorm.DB {
	return db.Session(&gorm.Session{NewDB: true})
}

func orgMemberIDSubquery(db *gorm.DB, orgID uint) *gorm.DB {
	return orgMemberQuery(scopeSubqueryDB(db).Model(&model.User{}).Select("id"), orgID)
}

func orgGroupIDSubquery(db *gorm.DB, orgID uint) *gorm.DB {
	return scopeSubqueryDB(db).Model(&model.Group{}).Select("id").
		Where("organization_id = ?", orgID)
}

func orgDeviceGroupIDSubquery(db *gorm.DB, orgID uint) *gorm.DB {
	return scopeSubqueryDB(db).Model(&model.DeviceGroup{}).Select("id").
		Where("organization_id = ?", orgID)
}

// ScopedUserOwnedQuery applies the derived organization filter for a table
// whose rows are owned through user_id. table is a trusted internal table name.
func ScopedUserOwnedQuery(db *gorm.DB, scope Scope, table string) (*gorm.DB, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database is nil", ErrScopeInvalid)
	}
	if table == "" {
		return nil, fmt.Errorf("%w: table name is required", ErrScopeInvalid)
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return db, nil
	}
	if _, err := loadEnabledOrganization(scopeSubqueryDB(db), scope.OrgId); err != nil {
		return nil, err
	}
	return db.Where(table+".user_id IN (?)", orgMemberIDSubquery(db, scope.OrgId)), nil
}

// ActiveOrgMember loads one enabled, non-global organization member.
func ActiveOrgMember(db *gorm.DB, orgID, userID uint) (*model.User, error) {
	if db == nil || orgID == 0 || userID == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var user model.User
	err := orgMemberQuery(scopeSubqueryDB(db).Model(&model.User{}), orgID).
		Where("id = ? AND status = ?", userID, model.COMMON_STATUS_ENABLE).
		First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func orgMemberUser(db *gorm.DB, orgID, userID uint) (*model.User, error) {
	if db == nil || orgID == 0 || userID == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var user model.User
	err := orgMemberQuery(scopeSubqueryDB(db).Model(&model.User{}), orgID).
		Where("id = ?", userID).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func groupOrganizationID(db *gorm.DB, groupID uint) (uint, error) {
	if db == nil || groupID == 0 {
		return 0, nil
	}
	var group model.Group
	err := scopeSubqueryDB(db).Select("id", "organization_id").First(&group, groupID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return group.OrganizationId, nil
}

// deviceGroupOrganization returns the device group's organization and whether
// the row exists, so callers can distinguish organization zero from a missing
// group.
func deviceGroupOrganization(db *gorm.DB, deviceGroupID uint) (uint, bool, error) {
	if db == nil || deviceGroupID == 0 {
		return 0, false, nil
	}
	var group model.DeviceGroup
	err := scopeSubqueryDB(db).Select("id", "organization_id").First(&group, deviceGroupID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return group.OrganizationId, true, nil
}

func deviceGroupOrganizationID(db *gorm.DB, deviceGroupID uint) (uint, error) {
	orgID, _, err := deviceGroupOrganization(db, deviceGroupID)
	return orgID, err
}

// orgMembershipOrgID returns the validated organization of a non-global
// organization member, 0 for global staff or incomplete membership. Disabled
// or missing organizations yield 0.
func orgMembershipOrgID(db *gorm.DB, user *model.User) (uint, error) {
	if user == nil || isGlobalStaffRole(effectiveUserRole(user)) {
		return 0, nil
	}
	if user.OrganizationId == 0 || !validOrganizationRole(user.OrgRole) {
		return 0, nil
	}
	_, err := loadEnabledOrganization(scopeSubqueryDB(db), user.OrganizationId)
	if err != nil {
		if errors.Is(err, ErrOrgContextDenied) {
			return 0, nil
		}
		return 0, err
	}
	return user.OrganizationId, nil
}

// orgMemberInOrg reports whether user is a valid non-global member of orgID.
func orgMemberInOrg(user *model.User, orgID uint) bool {
	if user == nil || orgID == 0 || user.OrganizationId != orgID {
		return false
	}
	if isGlobalStaffRole(effectiveUserRole(user)) {
		return false
	}
	return validOrganizationRole(user.OrgRole)
}

// PeerAttributionExpr returns the alias-aware derived device attribution SQL:
// a verified non-global owner's organization wins, otherwise the device
// group's organization, otherwise 0. Unverified owners and global staff never
// grant an organization attribution.
func PeerAttributionExpr(peerAlias, ownerAlias, deviceGroupAlias string) string {
	return fmt.Sprintf(
		"CASE WHEN %s.user_id > 0 AND %s.assignment_state = ? AND %s.id IS NOT NULL "+
			"THEN CASE WHEN %s.role NOT IN (?, ?, ?) THEN %s.organization_id ELSE 0 END "+
			"ELSE COALESCE(%s.organization_id, 0) END",
		peerAlias, peerAlias, ownerAlias, ownerAlias, ownerAlias, deviceGroupAlias,
	)
}

// PeerAttributionArgs returns the arguments for PeerAttributionExpr. The
// trailing orgID is only needed when the expression is compared with an
// organization, which is the case for every current caller.
func PeerAttributionArgs(orgID uint) []any {
	return []any{
		model.PeerAssignmentStateVerified,
		model.RoleAdmin, model.RoleOperator, model.RoleAuditor,
		orgID,
	}
}

// PeerScopeQuery applies the derived organization predicate to a peers query.
// Global scope is a no-op; invalid or org-zero scope is rejected before any
// query executes. Joined user and device group aliases are table-qualified so
// existing PeerCatalogScope predicates remain unambiguous.
func PeerScopeQuery(db *gorm.DB, scope Scope) (*gorm.DB, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database is nil", ErrScopeInvalid)
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return db, nil
	}
	if _, err := loadEnabledOrganization(scopeSubqueryDB(db), scope.OrgId); err != nil {
		return nil, err
	}
	expr := PeerAttributionExpr("peers", "peer_scope_owner", "peer_scope_dg")
	tx := db.
		Joins("LEFT JOIN users AS peer_scope_owner ON peer_scope_owner.id = peers.user_id").
		Joins("LEFT JOIN device_groups AS peer_scope_dg ON peer_scope_dg.id = peers.group_id").
		Where(expr+" = ?", PeerAttributionArgs(scope.OrgId)...)
	return tx, nil
}

// PeerOrganizationID derives one peer row's organization from the same rule as
// PeerAttributionExpr. It returns 0 for server-level or unowned rows.
func PeerOrganizationID(db *gorm.DB, peer *model.Peer) (uint, error) {
	if db == nil || peer == nil {
		return 0, nil
	}
	if peer.UserId > 0 && peer.AssignmentState == model.PeerAssignmentStateVerified {
		var owner model.User
		err := scopeSubqueryDB(db).Select("id", "role", "organization_id").
			First(&owner, peer.UserId).Error
		if err == nil {
			if isGlobalStaffRole(effectiveUserRole(&owner)) {
				return 0, nil
			}
			return owner.OrganizationId, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		}
	}
	return deviceGroupOrganizationID(db, peer.GroupId)
}

// featureAuditOrganization returns orgID only while organization isolation is
// enabled so flag-off audit rows keep their historical zero organization.
func featureAuditOrganization(orgID uint) uint {
	if !organizationsFeatureEnabled() {
		return 0
	}
	return orgID
}
