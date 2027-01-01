package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

var (
	// ErrOrgContextDenied covers missing/invalid principal or organization
	// state. Callers use one indistinguishable denial response.
	ErrOrgContextDenied = errors.New("organization context denied")
	// ErrOrgPermissionDenied rejects an organization operation whose persisted
	// actor role lacks the required permission, whose target role holds
	// privileges the actor does not cover, or whose role assignment is not
	// allowed. Callers map it to the same 403 NoAccess envelope.
	ErrOrgPermissionDenied = errors.New("organization permission denied")
	// ErrOrgSelectionRequired means a global administrator did not select an
	// organization; there is no all-organizations filter mode.
	ErrOrgSelectionRequired = errors.New("organization selection required")
	// ErrOrgSelectionInvalid means the selected organization id is malformed
	// or does not exist.
	ErrOrgSelectionInvalid = errors.New("organization selection invalid")
	// ErrOrganizationDisabled rejects a disabled organization's surfaces.
	ErrOrganizationDisabled = errors.New("organization is disabled")
)

// OrgContext is the resolved organization context of one authenticated
// request. It is derived from the persisted principal on every request.
type OrgContext struct {
	User            *model.User
	Organization    *model.Organization
	Scope           Scope
	OrgRole         string
	GlobalAdmin     bool
	SelectedByAdmin bool
}

func effectiveUserRole(u *model.User) model.Role {
	if u == nil || !u.Role.Valid() {
		return model.RoleSelfService
	}
	return u.Role
}

func isGlobalStaffRole(role model.Role) bool {
	switch role {
	case model.RoleAdmin, model.RoleOperator, model.RoleAuditor:
		return true
	default:
		return false
	}
}

func validOrganizationRole(role string) bool {
	return model.ValidOrganizationRole(role)
}

func organizationStatusName(status int) string {
	if status == model.OrganizationStatusEnabled {
		return "enabled"
	}
	return "disabled"
}

func parseSelectedOrgID(raw string) (uint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, ErrOrgSelectionRequired
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, ErrOrgSelectionInvalid
		}
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || value == 0 || value > uint64(^uint(0)) {
		return 0, ErrOrgSelectionInvalid
	}
	return uint(value), nil
}

func loadEnabledOrganization(db *gorm.DB, id uint) (*model.Organization, error) {
	if db == nil || id == 0 {
		return nil, ErrOrgContextDenied
	}
	var org model.Organization
	if err := db.First(&org, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOrgContextDenied
		}
		return nil, fmt.Errorf("load organization: %w", err)
	}
	if org.Status != model.OrganizationStatusEnabled {
		return nil, ErrOrgContextDenied
	}
	return &org, nil
}

// ResolveTenantCreateOrganization resolves the target organization of a
// tenant-owned object created without an owner (device group, device API
// token). An organization principal always creates inside its own persisted
// organization and any query value is ignored. Global staff must select an
// existing enabled organization through the validated org_id query parameter;
// missing, malformed, unknown or disabled selections are rejected.
func ResolveTenantCreateOrganization(db *gorm.DB, scope Scope, rawOrgID string, provided bool) (uint, error) {
	if err := scope.Validate(); err != nil {
		return 0, err
	}
	if !scope.Global {
		return scope.OrgId, nil
	}
	if !provided || strings.TrimSpace(rawOrgID) == "" {
		return 0, ErrOrgSelectionRequired
	}
	orgID, err := parseSelectedOrgID(rawOrgID)
	if err != nil {
		return 0, err
	}
	org, err := loadEnabledOrganization(db, orgID)
	if err != nil {
		if errors.Is(err, ErrOrgContextDenied) {
			return 0, ErrOrgSelectionInvalid
		}
		return 0, err
	}
	return org.Id, nil
}

// ResolveOrgContext resolves the organization context for an authenticated
// actor. The user row is reloaded from the database so role, status,
// organization membership and organization status changes apply on the next
// request. Only a global administrator may select an organization, and only
// through the validated selectedOrgIDQuery value; an org principal's own
// organization always comes from the persisted user row and the query value
// is ignored.
func ResolveOrgContext(db *gorm.DB, actorUserID uint, selectedOrgIDQuery string, selectedProvided bool) (*OrgContext, error) {
	if db == nil || actorUserID == 0 {
		return nil, ErrOrgContextDenied
	}
	var user model.User
	if err := db.First(&user, actorUserID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOrgContextDenied
		}
		return nil, fmt.Errorf("load organization actor: %w", err)
	}
	if user.Status != model.COMMON_STATUS_ENABLE {
		return nil, ErrOrgContextDenied
	}
	role := effectiveUserRole(&user)
	switch role {
	case model.RoleAdmin:
		if !selectedProvided || strings.TrimSpace(selectedOrgIDQuery) == "" {
			return nil, ErrOrgSelectionRequired
		}
		orgID, err := parseSelectedOrgID(selectedOrgIDQuery)
		if err != nil {
			return nil, err
		}
		org, err := loadEnabledOrganization(db, orgID)
		if err != nil {
			if errors.Is(err, ErrOrgContextDenied) {
				return nil, ErrOrgSelectionInvalid
			}
			return nil, err
		}
		return &OrgContext{
			User:            &user,
			Organization:    org,
			Scope:           Scope{OrgId: org.Id},
			GlobalAdmin:     true,
			SelectedByAdmin: true,
		}, nil
	case model.RoleOperator, model.RoleAuditor:
		return nil, ErrOrgContextDenied
	case model.RoleSelfService:
		if user.OrganizationId == 0 || !validOrganizationRole(user.OrgRole) {
			return nil, ErrOrgContextDenied
		}
		org, err := loadEnabledOrganization(db, user.OrganizationId)
		if err != nil {
			return nil, err
		}
		return &OrgContext{
			User:         &user,
			Organization: org,
			Scope:        Scope{OrgId: org.Id},
			OrgRole:      user.OrgRole,
		}, nil
	default:
		return nil, ErrOrgContextDenied
	}
}

// Principal is the persisted identity and data scope of one authenticated
// actor. It is resolved from the database on the current request; request
// fields never alter Scope, Role or OrgRole. Global staff have GlobalScope;
// a valid self-service account has the scope of its own enabled organization.
type Principal struct {
	User         *model.User
	Role         model.Role
	Scope        Scope
	GlobalStaff  bool
	OrgRole      string
	Organization *model.Organization
}

// IsGlobalStaff reports whether the principal has a global staff role.
func (p *Principal) IsGlobalStaff() bool {
	return p != nil && p.GlobalStaff
}

// IsOrgAdmin reports whether the principal is the administrator of its own
// organization (never a global staff role).
func (p *Principal) IsOrgAdmin() bool {
	return p != nil && !p.GlobalStaff && p.Role == model.RoleSelfService && p.OrgRole == model.OrgRoleAdmin
}

// ResolvePrincipal resolves the persisted actor row into its principal scope.
// Unknown roles, disabled accounts, unscoped or invalid organization accounts
// and disabled/missing organizations fail closed.
func ResolvePrincipal(db *gorm.DB, actorUserID uint) (*Principal, error) {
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
	if !user.Role.Valid() {
		return nil, ErrOrgContextDenied
	}
	if isGlobalStaffRole(user.Role) {
		return &Principal{
			User:        &user,
			Role:        user.Role,
			Scope:       GlobalScope(),
			GlobalStaff: true,
			OrgRole:     user.OrgRole,
		}, nil
	}
	if user.Role != model.RoleSelfService || user.OrganizationId == 0 || !validOrganizationRole(user.OrgRole) {
		return nil, ErrOrgScopeRequired
	}
	org, err := loadEnabledOrganization(db, user.OrganizationId)
	if err != nil {
		return nil, err
	}
	scope, err := OrgScope(org.Id)
	if err != nil {
		return nil, err
	}
	return &Principal{
		User:         &user,
		Role:         user.Role,
		Scope:        scope,
		OrgRole:      user.OrgRole,
		Organization: org,
	}, nil
}

// ResolvePrincipalScope derives the data scope of an authenticated principal
// from the persisted account row. Global staff have the global scope; a valid
// org account has its own organization scope; unscoped or invalid org
// accounts fail closed with an error.
func ResolvePrincipalScope(db *gorm.DB, actorUserID uint) (Scope, error) {
	principal, err := ResolvePrincipal(db, actorUserID)
	if err != nil {
		return Scope{}, err
	}
	return principal.Scope, nil
}

// requireOrgActorPermissionTx verifies an organization-scoped write actor
// after the caller holds the organization lock. It reloads the persisted row
// so a queued role or status change is observed, allows a global administrator,
// and otherwise requires an enabled self-service member of orgID whose
// organization role grants permission. Every denial uses one bounded sentinel.
func requireOrgActorPermissionTx(tx *gorm.DB, actor *model.User, orgID uint, permission model.OrgPermission) error {
	if tx == nil || actor == nil || actor.Id == 0 || orgID == 0 {
		return ErrOrgPermissionDenied
	}
	var stored model.User
	if err := tx.Select("id", "role", "organization_id", "org_role", "status").
		First(&stored, actor.Id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrOrgPermissionDenied
		}
		return err
	}
	if stored.Status != model.COMMON_STATUS_ENABLE {
		return ErrOrgPermissionDenied
	}
	if stored.Role == model.RoleAdmin {
		return nil
	}
	if stored.Role != model.RoleSelfService || stored.OrganizationId != orgID ||
		!model.ValidOrganizationRole(stored.OrgRole) {
		return ErrOrgPermissionDenied
	}
	if !model.HasOrgPermission(stored.OrgRole, permission) {
		return ErrOrgPermissionDenied
	}
	return nil
}

func organizationsFeatureEnabled() bool {
	if Config != nil && Config.App.OrganizationsEnabled {
		return true
	}
	return global.Config.App.OrganizationsEnabled
}

// OrganizationsFeatureEnabled reports whether the organization feature flag is
// effective for the running service configuration.
func OrganizationsFeatureEnabled() bool {
	return organizationsFeatureEnabled()
}

// organizationDisabledForUser reports whether a non-global account belongs to
// a disabled or missing organization. It is gated by the organization feature
// flag so default installations keep their existing authentication behavior.
func organizationDisabledForUser(db *gorm.DB, u *model.User) (bool, error) {
	if !organizationsFeatureEnabled() {
		return false, nil
	}
	if db == nil || u == nil {
		return false, nil
	}
	if isGlobalStaffRole(effectiveUserRole(u)) || u.OrganizationId == 0 {
		return false, nil
	}
	var org model.Organization
	if err := db.First(&org, u.OrganizationId).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return true, nil
		}
		return false, err
	}
	return org.Status != model.OrganizationStatusEnabled, nil
}

// AuditOrganizationSelection records a global administrator's validated
// organization selection. It writes one bounded server-observed entry with no
// names or request fields; a log failure never changes the read response.
func AuditOrganizationSelection(ctx *OrgContext) {
	if ctx == nil || !ctx.SelectedByAdmin || ctx.Organization == nil {
		return
	}
	var audit ServerAuditContext
	audit.State("scope", "admin_selected")
	entry := ServerAuditEntry{
		OrganizationId: ctx.Organization.Id,
		Operator:       ctx.User,
		Action:         model.ServerAuditActionOrganizationSelect,
		ObjectId:       strconv.FormatUint(uint64(ctx.Organization.Id), 10),
		Result:         model.ServerAuditResultSuccess,
		Context:        audit,
	}
	if err := recordServerAudit(DB, entry); err != nil && Logger != nil {
		Logger.Warn("organization selection audit failed", "error", err)
	}
}
