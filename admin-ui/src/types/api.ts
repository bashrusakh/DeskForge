// Shared API types derived from the generated Admin OpenAPI schema. The
// schema stays the source of truth; this module gives the app stable aliases
// instead of repeating indexed access types at every call site.
import type { components, operations } from '@deskforge/api-client/admin/api-schema'

type Schemas = components['schemas']
type Operations = operations

/** A generated schema component by its OpenAPI name. */
export type Schema<K extends keyof Schemas> = Schemas[K]

/** The JSON request body of a generated operation, when it has one. */
export type OperationBody<K extends keyof Operations> =
  Operations[K] extends { requestBody: { content: { 'application/json': infer Body } } } ? Body : never

/** The JSON envelope of a generated operation's successful response. */
export type OperationResponse<K extends keyof Operations> =
  Operations[K] extends { responses: { 200: { content: { 'application/json': infer Response } } } } ? Response : never

// --- auth & session ---------------------------------------------------------
export type LoginBody = OperationBody<'AdminLogin'>
export type LoginResponse = OperationResponse<'AdminLogin'>
export type LoginResult = Schema<'admin.LoginResult'>
export type CurrentUserResponse = OperationResponse<'AdminUserCurrent'>
export type CurrentUser = Schema<'admin.LoginPayload'>
export type MfaVerifyBody = OperationBody<'AdminLogin2fa'>
export type MfaVerifyResponse = OperationResponse<'AdminLogin2fa'>
export type MfaVerifyResult = Schema<'admin.MFAVerifyResult'>
export type OidcAuthBody = OperationBody<'AdminOidcAuth'>
export type OidcQueryParams = Operations['AdminOidcAuthQuery']['parameters']['query']

// --- app configuration ------------------------------------------------------
// The generated schema types these endpoints with the generic response
// envelope, so the payload shapes the app reads are declared here.
export type AppConfig = {
  web_client: string | null
  show_swagger: number
}

export type AdminConfig = {
  title: string
  hello: string
  version?: string
  commit?: string
  beta?: boolean
}

export type RustdeskConfig = {
  id_server: string
  key: string
  relay_server: string
  api_server: string
}

export type ServerIdentityState = 'loading' | 'ready' | 'error'

export type ServerIdentity = {
  version: string
  commit: string
  beta: boolean
  state: ServerIdentityState
}

// --- organization portal ----------------------------------------------------
export type Organization = Schema<'model.Organization'>
export type OrganizationList = Schema<'model.OrganizationList'>
export type OrganizationListQuery = NonNullable<Operations['AdminOrganizationList']['parameters']['query']>
export type OrganizationCreateBody = OperationBody<'AdminOrganizationCreate'>
export type OrganizationUpdateBody = OperationBody<'AdminOrganizationUpdate'>
export type OrganizationDisableBody = OperationBody<'AdminOrganizationDisable'>
export type OrganizationDeleteBody = OperationBody<'AdminOrganizationDelete'>
export type OrgDashboardStats = Schema<'service.OrgDashboardStats'>
export type OrgLicenseStatus = Schema<'service.OrgLicenseStatus'>
export type OrgUser = Schema<'model.User'>
export type OrgUserList = Schema<'model.UserList'>
export type OrgUserQuery = NonNullable<Operations['AdminOrgUsers']['parameters']['query']>
export type OrgUserDetailQuery = NonNullable<Operations['AdminOrgUsersDetail']['parameters']['query']>
export type OrgUserCreateBody = OperationBody<'AdminOrgUsersCreate'>
export type OrgUserUpdateBody = OperationBody<'AdminOrgUsersUpdate'>
export type OrgUserStatusBody = OperationBody<'AdminOrgUsersStatus'>
export type OrgUserDeleteBody = OperationBody<'AdminOrgUsersDelete'>
export type OrgUserPasswordBody = OperationBody<'AdminOrgUsersChangePwd'>
export type OrgGroup = Schema<'model.Group'>
export type OrgGroupList = Schema<'model.GroupList'>
export type OrgGroupListQuery = NonNullable<Operations['AdminOrgGroupList']['parameters']['query']>
export type OrgPeer = Schema<'model.Peer'>
export type OrgPeerList = Schema<'model.PeerList'>
export type OrgPeerQuery = NonNullable<Operations['AdminOrgPeerList']['parameters']['query']>
export type OrgPeerDetailQuery = NonNullable<Operations['AdminOrgPeerDetail']['parameters']['query']>
export type OrgPeerStatusBody = OperationBody<'AdminOrgPeerStatus'>
export type OrgPeerAssignBody = OperationBody<'AdminOrgPeerAssign'>
export type OrgPeerDeleteBody = OperationBody<'AdminOrgPeerDelete'>
export type OrgPeerAssignResult = Schema<'service.PeerAssignResult'>
export type OrgPeerDeleteOutcome = Schema<'service.PeerDeleteOutcome'>
export type OrgDeviceGroup = Schema<'model.DeviceGroup'>
export type OrgDeviceGroupList = Schema<'model.DeviceGroupList'>
export type OrgDeviceGroupListQuery = NonNullable<Operations['AdminOrgDeviceGroupList']['parameters']['query']>
export type OrgDeviceGroupDetailQuery = NonNullable<Operations['AdminOrgDeviceGroupDetail']['parameters']['query']>
export type OrgDeviceGroupCreateBody = OperationBody<'AdminOrgDeviceGroupCreate'>
export type OrgDeviceGroupUpdateBody = OperationBody<'AdminOrgDeviceGroupUpdate'>
export type OrgDeviceGroupDeleteBody = OperationBody<'AdminOrgDeviceGroupDelete'>
export type OrgLoginLogRow = Schema<'model.LoginLog'>
export type OrgLoginLogList = Schema<'model.LoginLogList'>
export type OrgLoginLogQuery = NonNullable<Operations['AdminOrgLoginLogList']['parameters']['query']>
export type OrgAuditConnRow = Schema<'model.AuditConnHistoryRow'>
export type OrgAuditConnList = Schema<'model.AuditConnHistoryList'>
export type OrgAuditConnQuery = NonNullable<Operations['AdminOrgAuditConnList']['parameters']['query']>
export type OrgAuditFileRow = Schema<'model.AuditFile'>
export type OrgAuditFileList = Schema<'model.AuditFileList'>
export type OrgAuditFileQuery = NonNullable<Operations['AdminOrgAuditFileList']['parameters']['query']>
export type OrgServerAuditRow = Schema<'model.ServerAudit'>
export type OrgServerAuditList = Schema<'model.ServerAuditList'>
export type OrgServerAuditQuery = NonNullable<Operations['AdminOrgServerAuditList']['parameters']['query']>
