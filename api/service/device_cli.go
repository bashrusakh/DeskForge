package service

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// Device CLI assignment error classes. Their texts never contain a device id,
// UUID, account name or group name.
var (
	// ErrDeviceCliUserNotFound rejects a user_name that names no account.
	ErrDeviceCliUserNotFound = errors.New("device cli: user not found")
	// ErrDeviceCliGroupNotFound rejects a device_group_name that names no
	// device group.
	ErrDeviceCliGroupNotFound = errors.New("device cli: device group not found")
	// ErrDeviceCliGroupAmbiguous rejects a device_group_name carried by more
	// than one group: assigning either would be a silent guess.
	ErrDeviceCliGroupAmbiguous = errors.New("device cli: device group name is ambiguous")
	// ErrDeviceCliNotMatched rejects a claim whose projection row is no
	// longer a matched HBBS registration.
	ErrDeviceCliNotMatched = errors.New("device cli: device registration is not matched")
	// errDeviceCliOrgDenied is an internal denial class for a missing,
	// revoked, expired or disabled token, or a failed final owner/group org
	// consistency check.
	errDeviceCliOrgDenied = errors.New("device cli: organization denied")
	// errDeviceCliPeerNotFound is an internal denial class for a peer outside
	// the presenting token organization, or an unowned peer without a valid
	// deployment receipt. It renders like a missing projection row.
	errDeviceCliPeerNotFound = errors.New("device cli: peer not found")
	// errDeviceCliQuotaStateChanged fails closed if the locked peer scope
	// becomes allowed after the quota precheck was skipped.
	errDeviceCliQuotaStateChanged = errors.New("device cli: quota state changed")
)

// deviceCliAfterTargetUserLockTestHook runs after the CLI transaction has
// locked a target user row and before it locks the peer row. Tests use it to
// schedule concurrent deletion; production leaves it nil.
var deviceCliAfterTargetUserLockTestHook func()

// Device CLI field bounds, in bytes. Name fields match the conventional
// varchar(255) identifier bound; note matches the peers.note column.
const (
	DeviceCliNameMaxBytes = 255
	DeviceCliNoteMaxBytes = 512
	// deviceCliMaxReportedUnsupported bounds the unsupported-parameter lines
	// of one answer; the remaining count is reported instead of every name.
	deviceCliMaxReportedUnsupported = 24
)

// Device CLI per-field answer tokens. They are fixed words, never request
// values.
const (
	deviceCliAssigned     = "assigned"
	deviceCliApplied      = "applied"
	deviceCliCleared      = "cleared"
	deviceCliUnchanged    = "unchanged"
	deviceCliNotSupported = "not supported"
	deviceCliAborted      = "aborted"
	deviceCliUnknown      = "unknown"
)

// Device CLI audit result classes stored in the audit context.
const (
	deviceCliResultApplied      = "applied"
	deviceCliResultNoop         = "noop"
	deviceCliResultNotSupported = "not_supported"
	deviceCliResultRejected     = "rejected"
	deviceCliResultFailed       = "failed"
	deviceCliResultUnknown      = "unknown"
)

// Device CLI rejection cause classes stored in the audit context. They are
// fixed tokens, never error text or a request value.
const (
	deviceCliCauseInvalid              = "invalid"
	deviceCliCauseRegistrationNotFound = "registration_not_found"
	deviceCliCauseRowMissing           = "row_missing"
	deviceCliCauseUuidMismatch         = "uuid_mismatch"
	deviceCliCauseUnavailable          = "unavailable"
	deviceCliCauseStore                = "store"
	deviceCliCauseQuota                = "quota"
	deviceCliCauseOrgDenied            = "org_denied"
	deviceCliCauseLicenseExpired       = "license_expired"
	deviceCliCauseUnknown              = "unknown"
)

// DeviceCliAssignment is one validated /api/devices/cli request: the claimed
// device identity, the supported assignment fields (nil means omitted, an
// explicit empty string clears), and the requested parameters this server does
// not implement.
type DeviceCliAssignment struct {
	Id   string
	Uuid string
	// UserName sets (non-empty) or unassigns (empty) the owner.
	UserName *string
	// DeviceGroupName sets (non-empty) or clears (empty) the device group.
	DeviceGroupName *string
	// DeviceName is the administrator display name (peers.alias).
	DeviceName *string
	// Note is the administrator note.
	Note *string
	// DeviceUsername is the inventory username.
	DeviceUsername *string
	// StrategyName is accepted from the stock client but not implemented.
	StrategyName *string
	// Unsupported is every further requested parameter name.
	Unsupported []string
}

// DeviceCliResult is the bounded plain-text answer of one assignment. The
// stock client prints it verbatim.
type DeviceCliResult struct {
	Lines []string
}

// Text renders one line per field, newline-terminated. An empty result is an
// empty string.
func (r DeviceCliResult) Text() string {
	if len(r.Lines) == 0 {
		return ""
	}
	return strings.Join(r.Lines, "\n") + "\n"
}

// deviceCliField is one supported request field in response order.
type deviceCliField struct {
	name  string
	value *string
}

// supportedFields returns the supported fields in the fixed answer order.
func (a DeviceCliAssignment) supportedFields() []deviceCliField {
	return []deviceCliField{
		{"user_name", a.UserName},
		{"device_group_name", a.DeviceGroupName},
		{"device_name", a.DeviceName},
		{"note", a.Note},
		{"device_username", a.DeviceUsername},
	}
}

// deviceCliHasControl reports whether value contains a C0 control byte or DEL.
func deviceCliHasControl(value string) bool {
	for i := 0; i < len(value); i++ {
		if b := value[i]; b < 0x20 || b == 0x7f {
			return true
		}
	}
	return false
}

// deviceCliSafeParameterName reports whether key can be echoed as a parameter
// name: a short token of ASCII letters, digits, underscore, dash or dot. An
// arbitrary JSON key is never echoed raw (it could inject response lines).
func deviceCliSafeParameterName(key string) bool {
	if key == "" || len(key) > 64 {
		return false
	}
	for i := 0; i < len(key); i++ {
		b := key[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
			b == '_' || b == '-' || b == '.' {
			continue
		}
		return false
	}
	return true
}

// sanitizedUnsupportedNames returns every requested-but-unimplemented
// parameter name, sorted and deduplicated. Unsafe key names are reported as a
// generic token instead of being echoed.
func (a DeviceCliAssignment) sanitizedUnsupportedNames() []string {
	names := make([]string, 0, 1+len(a.Unsupported))
	if a.StrategyName != nil {
		names = append(names, "strategy_name")
	}
	for _, key := range a.Unsupported {
		if deviceCliSafeParameterName(key) {
			names = append(names, key)
		} else {
			names = append(names, "invalid_parameter")
		}
	}
	sort.Strings(names)
	unique := names[:0]
	for _, name := range names {
		if len(unique) > 0 && unique[len(unique)-1] == name {
			continue
		}
		unique = append(unique, name)
	}
	return unique
}

// unsupportedNames returns the bounded answer names: the sanitized list plus a
// remainder marker when it is truncated.
func (a DeviceCliAssignment) unsupportedNames() []string {
	unique := a.sanitizedUnsupportedNames()
	if len(unique) > deviceCliMaxReportedUnsupported {
		extra := len(unique) - deviceCliMaxReportedUnsupported
		unique = append(unique[:deviceCliMaxReportedUnsupported], fmt.Sprintf("... (%d more parameters)", extra))
	}
	return unique
}

// validationLines returns the identity error lines (id/uuid) and one line per
// requested supported field that failed a value rule, keyed by field name so
// the normal line builder can still mark every other requested field aborted.
// Unsupported parameters are not validated: they are never applied, so their
// only answer is "not supported". Values are never echoed; only the field name
// and the failed rule are.
func (a DeviceCliAssignment) validationLines() ([]string, map[string]string) {
	var errorLines []string
	fieldLines := make(map[string]string, len(a.supportedFields()))
	if a.Id == "" {
		errorLines = append(errorLines, "id: required")
	}
	if a.Uuid == "" {
		errorLines = append(errorLines, "uuid: required")
	}
	for _, field := range []struct {
		name  string
		value string
		max   int
	}{
		{"id", a.Id, DeviceCliNameMaxBytes},
		{"uuid", a.Uuid, DeviceCliNameMaxBytes},
	} {
		if field.value == "" {
			continue
		}
		if len(field.value) > field.max {
			errorLines = append(errorLines, fmt.Sprintf("%s: exceeds %d bytes", field.name, field.max))
			continue
		}
		if deviceCliHasControl(field.value) {
			errorLines = append(errorLines, field.name+": contains a control character")
		}
	}
	for _, field := range []struct {
		name  string
		value *string
		max   int
	}{
		{"user_name", a.UserName, DeviceCliNameMaxBytes},
		{"device_group_name", a.DeviceGroupName, DeviceCliNameMaxBytes},
		{"device_name", a.DeviceName, DeviceCliNameMaxBytes},
		{"note", a.Note, DeviceCliNoteMaxBytes},
		{"device_username", a.DeviceUsername, DeviceCliNameMaxBytes},
	} {
		if field.value == nil {
			continue
		}
		if len(*field.value) > field.max {
			fieldLines[field.name] = fmt.Sprintf("%s: exceeds %d bytes", field.name, field.max)
			continue
		}
		if deviceCliHasControl(*field.value) {
			fieldLines[field.name] = field.name + ": contains a control character"
		}
	}
	return errorLines, fieldLines
}

// responseLines assembles the bounded answer: explicit error lines first, then
// one line per requested supported field (its status, or aborted when the
// request failed before it was applied), then one line per unsupported
// parameter. With no line at all the request had nothing to do.
func (a DeviceCliAssignment) responseLines(errorLines []string, fieldLines map[string]string, aborted bool) []string {
	lines := make([]string, 0, len(errorLines)+len(a.supportedFields())+len(a.Unsupported))
	lines = append(lines, errorLines...)
	for _, field := range a.supportedFields() {
		if field.value == nil {
			continue
		}
		if line, ok := fieldLines[field.name]; ok {
			lines = append(lines, line)
			continue
		}
		if aborted {
			lines = append(lines, field.name+": "+deviceCliAborted)
		}
	}
	for _, name := range a.unsupportedNames() {
		lines = append(lines, name+": "+deviceCliNotSupported)
	}
	if len(lines) == 0 {
		lines = append(lines, "result: nothing to do")
	}
	return lines
}

// AssignDeviceCli handles one stock-client CLI assignment for an authenticated
// device API token. It resolves the claimed registration, then applies the
// supported fields in one audited database transaction.
//
// Exact rules:
//
//   - The claim must resolve to a matched HBBS registration without creating a
//     projection row. A missing registration, projection row or UUID mismatch
//     answers a plain-text error and writes nothing.
//   - user_name is an exact account lookup: a non-empty value sets user_id and
//     assignment_state verified, an explicitly empty value unassigns
//     (user_id 0, state none). device_group_name is an exact device-group
//     lookup: a non-empty value sets group_id, an empty value clears it.
//     device_name, note and device_username write alias, note and username.
//   - An unknown user or group, an ambiguous group name or a database failure
//     aborts the whole transaction: no field is applied. Identity, UUID, GUID,
//     match state, HBBS projection and presence columns are never written.
//   - strategy_name and every address_book_*/unknown parameter are reported as
//     not supported, never as applied.
//   - One device_cli audit entry carries the token id, result class, the
//     names of applied fields and the names of unsupported parameters only; a
//     request rejected before any write carries a bounded cause class. It
//     shares the assignment transaction, so a failed audit write changes
//     nothing; a rolled-back request is recorded by a post-rollback best-effort
//     entry.
func (ps *PeerService) AssignDeviceCli(a DeviceCliAssignment, tokenId uint) DeviceCliResult {
	auditOrg := deviceCliAuditOrganization(tokenId)
	if errorLines, fieldLines := a.validationLines(); len(errorLines) > 0 || len(fieldLines) > 0 {
		recordDeviceCliRejectedAuditForOrg(tokenId, auditOrg, a, deviceCliCauseInvalid)
		return DeviceCliResult{Lines: a.responseLines(errorLines, fieldLines, true)}
	}
	claim, err := ps.FindClaim(a.Id, a.Uuid)
	if err != nil {
		recordDeviceCliRejectedAuditForOrg(tokenId, auditOrg, a, deviceCliRejectionCause(err))
		errorLine := "device: assignment failed"
		switch {
		case errors.Is(err, ErrPeerClaimRegistrationNotFound):
			errorLine = "id: registration not found"
		case errors.Is(err, ErrPeerClaimIdentityMismatch):
			errorLine = "uuid: does not match the registration"
		case errors.Is(err, ErrPeerClaimInvalid):
			errorLine = "device: invalid id or uuid"
		case errors.Is(err, ErrPeerClaimUnavailable):
			errorLine = "device: registration lookup unavailable"
		case errors.Is(err, ErrPeerClaimStore):
			errorLine = "device: database unavailable"
		case errors.Is(err, ErrPeerClaimRowMissing):
			errorLine = "device: registration not found"
		}
		return DeviceCliResult{Lines: a.responseLines([]string{errorLine}, nil, true)}
	}
	return assignResolvedDeviceCli(a, tokenId, claim, ps.claimLookup())
}

// deviceCliRejectionCause classifies a request rejected before any write for
// the audit context. It returns a fixed token, never the error text.
func deviceCliRejectionCause(err error) string {
	switch {
	case errors.Is(err, ErrPeerClaimInvalid):
		return deviceCliCauseInvalid
	case errors.Is(err, ErrPeerClaimRegistrationNotFound):
		return deviceCliCauseRegistrationNotFound
	case errors.Is(err, ErrPeerClaimRowMissing):
		// Flag-off keeps the legacy row_missing cause; with the flag on, a
		// missing projection row is a uniform organization-boundary denial.
		if organizationsFeatureEnabled() {
			return deviceCliCauseRegistrationNotFound
		}
		return deviceCliCauseRowMissing
	case errors.Is(err, ErrPeerClaimIdentityMismatch):
		return deviceCliCauseUuidMismatch
	case errors.Is(err, ErrPeerClaimUnavailable):
		return deviceCliCauseUnavailable
	case errors.Is(err, ErrPeerClaimStore):
		return deviceCliCauseStore
	default:
		return deviceCliCauseUnknown
	}
}

// appendDeviceCliUnsupportedAudit records the requested-but-unimplemented
// parameter names, never their values. The names are already sanitized and
// sorted; one bounded remainder count covers the rest.
func appendDeviceCliUnsupportedAudit(ctx *ServerAuditContext, a DeviceCliAssignment) {
	names := a.sanitizedUnsupportedNames()
	reported := names
	if len(reported) > deviceCliMaxReportedUnsupported {
		reported = reported[:deviceCliMaxReportedUnsupported]
	}
	for _, name := range reported {
		ctx.State("unsupported", name)
	}
	if extra := len(names) - len(reported); extra > 0 {
		ctx.Count("unsupported_extra", int64(extra))
	}
}

// recordDeviceCliRejectedAuditForOrg records a request rejected before any peer
// write with the requested id, a bounded cause class and no peer GUID.
func recordDeviceCliRejectedAuditForOrg(tokenId, orgID uint, a DeviceCliAssignment, cause string) {
	entry := ServerAuditEntry{
		OrganizationId: featureAuditOrganization(orgID),
		Action:         model.ServerAuditActionDeviceCli,
		ObjectId:       a.Id,
		Result:         model.ServerAuditResultFailure,
	}
	entry.Context.Count("token_id", int64(tokenId))
	entry.Context.State("cli_result", deviceCliResultRejected)
	entry.Context.State("cause", cause)
	appendDeviceCliUnsupportedAudit(&entry.Context, a)
	recordServerAuditBestEffort(entry)
}

// deviceCliAuditEntry builds the bounded audit entry of one CLI assignment: the
// token id, the result class, applied field names and unsupported parameter
// names only, never a value.
func deviceCliAuditEntry(a DeviceCliAssignment, tokenId, orgID uint, peer *model.Peer, result string, applied []string) ServerAuditEntry {
	entry := ServerAuditEntry{
		OrganizationId: featureAuditOrganization(orgID),
		Action:         model.ServerAuditActionDeviceCli,
		Result:         model.ServerAuditResultSuccess,
	}
	if peer != nil {
		entry.ObjectGuid = peer.Guid
		entry.ObjectId = peer.Id
	}
	entry.Context.Count("token_id", int64(tokenId))
	entry.Context.State("cli_result", result)
	for _, name := range applied {
		entry.Context.State("applied", name)
	}
	appendDeviceCliUnsupportedAudit(&entry.Context, a)
	return entry
}

// deviceCliAuditOrganization resolves the token organization for audit
// attribution without failing the request. Flag-off installs always report 0.
func deviceCliAuditOrganization(tokenId uint) uint {
	if !organizationsFeatureEnabled() || tokenId == 0 || DB == nil {
		return 0
	}
	var token model.DeviceApiToken
	if err := DB.Select("id", "organization_id").Where("id = ?", tokenId).Limit(1).Find(&token).Error; err != nil {
		return 0
	}
	return token.OrganizationId
}

// deviceCliTokenScopeForQuota resolves an active token's organization before
// the transaction for the quota pre-check. A missing, inactive or disabled-org
// token skips the pre-check and is rejected authoritatively in the transaction.
func deviceCliTokenScopeForQuota(tokenId uint) (uint, bool) {
	if !organizationsFeatureEnabled() {
		return 0, true
	}
	if tokenId == 0 || DB == nil {
		return 0, false
	}
	var token model.DeviceApiToken
	err := DB.Select("id", "organization_id", "revoked_at", "expires_at").
		Where("id = ?", tokenId).Limit(1).Find(&token).Error
	if err != nil || token.Id == 0 {
		return token.OrganizationId, false
	}
	now := deviceTokenNow().Unix()
	if token.RevokedAt != 0 || (token.ExpiresAt > 0 && token.ExpiresAt <= now) {
		return token.OrganizationId, false
	}
	if token.OrganizationId > 0 {
		if _, err := loadEnabledOrganization(scopeSubqueryDB(DB), token.OrganizationId); err != nil {
			return token.OrganizationId, false
		}
	}
	return token.OrganizationId, true
}

// lockDeviceCliTokenForAssignment locks and validates the presenting token row
// inside the assignment transaction. It is the first lock of the transaction;
// callers only reach it while the organization feature is enabled.
func lockDeviceCliTokenForAssignment(tx *gorm.DB, tokenId uint) (uint, error) {
	if tokenId == 0 {
		return 0, errDeviceCliOrgDenied
	}
	var token model.DeviceApiToken
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "organization_id", "revoked_at", "expires_at").
		Where("id = ?", tokenId).First(&token).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, errDeviceCliOrgDenied
	}
	if err != nil {
		return 0, err
	}
	if token.RevokedAt != 0 || (token.ExpiresAt > 0 && token.ExpiresAt <= deviceTokenNow().Unix()) {
		return token.OrganizationId, errDeviceCliOrgDenied
	}
	if token.OrganizationId > 0 {
		if _, err := loadEnabledOrganization(scopeSubqueryDB(tx), token.OrganizationId); err != nil {
			if errors.Is(err, ErrOrgContextDenied) {
				return token.OrganizationId, errDeviceCliOrgDenied
			}
			return token.OrganizationId, err
		}
	}
	return token.OrganizationId, nil
}

// scopedDeviceCliUserQuery limits a CLI target account lookup to tokenOrg:
// valid non-global members for an organization token, or organization-zero
// accounts for a server-scoped token.
func scopedDeviceCliUserQuery(tx *gorm.DB, tokenOrg uint) *gorm.DB {
	if tokenOrg > 0 {
		return orgMemberQuery(tx.Model(&model.User{}), tokenOrg)
	}
	return tx.Model(&model.User{}).Where("organization_id = ?", 0)
}

// deviceCliUserMatchesScope mirrors the scoped organization criteria on a
// locked row so a concurrent deletion or membership change fails closed instead
// of assigning a stale account. The username predicate is re-checked separately
// against the database collation on the locked row.
func deviceCliUserMatchesScope(user *model.User, tokenOrg uint, orgIsolation bool) bool {
	if user == nil {
		return false
	}
	if !orgIsolation {
		return true
	}
	if tokenOrg == 0 {
		return user.OrganizationId == 0
	}
	return user.OrganizationId == tokenOrg &&
		!isGlobalStaffRole(effectiveUserRole(user)) &&
		validOrganizationRole(user.OrgRole)
}

// resolveDeviceCliTargetUser resolves a username without a locking read, then
// locks the account by primary key and verifies the locked row still matches
// the lookup criteria. Acquiring the secondary username index lock before the
// primary-key row lock can deadlock with permanent account deletion, which
// holds the primary-key lock while deleting that index entry. The username
// predicate is re-checked by a primary-key query so the database collation
// decides equality (MySQL is case-insensitive) on the current locked row.
func resolveDeviceCliTargetUser(tx *gorm.DB, username string, tokenOrg uint, orgIsolation bool) (*model.User, bool, error) {
	var resolved model.User
	var query *gorm.DB
	if orgIsolation {
		query = scopedDeviceCliUserQuery(tx, tokenOrg)
	} else {
		query = tx.Model(&model.User{})
	}
	if err := query.Select("id").Where("username = ?", username).
		Order("id ASC").Limit(1).Find(&resolved).Error; err != nil {
		return nil, false, err
	}
	if resolved.Id == 0 {
		return nil, false, nil
	}
	var locked model.User
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, resolved.Id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !deviceCliUserMatchesScope(&locked, tokenOrg, orgIsolation) {
		return nil, false, nil
	}
	var matched []model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
		Where("id = ? AND username = ?", locked.Id, username).
		Limit(1).Find(&matched).Error; err != nil {
		return nil, false, err
	}
	if len(matched) == 0 {
		return nil, false, nil
	}
	return &locked, true, nil
}

// deviceCliGroupLockAttempts bounds group delete re-resolution attempts.
const deviceCliGroupLockAttempts = 2

// resolveDeviceCliTargetGroup resolves a group name without locking the
// name/org index, locks the one resolved row by primary key and re-checks the
// name under database collation plus numeric org; deletes retry, races fail closed.
func resolveDeviceCliTargetGroup(tx *gorm.DB, name string, tokenOrg uint, orgIsolation bool) (*model.DeviceGroup, error) {
	for attempt := 0; attempt < deviceCliGroupLockAttempts; attempt++ {
		query := tx.Model(&model.DeviceGroup{}).Select("id").Where("name = ?", name)
		if orgIsolation {
			query = query.Where("organization_id = ?", tokenOrg)
		}
		var candidates []model.DeviceGroup
		if err := query.Order("id asc").Limit(2).Find(&candidates).Error; err != nil {
			return nil, err
		}
		switch len(candidates) {
		case 0:
			return nil, ErrDeviceCliGroupNotFound
		case 1:
		default:
			return nil, ErrDeviceCliGroupAmbiguous
		}
		var locked model.DeviceGroup
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", candidates[0].Id).First(&locked).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if orgIsolation && locked.OrganizationId != tokenOrg {
			return nil, ErrDeviceCliGroupNotFound
		}
		var matched []model.DeviceGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
			Where("id = ? AND name = ?", locked.Id, name).
			Limit(1).Find(&matched).Error; err != nil {
			return nil, err
		}
		if len(matched) == 0 {
			return nil, ErrDeviceCliGroupNotFound
		}
		return &locked, nil
	}
	return nil, ErrDeviceCliGroupNotFound
}

// deviceCliPeerOrgAttribution derives a peer's organization attribution from
// the locked row: a verified non-global owner's organization, zero for a
// verified global-staff owner, otherwise the device group's organization. A
// missing verified owner row is treated as unowned (0) rather than falling back
// to the group. explicitZero reports whether an existing verified zero or
// global-staff owner row, or an existing zero device group, confirms
// organization-zero attribution; missing references do not.
func deviceCliPeerOrgAttribution(db *gorm.DB, peer *model.Peer) (uint, uint, uint, bool, error) {
	if peer == nil {
		return 0, 0, 0, false, nil
	}
	groupOrg, groupExists, err := deviceGroupOrganization(db, peer.GroupId)
	if err != nil {
		return 0, 0, 0, false, err
	}
	explicitZero := groupExists && groupOrg == 0
	if peer.UserId > 0 && peer.AssignmentState == model.PeerAssignmentStateVerified {
		var owner model.User
		err := scopeSubqueryDB(db).Select("id", "role", "organization_id", "org_role").
			First(&owner, peer.UserId).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, 0, groupOrg, explicitZero, nil
		}
		if err != nil {
			return 0, 0, 0, false, err
		}
		if isGlobalStaffRole(effectiveUserRole(&owner)) {
			return 0, 0, groupOrg, true, nil
		}
		return owner.OrganizationId, owner.OrganizationId, groupOrg,
			explicitZero || owner.OrganizationId == 0, nil
	}
	return groupOrg, 0, groupOrg, explicitZero, nil
}

// deviceCliVerifiedOwnerOrg applies assignment-time membership validation to a
// preserved verified owner. Global staff and organization-zero legacy owners
// yield 0; a non-global owner with a nonzero organization must hold a valid
// enabled membership, otherwise the assignment is denied. A missing owner row
// keeps the attribution helper's unowned behavior.
func deviceCliVerifiedOwnerOrg(db *gorm.DB, userID uint) (uint, error) {
	var owner model.User
	err := scopeSubqueryDB(db).Select("id", "role", "organization_id", "org_role").
		First(&owner, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if isGlobalStaffRole(effectiveUserRole(&owner)) || owner.OrganizationId == 0 {
		return 0, nil
	}
	if !validOrganizationRole(owner.OrgRole) {
		return 0, errDeviceCliOrgDenied
	}
	orgID, err := orgMembershipOrgID(db, &owner)
	if err != nil {
		return 0, err
	}
	if orgID == 0 {
		return 0, errDeviceCliOrgDenied
	}
	return orgID, nil
}

// deviceCliPeerScopePrecheck locks the claimed peer and applies the same
// organization/receipt boundary as the assignment transaction before any quota
// result can be exposed. A missing or out-of-scope peer reports false so the
// authoritative transaction renders the uniform denial.
func deviceCliPeerScopePrecheck(claim *PeerClaim, tokenOrg uint, lookup PeerClaimLookup) (bool, error) {
	if claim == nil || claim.Peer.RowId == 0 || DB == nil {
		return false, nil
	}
	allowed := false
	err := DB.Transaction(func(tx *gorm.DB) error {
		var peer model.Peer
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("row_id = ?", claim.Peer.RowId).First(&peer).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if peer.Guid == nil || *peer.Guid != claim.Registration.Guid ||
			peer.MatchState != model.PeerMatchStateMatched {
			return nil
		}
		ok, err := deviceCliPeerAllowed(tx, lookup, &peer, tokenOrg)
		if err != nil {
			return err
		}
		allowed = ok
		return nil
	})
	if err != nil {
		return false, err
	}
	return allowed, nil
}

// deviceCliPeerAllowed applies the flag-on peer boundary: every nonzero owner
// or group attribution must match tokenOrg, an explicitly organization-zero
// peer is allowed for an organization-zero token without a receipt, and any
// other zero-derived peer can be claimed only through a valid deployment
// receipt binding its matched GUID to a nonzero tokenOrg.
func deviceCliPeerAllowed(db *gorm.DB, lookup PeerClaimLookup, peer *model.Peer, tokenOrg uint) (bool, error) {
	derived, ownerOrg, groupOrg, explicitZero, err := deviceCliPeerOrgAttribution(db, peer)
	if err != nil {
		return false, err
	}
	if ownerOrg > 0 && ownerOrg != tokenOrg {
		return false, nil
	}
	if groupOrg > 0 && groupOrg != tokenOrg {
		return false, nil
	}
	if ownerOrg > 0 && groupOrg > 0 && ownerOrg != groupOrg {
		return false, nil
	}
	if derived > 0 {
		return derived == tokenOrg, nil
	}
	if tokenOrg == 0 {
		return explicitZero, nil
	}
	if peer == nil || peer.Guid == nil {
		return false, nil
	}
	return hasValidDeployReceiptProof(peer, *peer.Guid, tokenOrg, lookup), nil
}

// assignResolvedDeviceCli applies one resolved claim in a single audited
// transaction and renders the answer.
func assignResolvedDeviceCli(a DeviceCliAssignment, tokenId uint, claim *PeerClaim, lookup PeerClaimLookup) DeviceCliResult {
	var before model.Peer
	fieldLines := make(map[string]string, len(a.supportedFields()))
	var applied []string
	resultClass := deviceCliResultNoop
	// writeAttempted separates a transaction that failed before the update
	// (nothing to roll back) from one that may have written the row.
	writeAttempted := false
	// peerScopeVerified records that the organization feature was on and the
	// locked peer passed the token-organization boundary; only then may a
	// failure audit carry the peer snapshot.
	peerScopeVerified := false
	var outcome serverAuditTxResult
	auditOrg := deviceCliAuditOrganization(tokenId)
	// The assignment quotas (managed_devices, assignments) are checked under
	// the quota lock before the transaction, and the lock is held until it
	// ends, so two concurrent assignments cannot both pass a check that only
	// one fits. The check runs before the transaction because counting through
	// the global pool while the transaction holds a single-connection pool
	// would deadlock. A locked peer scope/receipt precheck runs first in its
	// own short transaction so a foreign or unreceipted peer never reveals a
	// quota result; the assignment transaction revalidates the scope.
	quotaVerified := map[string]bool{}
	sectionErr := license().WithQuotaLock(func(check func(name string, additional uint64) error) error {
		quotaOrg, quotaOK := deviceCliTokenScopeForQuota(tokenId)
		if quotaOK {
			quotaAllowed := true
			if organizationsFeatureEnabled() {
				allowed, err := deviceCliPeerScopePrecheck(claim, quotaOrg, lookup)
				if err != nil {
					return err
				}
				quotaAllowed = allowed
			}
			if quotaAllowed {
				verified, quotaErr := checkDeviceCliAssignmentQuota(a, claim, quotaOrg, organizationsFeatureEnabled(), check)
				switch {
				case quotaErr == nil:
					quotaVerified = verified
				case IsEntitlementError(quotaErr) && organizationsFeatureEnabled():
					// DeviceGroupDelete can revoke attribution after the
					// precheck commit; re-run the short locked precheck before
					// exposing a quota rejection, falling through unverified.
					allowed, err := deviceCliPeerScopePrecheck(claim, quotaOrg, lookup)
					if err != nil {
						return err
					}
					if allowed {
						return quotaErr
					}
					quotaVerified = map[string]bool{}
				default:
					return quotaErr
				}
			}
		}
		outcome = serverAuditTransaction(func(tx *gorm.DB) error {
			orgIsolation := organizationsFeatureEnabled()
			tokenOrg := uint(0)
			if orgIsolation {
				resolvedOrg, err := lockDeviceCliTokenForAssignment(tx, tokenId)
				tokenOrg = resolvedOrg
				auditOrg = tokenOrg
				if err != nil {
					return err
				}
			}
			var targetUser model.User
			targetUserLoaded := false
			pendingUserNotFound := false
			if a.UserName != nil && *a.UserName != "" {
				lockedUser, loaded, err := resolveDeviceCliTargetUser(tx, *a.UserName, tokenOrg, orgIsolation)
				if err != nil {
					return err
				}
				if loaded {
					targetUser = *lockedUser
					targetUserLoaded = true
				} else {
					pendingUserNotFound = true
				}
				if targetUserLoaded && deviceCliAfterTargetUserLockTestHook != nil {
					deviceCliAfterTargetUserLockTestHook()
				}
			}
			// Lock the group primary key before the peer row so group deletion
			// serializes without lock-order cycles; name resolution is
			// non-locking and errors wait for the peer scope check.
			var lockedGroup *model.DeviceGroup
			var groupResolveErr error
			if a.DeviceGroupName != nil && *a.DeviceGroupName != "" {
				lockedGroup, groupResolveErr = resolveDeviceCliTargetGroup(tx, *a.DeviceGroupName, tokenOrg, orgIsolation)
			}
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("row_id = ?", claim.Peer.RowId).First(&before).Error; err != nil {
				return err
			}
			if before.Guid == nil || *before.Guid != claim.Registration.Guid ||
				before.MatchState != model.PeerMatchStateMatched {
				return ErrDeviceCliNotMatched
			}
			if orgIsolation {
				allowed, err := deviceCliPeerAllowed(tx, lookup, &before, tokenOrg)
				if err != nil {
					return err
				}
				if !allowed {
					return errDeviceCliPeerNotFound
				}
				peerScopeVerified = true
			}
			if pendingUserNotFound {
				return ErrDeviceCliUserNotFound
			}
			target := before
			targetUserOrg := uint(0)
			if a.UserName != nil {
				if *a.UserName == "" {
					target.UserId = 0
					target.AssignmentState = model.PeerAssignmentStateNone
				} else {
					if !targetUserLoaded {
						return ErrDeviceCliUserNotFound
					}
					target.UserId = targetUser.Id
					target.AssignmentState = model.PeerAssignmentStateVerified
					if !isGlobalStaffRole(effectiveUserRole(&targetUser)) {
						targetUserOrg = targetUser.OrganizationId
					}
				}
			}
			targetGroupOrg := uint(0)
			if a.DeviceGroupName != nil {
				if *a.DeviceGroupName == "" {
					target.GroupId = 0
				} else {
					if groupResolveErr != nil {
						return groupResolveErr
					}
					if lockedGroup == nil {
						return ErrDeviceCliGroupNotFound
					}
					target.GroupId = lockedGroup.Id
					targetGroupOrg = lockedGroup.OrganizationId
				}
			}
			if orgIsolation {
				verifiedOwner := target.UserId > 0 &&
					target.AssignmentState == model.PeerAssignmentStateVerified
				finalOwnerOrg := uint(0)
				if verifiedOwner {
					if a.UserName != nil && *a.UserName != "" {
						finalOwnerOrg = targetUserOrg
					} else {
						ownerOrg, err := deviceCliVerifiedOwnerOrg(tx, target.UserId)
						if err != nil {
							return err
						}
						finalOwnerOrg = ownerOrg
					}
				}
				finalGroupOrg := targetGroupOrg
				if target.GroupId > 0 && a.DeviceGroupName == nil {
					groupOrg, err := deviceGroupOrganizationID(tx, target.GroupId)
					if err != nil {
						return err
					}
					finalGroupOrg = groupOrg
				}
				if verifiedOwner && finalGroupOrg > 0 &&
					(finalOwnerOrg == 0 || finalOwnerOrg != finalGroupOrg) {
					return errDeviceCliOrgDenied
				}
				if finalOwnerOrg > 0 && finalOwnerOrg != tokenOrg {
					return errDeviceCliOrgDenied
				}
				if finalGroupOrg > 0 && finalGroupOrg != tokenOrg {
					return errDeviceCliOrgDenied
				}
			}
			if a.DeviceName != nil {
				target.Alias = *a.DeviceName
			}
			if a.Note != nil {
				target.Note = *a.Note
			}
			if a.DeviceUsername != nil {
				target.Username = *a.DeviceUsername
			}
			// Every final positive quota name must be verified under the quota
			// lock, in both flag modes. Organization-bound mutations also
			// recheck license expiry inside the locked transaction.
			if delta := PeerQuotaDeltaNames(&before, target.UserId, target.GroupId); len(delta) > 0 {
				for _, name := range delta {
					if !quotaVerified[name] {
						return errDeviceCliQuotaStateChanged
					}
				}
				if orgIsolation && tokenOrg > 0 {
					if _, err := orgMutationEntitlements(tx); err != nil {
						return err
					}
				}
			}

			if a.UserName != nil {
				switch {
				case target.UserId == before.UserId && target.AssignmentState == before.AssignmentState:
					fieldLines["user_name"] = "user_name: " + deviceCliUnchanged
				case target.UserId == 0:
					fieldLines["user_name"] = "user_name: " + deviceCliCleared
					applied = append(applied, "user_name")
				default:
					fieldLines["user_name"] = "user_name: " + deviceCliAssigned
					applied = append(applied, "user_name")
				}
			}
			if a.DeviceGroupName != nil {
				switch {
				case target.GroupId == before.GroupId:
					fieldLines["device_group_name"] = "device_group_name: " + deviceCliUnchanged
				case target.GroupId == 0:
					fieldLines["device_group_name"] = "device_group_name: " + deviceCliCleared
					applied = append(applied, "device_group_name")
				default:
					fieldLines["device_group_name"] = "device_group_name: " + deviceCliAssigned
					applied = append(applied, "device_group_name")
				}
			}
			for _, metadata := range []struct {
				name          string
				target, prior string
			}{
				{"device_name", target.Alias, before.Alias},
				{"note", target.Note, before.Note},
				{"device_username", target.Username, before.Username},
			} {
				switch {
				case metadata.target == metadata.prior:
					fieldLines[metadata.name] = metadata.name + ": " + deviceCliUnchanged
				case metadata.target == "":
					fieldLines[metadata.name] = metadata.name + ": " + deviceCliCleared
					applied = append(applied, metadata.name)
				default:
					fieldLines[metadata.name] = metadata.name + ": " + deviceCliApplied
					applied = append(applied, metadata.name)
				}
			}

			changed := target.UserId != before.UserId || target.GroupId != before.GroupId ||
				target.AssignmentState != before.AssignmentState || target.Alias != before.Alias ||
				target.Note != before.Note || target.Username != before.Username
			switch {
			case changed:
				resultClass = deviceCliResultApplied
				writeAttempted = true
				res := tx.Model(&model.Peer{}).
					Where("row_id = ? AND guid = ? AND match_state = ?",
						before.RowId, claim.Registration.Guid, model.PeerMatchStateMatched).
					UpdateColumns(map[string]any{
						"user_id":          target.UserId,
						"group_id":         target.GroupId,
						"assignment_state": target.AssignmentState,
						"alias":            target.Alias,
						"note":             target.Note,
						"username":         target.Username,
					})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return gorm.ErrRecordNotFound
				}
			case len(a.unsupportedNames()) > 0:
				resultClass = deviceCliResultNotSupported
			}
			entry := deviceCliAuditEntry(a, tokenId, auditOrg, &before, resultClass, applied)
			if resultClass == deviceCliResultNotSupported {
				entry.Result = model.ServerAuditResultFailure
			}
			return recordServerAudit(tx, entry)
		})
		return nil
	})
	if sectionErr != nil {
		if !IsEntitlementError(sectionErr) {
			entry := deviceCliAuditEntry(a, tokenId, auditOrg, nil, deviceCliResultFailed, nil)
			entry.ObjectId = a.Id
			entry = serverAuditFailedEntry(entry, serverAuditTxResult{
				closureErr: sectionErr, txErr: sectionErr, closureRan: true,
			}, serverAuditFailureReason(sectionErr), true)
			entry.Context.Count("token_id", int64(tokenId))
			entry.Context.State("cli_result", deviceCliResultFailed)
			recordServerAuditBestEffort(entry)
			return DeviceCliResult{Lines: a.responseLines([]string{"device: assignment failed"}, nil, true)}
		}
		// Quota rejection before any write: nothing to roll back, and no
		// field status may be reported as applied.
		recordDeviceCliRejectedAuditForOrg(tokenId, auditOrg, a, deviceCliCauseQuota)
		return DeviceCliResult{Lines: a.responseLines([]string{"device: quota exceeded"}, nil, true)}
	}
	if outcome.txErr == nil {
		return DeviceCliResult{Lines: a.responseLines(nil, fieldLines, false)}
	}
	if errors.Is(outcome.closureErr, errDeviceCliPeerNotFound) {
		recordDeviceCliRejectedAuditForOrg(tokenId, auditOrg, a, deviceCliCauseRegistrationNotFound)
		return DeviceCliResult{Lines: a.responseLines([]string{"device: registration not found"}, nil, true)}
	}

	// The transaction failed: none of the computed field statuses may be
	// reported as applied. Verify the rollback before classifying the
	// post-state entry, exactly like the admin assignment path.
	fieldLines = make(map[string]string, len(a.supportedFields()))
	rollbackVerified := true
	if writeAttempted {
		var after model.Peer
		readErr := DB.Select(
			"row_id", "user_id", "group_id", "assignment_state", "alias", "note", "username",
		).Where("row_id = ?", before.RowId).First(&after).Error
		rollbackVerified = readErr == nil &&
			after.UserId == before.UserId && after.GroupId == before.GroupId &&
			after.AssignmentState == before.AssignmentState && after.Alias == before.Alias &&
			after.Note == before.Note && after.Username == before.Username
	}
	orgDenied := errors.Is(outcome.closureErr, errDeviceCliOrgDenied)
	attachPeer := before.RowId != 0 && !orgDenied
	if organizationsFeatureEnabled() && !peerScopeVerified {
		attachPeer = false
	}
	var auditPeer *model.Peer
	if attachPeer {
		auditPeer = &before
	}
	entry := deviceCliAuditEntry(a, tokenId, auditOrg, auditPeer, deviceCliResultFailed, nil)
	if auditPeer == nil {
		entry.ObjectId = a.Id
	}
	entry = serverAuditFailedEntry(entry, outcome, serverAuditFailureReason(outcome.closureErr), rollbackVerified)
	entry.Context.Count("token_id", int64(tokenId))
	cliResult := deviceCliResultFailed
	if outcome.commitUnconfirmed() {
		cliResult = deviceCliResultUnknown
	}
	entry.Context.State("cli_result", cliResult)
	if organizationsFeatureEnabled() {
		switch {
		case orgDenied,
			errors.Is(outcome.closureErr, ErrDeviceCliUserNotFound),
			errors.Is(outcome.closureErr, ErrDeviceCliGroupNotFound):
			entry.Context.State("cause", deviceCliCauseOrgDenied)
		case errors.Is(outcome.closureErr, ErrOrgLicenseExpired):
			entry.Context.State("cause", deviceCliCauseLicenseExpired)
		}
	}
	recordServerAuditBestEffort(entry)

	var errorLines []string
	switch {
	case outcome.commitUnconfirmed():
		errorLines = append(errorLines, "device: outcome unknown")
		for _, field := range a.supportedFields() {
			if field.value != nil {
				fieldLines[field.name] = field.name + ": " + deviceCliUnknown
			}
		}
	case errors.Is(outcome.closureErr, ErrDeviceCliUserNotFound):
		fieldLines["user_name"] = "user_name: user not found"
	case errors.Is(outcome.closureErr, ErrDeviceCliGroupNotFound):
		fieldLines["device_group_name"] = "device_group_name: device group not found"
	case errors.Is(outcome.closureErr, ErrDeviceCliGroupAmbiguous):
		fieldLines["device_group_name"] = "device_group_name: device group name is ambiguous"
	case errors.Is(outcome.closureErr, ErrDeviceCliNotMatched):
		errorLines = append(errorLines, "device: registration not matched")
	case errors.Is(outcome.closureErr, gorm.ErrRecordNotFound):
		errorLines = append(errorLines, "device: registration not found")
	default:
		errorLines = append(errorLines, "device: assignment failed")
	}
	return DeviceCliResult{Lines: a.responseLines(errorLines, fieldLines, true)}
}

// checkDeviceCliAssignmentQuota charges quotas the request would newly consume
// and reports the names verified under the quota lock. A failed pre-read,
// unresolved requested name, or empty delta reports nothing verified so the
// locked transaction fails closed on a later positive delta.
func checkDeviceCliAssignmentQuota(a DeviceCliAssignment, claim *PeerClaim, tokenOrg uint, orgScoped bool, check func(name string, additional uint64) error) (map[string]bool, error) {
	verified := map[string]bool{}
	var current model.Peer
	if claim != nil {
		current.RowId = claim.Peer.RowId
	}
	if err := DB.Select("row_id", "user_id", "group_id").
		Where("row_id = ?", current.RowId).First(&current).Error; err != nil {
		return verified, nil
	}
	targetUserId, targetGroupId := current.UserId, current.GroupId
	resolved := true
	if a.UserName != nil {
		if *a.UserName == "" {
			targetUserId = 0
		} else {
			var user model.User
			var err error
			if orgScoped {
				query := scopedDeviceCliUserQuery(DB, tokenOrg)
				err = query.Select("id").Where("username = ?", *a.UserName).First(&user).Error
			} else {
				err = DB.Select("id").Where("username = ?", *a.UserName).First(&user).Error
			}
			if err == nil && user.Id != 0 {
				targetUserId = user.Id
			} else {
				resolved = false
			}
		}
	}
	if resolved && a.DeviceGroupName != nil {
		if *a.DeviceGroupName == "" {
			targetGroupId = 0
		} else {
			query := DB.Select("id").Where("name = ?", *a.DeviceGroupName)
			if orgScoped {
				query = query.Where("organization_id = ?", tokenOrg)
			}
			var groups []model.DeviceGroup
			if err := query.Order("id asc").Limit(2).Find(&groups).Error; err == nil && len(groups) == 1 {
				targetGroupId = groups[0].Id
			} else {
				resolved = false
			}
		}
	}
	if !resolved {
		return verified, nil
	}
	for _, name := range PeerQuotaDeltaNames(&current, targetUserId, targetGroupId) {
		if err := check(name, 1); err != nil {
			return verified, err
		}
		verified[name] = true
	}
	return verified, nil
}
