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
	return role == model.OrgRoleAdmin || role == model.OrgRoleMember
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

// ResolvePrincipalScope derives the data scope of an authenticated principal
// from the persisted account row. Global staff have the global scope; a valid
// org account has its own organization scope; unscoped or invalid org
// accounts fail closed with an error.
func ResolvePrincipalScope(db *gorm.DB, actorUserID uint) (Scope, error) {
	if db == nil || actorUserID == 0 {
		return Scope{}, ErrOrgScopeRequired
	}
	var user model.User
	if err := db.First(&user, actorUserID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Scope{}, ErrOrgContextDenied
		}
		return Scope{}, fmt.Errorf("load scope principal: %w", err)
	}
	if user.Status != model.COMMON_STATUS_ENABLE {
		return Scope{}, ErrOrgContextDenied
	}
	role := effectiveUserRole(&user)
	if isGlobalStaffRole(role) {
		return GlobalScope(), nil
	}
	if user.OrganizationId == 0 || !validOrganizationRole(user.OrgRole) {
		return Scope{}, ErrOrgScopeRequired
	}
	org, err := loadEnabledOrganization(db, user.OrganizationId)
	if err != nil {
		return Scope{}, err
	}
	return Scope{OrgId: org.Id}, nil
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
