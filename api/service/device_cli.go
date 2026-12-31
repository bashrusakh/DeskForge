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
	// ErrDeviceCliUserAmbiguous rejects a user_name carried by more than one
	// scoped account.
	ErrDeviceCliUserAmbiguous = errors.New("device cli: user name is ambiguous")
	// ErrDeviceCliNotMatched rejects a claim whose projection row is no
	// longer a matched HBBS registration.
	ErrDeviceCliNotMatched = errors.New("device cli: device registration is not matched")
)

var (
	errDeviceCliTokenInactive    = errors.New("device cli: device token is inactive")
	errDeviceCliPeerOrganization = errors.New("device cli: peer organization mismatch")
)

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
	deviceCliCauseUuidMismatch         = "uuid_mismatch"
	deviceCliCauseUnavailable          = "unavailable"
	deviceCliCauseStore                = "store"
	deviceCliCauseRowMissing           = "row_missing"
	deviceCliCauseQuota                = "quota"
	deviceCliCauseLicenseExpired       = "license_expired"
	deviceCliCauseTokenInactive        = "token_inactive"
	deviceCliCauseOrganization         = "organization_mismatch"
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
	flagOn := organizationsFeatureEnabled()
	orgID := uint(0)
	if flagOn {
		orgID = deviceCliTokenOrganization(DB, tokenId)
	}
	return ps.assignDeviceCli(a, tokenId, orgID, flagOn)
}

// AssignDeviceCliForToken applies one stock-client CLI assignment for the
// authenticated device token principal. While organizations are enabled the
// token's organization scopes the lookup and the peer claim; the persisted
// token row is re-checked under lock inside the assignment transaction.
func (ps *PeerService) AssignDeviceCliForToken(a DeviceCliAssignment, token *model.DeviceApiToken) DeviceCliResult {
	flagOn := organizationsFeatureEnabled()
	tokenId := uint(0)
	orgID := uint(0)
	if token != nil {
		tokenId = token.Id
		if flagOn {
			orgID = token.OrganizationId
		}
	}
	return ps.assignDeviceCli(a, tokenId, orgID, flagOn)
}

func deviceCliTokenOrganization(db *gorm.DB, tokenId uint) uint {
	if db == nil || tokenId == 0 {
		return 0
	}
	var token model.DeviceApiToken
	if err := db.Select("id", "organization_id").Where("id = ?", tokenId).
		Limit(1).Find(&token).Error; err != nil {
		return 0
	}
	if token.Id == 0 {
		return 0
	}
	return token.OrganizationId
}

func (ps *PeerService) assignDeviceCli(a DeviceCliAssignment, tokenId, orgID uint, flagOn bool) DeviceCliResult {
	if flagOn && orgID == 0 {
		recordDeviceCliRejectedAudit(tokenId, a, deviceCliCauseTokenInactive, 0)
		return DeviceCliResult{Lines: a.responseLines([]string{"device: assignment failed"}, nil, true)}
	}
	if errorLines, fieldLines := a.validationLines(); len(errorLines) > 0 || len(fieldLines) > 0 {
		recordDeviceCliRejectedAudit(tokenId, a, deviceCliCauseInvalid, orgID)
		return DeviceCliResult{Lines: a.responseLines(errorLines, fieldLines, true)}
	}
	claim, err := ps.FindClaim(a.Id, a.Uuid)
	if err != nil {
		recordDeviceCliRejectedAudit(tokenId, a, deviceCliRejectionCause(err), orgID)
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
	return assignResolvedDeviceCli(a, tokenId, orgID, flagOn, claim)
}

// deviceCliRejectionCause classifies a request rejected before any write for
// the audit context. It returns a fixed token, never the error text.
func deviceCliRejectionCause(err error) string {
	switch {
	case errors.Is(err, ErrPeerClaimInvalid):
		return deviceCliCauseInvalid
	case errors.Is(err, ErrPeerClaimRegistrationNotFound):
		return deviceCliCauseRegistrationNotFound
	case errors.Is(err, ErrPeerClaimIdentityMismatch):
		return deviceCliCauseUuidMismatch
	case errors.Is(err, ErrPeerClaimUnavailable):
		return deviceCliCauseUnavailable
	case errors.Is(err, ErrPeerClaimStore):
		return deviceCliCauseStore
	case errors.Is(err, ErrPeerClaimRowMissing):
		return deviceCliCauseRowMissing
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

// recordDeviceCliRejectedAudit records a request rejected before any peer write
// (invalid body, failed claim, inactive token or organization rejection) with
// the known organization (0 when unknown), the requested id, a bounded cause
// class and no peer GUID.
func recordDeviceCliRejectedAudit(tokenId uint, a DeviceCliAssignment, cause string, orgID uint) {
	entry := ServerAuditEntry{
		OrganizationId: orgID,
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
// organization of the token, the token id, the result class, applied field
// names and unsupported parameter names only, never a value.
func deviceCliAuditEntry(orgID uint, a DeviceCliAssignment, tokenId uint, peer *model.Peer, result string, applied []string) ServerAuditEntry {
	entry := ServerAuditEntry{
		OrganizationId: orgID,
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

// deviceGroupForCLI resolves the exact device group name inside orgID. The
// query uses the (organization_id, name) index; byte-exact comparison keeps
// cross-engine results independent of database collation.
func deviceGroupForCLI(tx *gorm.DB, orgID uint, name string) (*model.DeviceGroup, error) {
	var groups []model.DeviceGroup
	if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthShare}).
		Where("organization_id = ? AND name = ?", orgID, name).
		Order("id asc").Find(&groups).Error; err != nil {
		return nil, err
	}
	matches := make([]model.DeviceGroup, 0, 1)
	for i := range groups {
		if groups[i].Name == name {
			matches = append(matches, groups[i])
		}
	}
	if len(matches) == 0 {
		return nil, ErrDeviceCliGroupNotFound
	}
	if len(matches) > 1 {
		return nil, ErrDeviceCliGroupAmbiguous
	}
	return &matches[0], nil
}

// assignResolvedDeviceCli applies one resolved claim in a single audited
// transaction and renders the answer.
func assignResolvedDeviceCli(a DeviceCliAssignment, tokenId, orgID uint, flagOn bool, claim *PeerClaim) DeviceCliResult {
	entPre, entErr := effectiveEntitlementsForTx(DB)
	if entErr != nil {
		recordDeviceCliRejectedAudit(tokenId, a, deviceCliCauseStore, orgID)
		return DeviceCliResult{Lines: a.responseLines([]string{"device: assignment failed"}, nil, true)}
	}
	needsGlobalGuard := entPre.Enforced
	var before model.Peer
	var beforeOrg uint
	fieldLines := make(map[string]string, len(a.supportedFields()))
	var applied []string
	resultClass := deviceCliResultNoop
	// writeAttempted separates a transaction that failed before any write
	// (nothing to roll back) from one that may have written the row.
	writeAttempted := false
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		globalGuardHeld := false
		if needsGlobalGuard {
			if err := LockMutationGuardGlobal(tx); err != nil {
				return err
			}
			globalGuardHeld = true
		}
		if flagOn {
			if _, err := LockOrganizationForShare(tx, orgID); err != nil {
				if errors.Is(err, ErrOrganizationDisabled) || errors.Is(err, ErrOrgContextDenied) || errors.Is(err, gorm.ErrRecordNotFound) {
					return errDeviceCliTokenInactive
				}
				return err
			}
			var token model.DeviceApiToken
			if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthShare}).
				Select("id", "organization_id", "revoked_at", "expires_at").
				Where("id = ?", tokenId).Limit(1).Find(&token).Error; err != nil {
				return err
			}
			now := deviceTokenNow().Unix()
			switch {
			case token.Id == 0,
				token.RevokedAt != 0,
				token.ExpiresAt > 0 && token.ExpiresAt <= now,
				token.OrganizationId == 0 || token.OrganizationId != orgID:
				return errDeviceCliTokenInactive
			}
		}
		var scopedUserID, scopedGroupID uint
		if flagOn {
			if a.UserName != nil && *a.UserName != "" {
				key := CanonicalIdentityKey(*a.UserName)
				if key == nil {
					return ErrDeviceCliUserNotFound
				}
				var users []model.User
				if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthShare}).
					Select("id", "role", "org_role", "organization_id").
					Where("username_key = ? AND organization_id = ? AND role = ? AND org_role IN ?",
						*key, orgID, model.RoleSelfService,
						[]string{model.OrgRoleAdmin, model.OrgRoleMember}).
					Order("id asc").Limit(2).Find(&users).Error; err != nil {
					return err
				}
				switch len(users) {
				case 0:
					return ErrDeviceCliUserNotFound
				case 1:
					scopedUserID = users[0].Id
				default:
					return ErrDeviceCliUserAmbiguous
				}
			}
			if a.DeviceGroupName != nil && *a.DeviceGroupName != "" {
				group, err := deviceGroupForCLI(tx, orgID, *a.DeviceGroupName)
				if err != nil {
					return err
				}
				scopedGroupID = group.Id
			}
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("row_id = ?", claim.Peer.RowId).First(&before).Error; err != nil {
			return err
		}
		if before.Guid == nil || *before.Guid != claim.Registration.Guid ||
			before.MatchState != model.PeerMatchStateMatched {
			return ErrDeviceCliNotMatched
		}
		beforeOrg = before.OrganizationId
		if flagOn && before.OrganizationId != 0 && before.OrganizationId != orgID {
			return errDeviceCliPeerOrganization
		}
		target := before
		if flagOn {
			if a.UserName != nil {
				if *a.UserName == "" {
					target.UserId = 0
					target.AssignmentState = model.PeerAssignmentStateNone
				} else {
					target.UserId = scopedUserID
					target.AssignmentState = model.PeerAssignmentStateVerified
				}
			}
			if a.DeviceGroupName != nil {
				if *a.DeviceGroupName == "" {
					target.GroupId = 0
				} else {
					target.GroupId = scopedGroupID
				}
			}
		} else {
			if a.UserName != nil {
				if *a.UserName == "" {
					target.UserId = 0
					target.AssignmentState = model.PeerAssignmentStateNone
				} else {
					var user model.User
					err := tx.Where("username = ?", *a.UserName).First(&user).Error
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return ErrDeviceCliUserNotFound
					}
					if err != nil {
						return err
					}
					target.UserId = user.Id
					target.AssignmentState = model.PeerAssignmentStateVerified
				}
			}
			if a.DeviceGroupName != nil {
				if *a.DeviceGroupName == "" {
					target.GroupId = 0
				} else {
					var groups []model.DeviceGroup
					if err := tx.Where("name = ?", *a.DeviceGroupName).
						Order("id asc").Limit(2).Find(&groups).Error; err != nil {
						return err
					}
					if len(groups) == 0 {
						return ErrDeviceCliGroupNotFound
					}
					if len(groups) > 1 {
						return ErrDeviceCliGroupAmbiguous
					}
					target.GroupId = groups[0].Id
				}
			}
		}
		ent, err := evaluateMutationEntitlementsTx(tx, true, globalGuardHeld)
		if err != nil {
			return err
		}
		if err := checkQuotaNamesTx(ent, tx, PeerQuotaDeltaNames(&before, target.UserId, target.GroupId)); err != nil {
			return err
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
		if flagOn && before.OrganizationId == 0 && changed {
			writeAttempted = true
			if err := applyPeerOrganizationClaimTx(tx, &before, orgID); err != nil {
				if errors.Is(err, ErrPeerOrganizationMismatch) {
					return errDeviceCliPeerOrganization
				}
				return err
			}
		}
		switch {
		case changed:
			resultClass = deviceCliResultApplied
			writeAttempted = true
			updateQuery := tx.Model(&model.Peer{}).
				Where("row_id = ? AND guid = ? AND match_state = ?",
					before.RowId, claim.Registration.Guid, model.PeerMatchStateMatched)
			if flagOn {
				updateQuery = updateQuery.Where("organization_id = ?", orgID)
			}
			res := updateQuery.UpdateColumns(map[string]any{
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
		entry := deviceCliAuditEntry(orgID, a, tokenId, &before, resultClass, applied)
		if resultClass == deviceCliResultNotSupported {
			entry.Result = model.ServerAuditResultFailure
		}
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr != nil && outcome.closureErr != nil {
		if errors.Is(outcome.closureErr, errDeviceCliTokenInactive) || errors.Is(outcome.closureErr, errDeviceCliPeerOrganization) {
			cause := deviceCliCauseTokenInactive
			if errors.Is(outcome.closureErr, errDeviceCliPeerOrganization) {
				cause = deviceCliCauseOrganization
			}
			recordDeviceCliRejectedAudit(tokenId, a, cause, orgID)
			return DeviceCliResult{Lines: a.responseLines([]string{"device: assignment failed"}, nil, true)}
		}
		if IsEntitlementError(outcome.closureErr) {
			// Quota/expiry rejection before any write: nothing to roll back, and no
			// field status may be reported as applied.
			cause := deviceCliCauseQuota
			line := "device: quota exceeded"
			if isLicenseExpiredEntitlement(outcome.closureErr) {
				cause = deviceCliCauseLicenseExpired
				line = "device: license expired"
			}
			recordDeviceCliRejectedAudit(tokenId, a, cause, orgID)
			return DeviceCliResult{Lines: a.responseLines([]string{line}, nil, true)}
		}
	}
	if outcome.txErr == nil {
		return DeviceCliResult{Lines: a.responseLines(nil, fieldLines, false)}
	}

	// The transaction failed: none of the computed field statuses may be
	// reported as applied. Verify the rollback before classifying the
	// post-state entry, exactly like the admin assignment path.
	fieldLines = make(map[string]string, len(a.supportedFields()))
	rollbackVerified := true
	if writeAttempted {
		var after model.Peer
		readErr := DB.Select(
			"row_id", "organization_id", "user_id", "group_id", "assignment_state", "alias", "note", "username",
		).Where("row_id = ?", before.RowId).First(&after).Error
		rollbackVerified = readErr == nil &&
			after.OrganizationId == beforeOrg &&
			after.UserId == before.UserId && after.GroupId == before.GroupId &&
			after.AssignmentState == before.AssignmentState && after.Alias == before.Alias &&
			after.Note == before.Note && after.Username == before.Username
	}
	entry := deviceCliAuditEntry(orgID, a, tokenId, &before, deviceCliResultFailed, nil)
	if before.RowId == 0 {
		entry.ObjectId = a.Id
		entry.ObjectGuid = nil
	}
	entry = serverAuditFailedEntry(entry, outcome, serverAuditFailureReason(outcome.closureErr), rollbackVerified)
	entry.Context.Count("token_id", int64(tokenId))
	cliResult := deviceCliResultFailed
	if outcome.commitUnconfirmed() {
		cliResult = deviceCliResultUnknown
	}
	entry.Context.State("cli_result", cliResult)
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
	case errors.Is(outcome.closureErr, ErrDeviceCliUserAmbiguous):
		fieldLines["user_name"] = "user_name: user name is ambiguous"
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
