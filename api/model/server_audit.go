package model

import "rustdesk-server/api/model/custom_types"

// Server-observed audit results. These describe the outcome the server
// actually observed, not what a client claimed.
const (
	ServerAuditResultSuccess = "success"
	ServerAuditResultFailure = "failure"
	// ServerAuditResultUnknown means the server cannot tell whether the
	// operation took effect (for example an outcome lost after commit).
	ServerAuditResultUnknown = "unknown"
	// ServerAuditResultPartial means only part of a multi-object operation
	// took effect.
	ServerAuditResultPartial = "partial"
)

// Server-observed audit actions recorded by the current server code.
const (
	ServerAuditActionPeerDelete         = "peer_delete"
	ServerAuditActionPeerStatus         = "peer_status"
	ServerAuditActionPeerAssign         = "peer_assign"
	ServerAuditActionPeerMetadataUpdate = "peer_metadata_update"
	ServerAuditActionMySessionRevoke    = "my_session_revoke"
	ServerAuditActionUserDelete         = "user_delete"
	// Access administration. Each entry names the mutated object id and a
	// bounded id context.
	ServerAuditActionAccessPolicyUpdate     = "access_policy_update"
	ServerAuditActionAccessGroupDelete      = "access_group_delete"
	ServerAuditActionDeviceGroupDelete      = "device_group_delete"
	ServerAuditActionUserGroupRuleCreate    = "user_group_rule_create"
	ServerAuditActionUserGroupRuleDelete    = "user_group_rule_delete"
	ServerAuditActionDeviceGroupGrantCreate = "device_group_grant_create"
	ServerAuditActionDeviceGroupGrantDelete = "device_group_grant_delete"
	// Device API token administration. The entry names the token row; the
	// secret and its hash are never part of an audit row.
	ServerAuditActionDeviceTokenCreate = "device_token_create"
	ServerAuditActionDeviceTokenRevoke = "device_token_revoke"
	// ServerAuditActionDeviceDeploy is one device deployment request. The
	// context carries the requesting token id and the answer code; the UUID,
	// public key and token secret are never part of an audit row.
	ServerAuditActionDeviceDeploy = "device_deploy"
	// ServerAuditActionDeviceDeployConsume is one consumed deployment
	// record: deploy-policy accepted the announced identity, so the record
	// can never be consumed again. The context carries the announcing token
	// id; the UUID and public key are never part of an audit row.
	ServerAuditActionDeviceDeployConsume = "device_deploy_consume"
	// ServerAuditActionDeviceCli is one stock-client CLI assignment. The
	// context carries the requesting token id, the CLI result class, the
	// names of the fields that were applied, the names of unsupported
	// parameters and, for a request rejected before any write, a bounded
	// cause class; field values (account, group, alias, note, inventory
	// username) are never part of an audit row.
	ServerAuditActionDeviceCli = "device_cli"
	// ServerAuditActionBackupExport is one administrator backup download. The
	// context carries the database engine, the encryption flag, byte and entry
	// counts and, on failure, a bounded reason class; the password, archived
	// paths and DSN are never part of an audit row.
	ServerAuditActionBackupExport = "backup_export"
	// Organization administration actions. Context carries only typed server
	// values (seat counts, state tokens, field-change markers), never names.
	ServerAuditActionOrganizationCreate  = "organization_create"
	ServerAuditActionOrganizationUpdate  = "organization_update"
	ServerAuditActionOrganizationDisable = "organization_disable"
	ServerAuditActionOrganizationDelete  = "organization_delete"
	ServerAuditActionOrganizationSelect  = "organization_select"
	// Organization user administration. Context carries typed transitions and
	// counts only, never searchable names, email, passwords or tokens.
	ServerAuditActionOrganizationUserCreate        = "organization_user_create"
	ServerAuditActionOrganizationUserUpdate        = "organization_user_update"
	ServerAuditActionOrganizationUserStatus        = "organization_user_status"
	ServerAuditActionOrganizationUserDelete        = "organization_user_delete"
	ServerAuditActionOrganizationUserPasswordReset = "organization_user_password_reset"
)

// ServerAudit records what a trusted server process actually did: the real
// operator, the object as it was at event time, the observed result and a
// bounded context. It is the server-observed counterpart of the client audit
// rows (AuditConn/AuditFile), which remain untrusted claims.
//
// Rows are written inside the transaction of the audited mutation whenever the
// mutation is local, so a failed audit write rolls the mutation back. An entry
// written outside the transaction is either a verified failure or `unknown`
// when the outcome is ambiguous, so no row claims an outcome that did not
// commit. Context carries only typed, bounded values (counts, state names,
// reason classes) - never tokens, keys, passwords, client IPs or raw request
// payloads.
//
// Visibility is admin-only. An administrator can delete rows, including their
// own, and the deletion is not audited; the bounded retention pass also purges
// rows older than the configured window. Neither is an immutability guarantee.
type ServerAudit struct {
	IdModel
	// OrganizationId is the organization context of the audited object, 0 for
	// global actions and cross-organization connections.
	OrganizationId uint `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_server_audits_org;index:idx_server_audits_org_created,priority:1"`
	// OperatorUserId is the acting account id, 0 for a system action.
	OperatorUserId uint `json:"operator_user_id" gorm:"default:0;not null;index"`
	// OperatorName is the acting account's username snapshot at event time.
	OperatorName string `json:"operator_name" gorm:"size:128;default:'';not null"`
	// Action is the server operation, for example peer_delete.
	Action string `json:"action" gorm:"size:64;default:'';not null;index"`
	// ObjectGuid is the device registration GUID when the object is a device,
	// canonical 32-character lower-case hex. NULL when the object is not a
	// device or its GUID was unknown at event time.
	ObjectGuid *string `json:"object_guid,omitempty" gorm:"default:null;size:32;index"`
	// ObjectId identifies the object at event time: a device id, account id
	// or requested row number.
	ObjectId string `json:"object_id" gorm:"size:128;default:'';not null"`
	// Result is one of the ServerAuditResult values.
	Result string `json:"result" gorm:"size:32;default:'';not null;index"`
	// Context is a bounded key=value summary built only from typed values.
	Context string `json:"context" gorm:"size:512;default:'';not null"`
	// CreatedAt and UpdatedAt are declared here instead of embedding
	// TimeModel so created_at carries an index: the default list order and
	// the time-range filters use it.
	CreatedAt custom_types.AutoTime `json:"created_at" gorm:"type:timestamp;index;index:idx_server_audits_org_created,priority:2"`
	UpdatedAt custom_types.AutoTime `json:"updated_at" gorm:"type:timestamp;"`
}

type ServerAuditList struct {
	ServerAudits []*ServerAudit `json:"list"`
	Pagination
}
