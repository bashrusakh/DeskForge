/// <reference types="vite/client" />
// The one app-owned Admin API client. Transport, auth, envelope and error
// policy live here; every Admin endpoint function is a typed adminApi call
// wrapped in adminRequest.
import { ElMessage } from 'element-plus'
import { adminClient, type ApiEnvelopeError } from '@deskforge/api-client/runtime/api-client'
import type { operations } from '@deskforge/api-client/admin/api-schema'
import { getToken, removeToken } from '@/utils/auth'
import { useUserStore } from '@/store/user'
import { useOrgStore } from '@/store/org'
import { pinia } from '@/store'
import { useAppStore } from '@/store/app'
import { historyRangeParams } from '@/utils/historyRange'
import { OrgAdminRequiredError, orgScopeQueryFor } from '@/utils/orgContext'

// VITE_SERVER_API is the API origin (/api); every generated admin path already
// starts with /admin. The production build is served at /admin/ by the same API.
const API_BASE_URL = import.meta.env.VITE_SERVER_API || '/api'
const DEFAULT_TIMEOUT = 50 * 1000
const GENERIC_RESPONSE_ERROR = 'Unable to process server response'

export const adminApi = adminClient({
  baseUrl: API_BASE_URL,
  credentials: 'include',
  getToken: () => useUserStore(pinia).token || getToken() || undefined,
})

// The shared client sends the UI language and disables caching for GETs.
adminApi.use({
  onRequest ({ request }) {
    const lang = useAppStore(pinia).setting.lang
    if (lang) request.headers.set('Accept-Language', lang)
    if (request.method === 'GET') {
      request.headers.set('Cache-Control', 'no-cache')
      request.headers.set('Pragma', 'no-cache')
    }
  },
})

// Rejections from the admin HTTP layer carry this marker and the HTTP status
// under response. Call sites use isAdminApiError to tell an already-surfaced
// request failure from an unexpected JS error whose details must be logged.
export type AdminApiError = Error & {
  isAdminApiError: true
  // Envelope rejections carry the numeric envelope code; transport errors use
  // string codes such as ECONNABORTED.
  code?: string | number
  response?: { status: number; data: unknown }
}

export const isAdminApiError = (error: unknown): error is AdminApiError =>
  typeof error === 'object' && error !== null &&
  (error as { isAdminApiError?: unknown }).isAdminApiError === true

type AdminResult<T> = { data?: T; error?: unknown; response: Response }

export type AdminRequestOptions = {
  skipErrorMessage?: boolean
  useServerErrorMessage?: boolean
  skipAuthRedirect?: boolean
  timeout?: number
}

const toastError = (message: string) => {
  ElMessage({ message, type: 'error', duration: 5 * 1000 })
}

const envelopeMessage = (data: unknown) => {
  const envelope = data as { message?: unknown; data?: { message?: unknown } } | null | undefined
  const messages = [envelope?.message, envelope?.data?.message]
  return (messages.find(message => typeof message === 'string' && message.trim()) as string | undefined) || ''
}

const redirectToLogin = (skipAuthRedirect?: boolean) => {
  if (skipAuthRedirect) return
  removeToken()
  window.location.reload()
}

const httpError = (response: Response, data: unknown): AdminApiError =>
  Object.assign(new Error(`Request failed with status code ${response.status}`), {
    isAdminApiError: true as const,
    response: { status: response.status, data },
  })

const transportError = (error: unknown): AdminApiError => {
  const aborted = error instanceof Error && (error.name === 'AbortError' || error.name === 'TimeoutError')
  return Object.assign(new Error(aborted ? 'Connection Time Out!' : 'Network Error'), {
    isAdminApiError: true as const,
    code: aborted ? 'ECONNABORTED' : 'ERR_NETWORK',
  })
}

const withTimeout = async <T>(timeout: number, work: (signal: AbortSignal) => Promise<T>): Promise<T> => {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), timeout)
  try {
    return await work(controller.signal)
  } finally {
    clearTimeout(timer)
  }
}

/**
 * Runs one generated-client call with the admin client's policy: a
 * 50 s timeout, the envelope rejection, the Element Plus toast and the 403
 * login redirect. Resolves with the response envelope on success.
 */
export async function adminRequest<T> (
  call: (signal: AbortSignal) => Promise<AdminResult<T>>,
  options: AdminRequestOptions = {},
): Promise<T> {
  const {
    skipErrorMessage = false,
    useServerErrorMessage = false,
    skipAuthRedirect,
    timeout = DEFAULT_TIMEOUT,
  } = options

  let result: AdminResult<T>
  try {
    result = await withTimeout(timeout, call)
  } catch (caught) {
    const envelope = caught as ApiEnvelopeError
    if (envelope?.interceptorHandled) {
      const status = envelope.response?.status ?? 0
      if (status >= 200 && status < 300) {
        if (!skipErrorMessage) toastError(envelope.message || 'error')
        if (envelope.code === 403) redirectToLogin(skipAuthRedirect)
      } else {
        if (!skipErrorMessage) {
          toastError(useServerErrorMessage
            ? envelopeMessage(envelope) || GENERIC_RESPONSE_ERROR
            : `Request failed with status code ${status}`)
        }
        if (useServerErrorMessage && (status === 401 || status === 403)) redirectToLogin(skipAuthRedirect)
      }
      throw caught
    }
    const normalized = transportError(caught)
    if (!skipErrorMessage) toastError(normalized.message)
    throw normalized
  }

  const { data, error, response } = result
  if (response.ok) return data as T

  const normalized = httpError(response, error)
  if (!skipErrorMessage) {
    toastError(useServerErrorMessage ? envelopeMessage(error) || GENERIC_RESPONSE_ERROR : normalized.message)
  }
  if (useServerErrorMessage && (response.status === 401 || response.status === 403)) redirectToLogin(skipAuthRedirect)
  throw normalized
}

type LoginLogQuery = NonNullable<operations['AdminLoginLogList']['parameters']['query']>
type LoginLogDeleteBody = operations['AdminLoginLogDelete']['requestBody']['content']['application/json']
type LoginLogIds = operations['AdminLoginLogBatchDelete']['requestBody']['content']['application/json']
type FileUploadBody = NonNullable<operations['AdminFileUpload']['requestBody']>['content']['multipart/form-data']

// openapi-typescript models a multipart body as its field object, so the
// binary `file` part is typed as string. The browser sends a FormData body and
// openapi-fetch passes it through unchanged; carrying the part metadata on that
// FormData satisfies the generated body type without changing the request or
// asserting a value the runtime does not have.
const fileUploadBody = (file: File): FileUploadBody => {
  const formData = new FormData()
  formData.append('file', file)
  return Object.assign(formData, { file: file.name })
}

export const uploadFile = (file: File) =>
  adminRequest(signal => adminApi.POST('/admin/file/upload', {
    body: fileUploadBody(file),
    signal,
  }), { skipErrorMessage: true })

export const dashboardStats = () =>
  adminRequest(signal => adminApi.GET('/admin/dashboard/stats', { signal }))

export const dashboardHealth = () =>
  adminRequest(signal => adminApi.GET('/admin/dashboard/health', { signal }), {
    skipErrorMessage: true,
    timeout: 10 * 1000,
  })

export const loginLogList = (query: LoginLogQuery) =>
  adminRequest(signal => adminApi.GET('/admin/login_log/list', {
    params: { query: historyRangeParams(query) },
    signal,
  }))

export const loginLogRemove = (body: LoginLogDeleteBody) =>
  adminRequest(signal => adminApi.POST('/admin/login_log/delete', { body, signal }))

export const loginLogBatchDelete = (body: LoginLogIds) =>
  adminRequest(signal => adminApi.POST('/admin/login_log/batchDelete', { body, signal }))

// --- auth & session ---------------------------------------------------------
// Migrated from src/api/login.js, src/api/user.js, src/api/oauth.js,
// src/api/user_token.js and src/api/my/user.js. Every function resolves with
// the response envelope.

type LoginBody = operations['AdminLogin']['requestBody']['content']['application/json']
type MfaVerifyBody = operations['AdminLogin2fa']['requestBody']['content']['application/json']
type UserListQuery = NonNullable<operations['AdminUserList']['parameters']['query']>
type UserCreateBody = operations['AdminUserCreate']['requestBody']['content']['application/json']
type UserUpdateBody = operations['AdminUserUpdate']['requestBody']['content']['application/json']
type UserStatusBody = operations['AdminUserStatus']['requestBody']['content']['application/json']
type UserDeleteBody = operations['AdminUserDelete']['requestBody']['content']['application/json']
type UserPasswordBody = operations['AdminUserChangePwd']['requestBody']['content']['application/json']
type UserCurPasswordBody = operations['AdminUserChangeCurPwd']['requestBody']['content']['application/json']
type UserUpdateCurrentBody = operations['AdminUserUpdateCurrent']['requestBody']['content']['application/json']
type UserRegisterBody = operations['AdminUserRegister']['requestBody']['content']['application/json']
type OauthInfoQuery = operations['AdminOauthInfo']['parameters']['query']
type OauthListQuery = NonNullable<operations['AdminOauthList']['parameters']['query']>
type OauthConfirmBody = operations['AdminOauthConfirm']['requestBody']['content']['application/json']
type OauthBindBody = operations['AdminOauthBind']['requestBody']['content']['application/json']
type OauthUnbindBody = operations['AdminOauthUnbind']['requestBody']['content']['application/json']
type OauthBody = operations['AdminOauthCreate']['requestBody']['content']['application/json']
type UserTokenListQuery = NonNullable<operations['AdminUserTokenList']['parameters']['query']>
type UserTokenBody = operations['AdminUserTokenDelete']['requestBody']['content']['application/json']
type UserTokenBatchBody = operations['AdminUserTokenBatchDelete']['requestBody']['content']['application/json']

type OidcAuthBody = operations['AdminOidcAuth']['requestBody']['content']['application/json']
type OidcQueryParams = operations['AdminOidcAuthQuery']['parameters']['query']

export const loginOptions = () =>
  adminRequest(signal => adminApi.GET('/admin/login-options', { signal }))

export const oidcAuth = (body: OidcAuthBody) =>
  adminRequest(signal => adminApi.POST('/admin/oidc/auth', { body, signal }))

export const oidcQuery = (query: OidcQueryParams) =>
  adminRequest(signal => adminApi.GET('/admin/oidc/auth-query', {
    params: { query },
    signal,
  }))

export const captcha = () =>
  adminRequest(signal => adminApi.GET('/admin/captcha', { signal }))

export const verifyMFA = (body: MfaVerifyBody) =>
  adminRequest(signal => adminApi.POST('/admin/login/2fa', { body, signal }))

// The login page renders login failures itself (including the bounded
// disabled-organization message), so the shared toast is suppressed here.
export const userLogin = (body: LoginBody) =>
  adminRequest(signal => adminApi.POST('/admin/login', { body, signal }), {
    skipErrorMessage: true,
  })

export const userLogout = () =>
  adminRequest(signal => adminApi.POST('/admin/logout', { signal }), {
    timeout: 5 * 1000,
    skipErrorMessage: true,
    skipAuthRedirect: true,
  })

export const currentUser = () =>
  adminRequest(signal => adminApi.GET('/admin/user/current', { signal }))

export const userList = (query: UserListQuery, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.GET('/admin/user/list', { params: { query }, signal }), options)

export const userDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/user/detail/{id}', { params: { path: { id } }, signal }))

export const userCreate = (body: UserCreateBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/create', { body, signal }))

export const userUpdate = (body: UserUpdateBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/update', { body, signal }))

export const userUpdateStatus = (body: UserStatusBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/status', { body, signal }))

export const userRemove = (body: Partial<UserDeleteBody>) =>
  adminRequest(signal => adminApi.POST('/admin/user/delete', { body: body as UserDeleteBody, signal }))

export const userChangePwd = (body: UserPasswordBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/changePwd', { body, signal }))

export const userChangeCurPwd = (body: UserCurPasswordBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/changeCurPwd', { body, signal }))

export const userMyOauth = () =>
  adminRequest(signal => adminApi.POST('/admin/user/myOauth', { signal }))

export const userUpdateCurrent = (body: UserUpdateCurrentBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/updateCurrent', { body, signal }))

export const userGroupUsers = () =>
  adminRequest(signal => adminApi.POST('/admin/user/groupUsers', { signal }))

export const userRegister = (body: UserRegisterBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/register', { body, signal }))

export const myGroupUsers = () =>
  adminRequest(signal => adminApi.POST('/admin/my/groupUsers', { signal }))

export const oauthInfo = (query: OauthInfoQuery) =>
  adminRequest(signal => adminApi.GET('/admin/oauth/info', { params: { query }, signal }))

export const oauthConfirm = (body: OauthConfirmBody) =>
  adminRequest(signal => adminApi.POST('/admin/oauth/confirm', { body, signal }))

export const oauthBind = (body: OauthBindBody) =>
  adminRequest(signal => adminApi.POST('/admin/oauth/bind', { body, signal }))

export const oauthBindConfirm = (body: OauthConfirmBody) =>
  adminRequest(signal => adminApi.POST('/admin/oauth/bindConfirm', { body, signal }))

export const oauthUnbind = (body: OauthUnbindBody) =>
  adminRequest(signal => adminApi.POST('/admin/oauth/unbind', { body, signal }))

export const oauthList = (query: OauthListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/oauth/list', { params: { query }, signal }))

export const oauthDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/oauth/detail/{id}', { params: { path: { id } }, signal }))

export const oauthCreate = (body: OauthBody) =>
  adminRequest(signal => adminApi.POST('/admin/oauth/create', { body, signal }))

export const oauthUpdate = (body: OauthBody) =>
  adminRequest(signal => adminApi.POST('/admin/oauth/update', { body, signal }), { useServerErrorMessage: true })

export const oauthRemove = (body: Partial<OauthBody>) =>
  adminRequest(signal => adminApi.POST('/admin/oauth/delete', { body: body as OauthBody, signal }))

export const userTokenList = (query: UserTokenListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/user_token/list', {
    params: { query },
    signal,
  }))

export const userTokenRemove = (body: UserTokenBody) =>
  adminRequest(signal => adminApi.POST('/admin/user_token/delete', { body, signal }))

export const userTokenBatchDelete = (body: UserTokenBatchBody) =>
  adminRequest(signal => adminApi.POST('/admin/user_token/batchDelete', { body, signal }))

// --- two-factor authentication ---------------------------------------------
// The status call accepts the call site's error policy: the administrator
// warning is informational and must not toast or redirect.

type MfaEnableBody = NonNullable<operations['AdminUser2faEnable']['requestBody']>['content']['application/json']

export const userMfaStatus = (options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.GET('/admin/user/2fa', { signal }), options)

export const userMfaSetup = () =>
  adminRequest(signal => adminApi.POST('/admin/user/2fa/setup', { signal }))

export const userMfaEnable = (body: MfaEnableBody) =>
  adminRequest(signal => adminApi.POST('/admin/user/2fa/enable', { body, signal }))

export const userMfaRecovery = () =>
  adminRequest(signal => adminApi.POST('/admin/user/2fa/recovery', { signal }))

export const userMfaDisable = () =>
  adminRequest(signal => adminApi.POST('/admin/user/2fa/disable', { signal }))

// --- peers, groups & tags ---------------------------------------------------
// Migrated from src/api/peer.js, src/api/my/peer.js, src/api/group.js,
// src/api/device_group.js, src/api/tag.js and src/api/my/tag.js. Every function
// resolves with the response envelope.

type PeerListQuery = NonNullable<operations['AdminPeerList']['parameters']['query']>
type PeerFormBody = operations['AdminPeerCreate']['requestBody']['content']['application/json']
type PeerBatchDeleteBody = operations['AdminPeerBatchDelete']['requestBody']['content']['application/json']
type PeerSimpleDataBody = operations['AdminPeerSimpleData']['requestBody']['content']['application/json']
type PeerStatusBody = operations['AdminPeerStatus']['requestBody']['content']['application/json']
type PeerAssignBody = operations['AdminPeerAssign']['requestBody']['content']['application/json']
export type PeerImportBody = operations['AdminPeerImport']['requestBody']['content']['application/json']
type MyPeerListQuery = NonNullable<operations['AdminMyPeerList']['parameters']['query']>
type GroupListQuery = NonNullable<operations['AdminGroupList']['parameters']['query']>
type GroupFormBody = operations['AdminGroupCreate']['requestBody']['content']['application/json']
type DeviceGroupListQuery = NonNullable<operations['AdminDeviceGroupList']['parameters']['query']>
type DeviceGroupFormBody = operations['AdminDeviceGroupCreate']['requestBody']['content']['application/json']
type TagListQuery = NonNullable<operations['AdminTagList']['parameters']['query']>
type MyTagListQuery = NonNullable<operations['AdminMyTagList']['parameters']['query']>
type TagFormBody = operations['AdminTagCreate']['requestBody']['content']['application/json']

export const peerList = (query: PeerListQuery, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.GET('/admin/peer/list', { params: { query }, signal }), options)

export const peerDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/peer/detail/{id}', { params: { path: { id } }, signal }))

export const peerUpdate = (body: PeerFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/peer/update', { body, signal }))

export const peerRemove = (body: PeerFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/peer/delete', { body, signal }))

export const peerBatchDelete = (body: PeerBatchDeleteBody) =>
  adminRequest(signal => adminApi.POST('/admin/peer/batchDelete', { body, signal }))

export const peerStatus = (body: PeerStatusBody) =>
  adminRequest(signal => adminApi.POST('/admin/peer/status', { body, signal }))

export const peerAssign = (body: PeerAssignBody) =>
  adminRequest(signal => adminApi.POST('/admin/peer/assign', { body, signal }))

export const peerImport = (body: PeerImportBody) =>
  adminRequest(signal => adminApi.POST('/admin/peer/import', { body, signal }))

export const peerSimpleData = (body: PeerSimpleDataBody) =>
  adminRequest(signal => adminApi.POST('/admin/peer/simpleData', { body, signal }))

export const myPeerList = (query: MyPeerListQuery, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.GET('/admin/my/peer/list', { params: { query }, signal }), options)

export const myPeerRemove = (body: PeerFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/peer/delete', { body, signal }))

export const myPeerBatchDelete = (body: PeerBatchDeleteBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/peer/batchDelete', { body, signal }))

export const groupList = (query: GroupListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/group/list', { params: { query }, signal }))

export const groupDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/group/detail/{id}', { params: { path: { id } }, signal }))

export const groupCreate = (body: GroupFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/group/create', { body, signal }))

export const groupUpdate = (body: GroupFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/group/update', { body, signal }))

export const groupRemove = (body: GroupFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/group/delete', { body, signal }))

export const deviceGroupList = (query: DeviceGroupListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/device_group/list', { params: { query }, signal }))

export const deviceGroupDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/device_group/detail/{id}', { params: { path: { id } }, signal }))

export const deviceGroupCreate = (body: DeviceGroupFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/device_group/create', { body, signal }))

export const deviceGroupUpdate = (body: DeviceGroupFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/device_group/update', { body, signal }))

export const deviceGroupRemove = (body: DeviceGroupFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/device_group/delete', { body, signal }))

export const tagList = (query: TagListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/tag/list', { params: { query }, signal }))

export const tagDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/tag/detail/{id}', { params: { path: { id } }, signal }))

export const tagCreate = (body: TagFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/tag/create', { body, signal }))

export const tagUpdate = (body: TagFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/tag/update', { body, signal }))

export const tagRemove = (body: TagFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/tag/delete', { body, signal }))

export const myTagList = (query: MyTagListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/my/tag/list', { params: { query }, signal }))

export const myTagCreate = (body: TagFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/tag/create', { body, signal }))

export const myTagUpdate = (body: TagFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/tag/update', { body, signal }))

export const myTagRemove = (body: TagFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/tag/delete', { body, signal }))

// --- address books ----------------------------------------------------------
// Migrated from src/api/address_book.js, src/api/my/address_book.js,
// src/api/address_book_collection.js, src/api/my/address_book_collection.js,
// src/api/address_book_collection_rule.js and
// src/api/my/address_book_collection_rule.js. Every function resolves with the
// response envelope.

type AddressBookListQuery = NonNullable<operations['AdminAddressBookList']['parameters']['query']>
type AddressBookListQueryInput = Omit<AddressBookListQuery, 'user_id'> & {
  id?: string | number | null
  user_id?: number | null
  username?: string | null
  hostname?: string | null
  collection_id?: number | null
}
type MyAddressBookListQuery = NonNullable<operations['AdminMyAddressBookList']['parameters']['query']>
type MyAddressBookListQueryInput = Omit<MyAddressBookListQuery, 'user_id'> & {
  id?: string | number | null
  user_id?: number | null
  username?: string | null
  hostname?: string | null
  collection_id?: number | null
}
type AddressBookFormBody = operations['AdminAddressBookCreate']['requestBody']['content']['application/json']
type AddressBookFromPeersBody = operations['AdminAddressBookBatchCreateFromPeers']['requestBody']['content']['application/json']
type AddressBookShareBody = operations['AdminAddressBookShareByWebClient']['requestBody']['content']['application/json']
type AddressBookBatchUpdateTagsBody = operations['AdminMyAddressBookBatchUpdateTags']['requestBody']['content']['application/json']
type AddressBookCollectionListQuery = NonNullable<operations['AdminAddressBookCollectionList']['parameters']['query']>
type AddressBookCollectionListQueryInput = Omit<AddressBookCollectionListQuery, 'user_id'> & {
  name?: string | null
  user_id?: number | null
}
type MyAddressBookCollectionListQuery = NonNullable<operations['AdminMyAddressBookCollectionList']['parameters']['query']>
type MyAddressBookCollectionListQueryInput = MyAddressBookCollectionListQuery & {
  name?: string | null
}
type AddressBookCollectionBody = operations['AdminAddressBookCollectionCreate']['requestBody']['content']['application/json']
type AddressBookCollectionRuleListQuery = NonNullable<operations['AdminAddressBookCollectionRuleList']['parameters']['query']>
type AddressBookCollectionRuleListQueryInput = Omit<AddressBookCollectionRuleListQuery, 'collection_id'> & {
  collection_id?: number | null
}
type MyAddressBookCollectionRuleListQuery = NonNullable<operations['AdminMyAddressBookCollectionRuleList']['parameters']['query']>
type MyAddressBookCollectionRuleListQueryInput = Omit<MyAddressBookCollectionRuleListQuery, 'collection_id'> & {
  collection_id?: number | null
}
type AddressBookCollectionRuleBody = operations['AdminAddressBookCollectionRuleCreate']['requestBody']['content']['application/json']

export const addressBookList = (query: AddressBookListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/address_book/list', { params: { query: query as AddressBookListQuery }, signal }))

export const addressBookCreate = (body: AddressBookFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book/create', { body, signal }))

export const addressBookUpdate = (body: AddressBookFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book/update', { body, signal }))

export const addressBookRemove = (body: Partial<AddressBookFormBody>) =>
  adminRequest(signal => adminApi.POST('/admin/address_book/delete', { body: body as AddressBookFormBody, signal }))

export const addressBookBatchCreate = (body: AddressBookFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book/batchCreate', { body, signal }))

export const addressBookShareByWebClient = (body: AddressBookShareBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book/shareByWebClient', { body, signal }))

export const addressBookBatchCreateFromPeers = (body: AddressBookFromPeersBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book/batchCreateFromPeers', { body, signal }))

export const myAddressBookList = (query: MyAddressBookListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/my/address_book/list', { params: { query: query as MyAddressBookListQuery }, signal }))

export const myAddressBookBatchCreateFromPeers = (body: AddressBookFromPeersBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book/batchCreateFromPeers', { body, signal }))

export const myAddressBookBatchUpdateTags = (body: AddressBookBatchUpdateTagsBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book/batchUpdateTags', { body, signal }))

export const myAddressBookCreate = (body: AddressBookFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book/create', { body, signal }))

export const myAddressBookUpdate = (body: AddressBookFormBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book/update', { body, signal }))

export const myAddressBookRemove = (body: Partial<AddressBookFormBody>) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book/delete', { body: body as AddressBookFormBody, signal }))

export const addressBookCollectionList = (query: AddressBookCollectionListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/address_book_collection/list', { params: { query: query as AddressBookCollectionListQuery }, signal }))

export const addressBookCollectionDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/address_book_collection/detail/{id}', { params: { path: { id } }, signal }))

export const addressBookCollectionCreate = (body: AddressBookCollectionBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book_collection/create', { body, signal }))

export const addressBookCollectionUpdate = (body: AddressBookCollectionBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book_collection/update', { body, signal }))

export const addressBookCollectionRemove = (body: Partial<AddressBookCollectionBody>) =>
  adminRequest(signal => adminApi.POST('/admin/address_book_collection/delete', { body: body as AddressBookCollectionBody, signal }))

export const myAddressBookCollectionList = (query: MyAddressBookCollectionListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/my/address_book_collection/list', { params: { query }, signal }))

export const myAddressBookCollectionCreate = (body: AddressBookCollectionBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book_collection/create', { body, signal }))

export const myAddressBookCollectionUpdate = (body: AddressBookCollectionBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book_collection/update', { body, signal }))

export const myAddressBookCollectionRemove = (body: Partial<AddressBookCollectionBody>) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book_collection/delete', { body: body as AddressBookCollectionBody, signal }))

export const addressBookCollectionRuleList = (query: AddressBookCollectionRuleListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/address_book_collection_rule/list', { params: { query: query as AddressBookCollectionRuleListQuery }, signal }))

export const addressBookCollectionRuleDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/address_book_collection_rule/detail/{id}', { params: { path: { id } }, signal }))

export const addressBookCollectionRuleCreate = (body: AddressBookCollectionRuleBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book_collection_rule/create', { body, signal }))

export const addressBookCollectionRuleUpdate = (body: AddressBookCollectionRuleBody) =>
  adminRequest(signal => adminApi.POST('/admin/address_book_collection_rule/update', { body, signal }))

export const addressBookCollectionRuleRemove = (body: Partial<AddressBookCollectionRuleBody>) =>
  adminRequest(signal => adminApi.POST('/admin/address_book_collection_rule/delete', { body: body as AddressBookCollectionRuleBody, signal }))

export const myAddressBookCollectionRuleList = (query: MyAddressBookCollectionRuleListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/my/address_book_collection_rule/list', { params: { query: query as MyAddressBookCollectionRuleListQuery }, signal }))

export const myAddressBookCollectionRuleCreate = (body: AddressBookCollectionRuleBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book_collection_rule/create', { body, signal }))

export const myAddressBookCollectionRuleUpdate = (body: AddressBookCollectionRuleBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book_collection_rule/update', { body, signal }))

export const myAddressBookCollectionRuleRemove = (body: Partial<AddressBookCollectionRuleBody>) =>
  adminRequest(signal => adminApi.POST('/admin/my/address_book_collection_rule/delete', { body: body as AddressBookCollectionRuleBody, signal }))

// --- my login log -----------------------------------------------------------
// Migrated from src/api/my/login_log.js. Every function resolves with the
// response envelope.

type MyLoginLogQuery = NonNullable<operations['AdminMyLoginLogList']['parameters']['query']>

export const myLoginLogList = (query: MyLoginLogQuery) =>
  adminRequest(signal => adminApi.GET('/admin/my/login_log/list', {
    params: { query },
    signal,
  }))

export const myLoginLogRemove = (body: Partial<LoginLogDeleteBody>) =>
  adminRequest(signal => adminApi.POST('/admin/my/login_log/delete', { body: body as LoginLogDeleteBody, signal }))

export const myLoginLogBatchDelete = (body: LoginLogIds) =>
  adminRequest(signal => adminApi.POST('/admin/my/login_log/batchDelete', { body, signal }))

// --- share records ----------------------------------------------------------
// Migrated from src/api/share_record.js and src/api/my/share_record.js. Every
// function resolves with the response envelope.

type ShareRecordListQuery = NonNullable<operations['AdminShareRecordList']['parameters']['query']>
type MyShareRecordListQuery = NonNullable<operations['AdminMyShareRecordList']['parameters']['query']>
type ShareRecordDeleteBody = operations['AdminShareRecordDelete']['requestBody']['content']['application/json']
type ShareRecordBatchDeleteBody = operations['AdminShareRecordBatchDelete']['requestBody']['content']['application/json']

export const shareRecordList = (query: ShareRecordListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/share_record/list', {
    params: { query: historyRangeParams(query) },
    signal,
  }))

export const shareRecordRemove = (body: Partial<ShareRecordDeleteBody>) =>
  adminRequest(signal => adminApi.POST('/admin/share_record/delete', { body: body as ShareRecordDeleteBody, signal }))

export const shareRecordBatchDelete = (body: ShareRecordBatchDeleteBody) =>
  adminRequest(signal => adminApi.POST('/admin/share_record/batchDelete', { body, signal }))

export const myShareRecordList = (query: MyShareRecordListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/my/share_record/list', { params: { query }, signal }))

export const myShareRecordRemove = (body: Partial<ShareRecordDeleteBody>) =>
  adminRequest(signal => adminApi.POST('/admin/my/share_record/delete', { body: body as ShareRecordDeleteBody, signal }))

export const myShareRecordBatchDelete = (body: ShareRecordBatchDeleteBody) =>
  adminRequest(signal => adminApi.POST('/admin/my/share_record/batchDelete', { body, signal }))

// --- audit logs -------------------------------------------------------------
// Migrated from src/api/audit.js. Every function resolves with the response
// envelope.

type AuditConnListQuery = NonNullable<operations['AdminAuditConnList']['parameters']['query']>
// The list state clears a text filter with null; the query serializer drops it.
type AuditConnListQueryInput = Omit<AuditConnListQuery, 'peer_id' | 'from_peer'> & {
  peer_id?: string | null
  from_peer?: string | null
}
type AuditConnDeleteBody = operations['AdminAuditConnDelete']['requestBody']['content']['application/json']
type AuditConnBatchDeleteBody = operations['AdminAuditConnBatchDelete']['requestBody']['content']['application/json']
type AuditFileListQuery = NonNullable<operations['AdminAuditFileList']['parameters']['query']>
type AuditFileListQueryInput = Omit<AuditFileListQuery, 'peer_id' | 'from_peer'> & {
  peer_id?: string | null
  from_peer?: string | null
}
type AuditFileDeleteBody = operations['AdminAuditFileDelete']['requestBody']['content']['application/json']
type AuditFileBatchDeleteBody = operations['AdminAuditFileBatchDelete']['requestBody']['content']['application/json']

export const auditConnList = (query: AuditConnListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/audit_conn/list', {
    // The serializer drops null filters, which the generated query type omits.
    params: { query: historyRangeParams(query) as AuditConnListQuery },
    signal,
  }))

export const auditConnRemove = (body: Partial<AuditConnDeleteBody>) =>
  adminRequest(signal => adminApi.POST('/admin/audit_conn/delete', { body: body as AuditConnDeleteBody, signal }))

export const auditConnBatchDelete = (body: AuditConnBatchDeleteBody) =>
  adminRequest(signal => adminApi.POST('/admin/audit_conn/batchDelete', { body, signal }))

export const auditFileList = (query: AuditFileListQueryInput) =>
  adminRequest(signal => adminApi.GET('/admin/audit_file/list', {
    // The serializer drops null filters, which the generated query type omits.
    params: { query: historyRangeParams(query) as AuditFileListQuery },
    signal,
  }))

export const auditFileRemove = (body: Partial<AuditFileDeleteBody>) =>
  adminRequest(signal => adminApi.POST('/admin/audit_file/delete', { body: body as AuditFileDeleteBody, signal }))

export const auditFileBatchDelete = (body: AuditFileBatchDeleteBody) =>
  adminRequest(signal => adminApi.POST('/admin/audit_file/batchDelete', { body, signal }))

// --- server configuration & product settings --------------------------------
// Migrated from src/api/config.js. Every function resolves with the response
// envelope.

// Product writes are staged: keep the short timeout and the quiet error policy
// of the old productRequest helper, because the editor renders its own errors.
const productSettingOptions: AdminRequestOptions = {
  timeout: 5 * 1000,
  skipErrorMessage: true,
  skipAuthRedirect: true,
  useServerErrorMessage: true,
}

export const serverConfig = () =>
  adminRequest(signal => adminApi.GET('/admin/config/server', { signal }))

export const appConfig = () =>
  adminRequest(signal => adminApi.GET('/admin/config/app', { signal }))

export const adminConfig = () =>
  adminRequest(signal => adminApi.GET('/admin/config/admin', { signal }))

export const allConfig = () =>
  adminRequest(signal => adminApi.GET('/admin/config/all', { signal }))

// The Local IP picker shows one localized load error, so the shared toast is
// suppressed for this call only.
export const serverAddresses = () =>
  adminRequest(signal => adminApi.GET('/admin/config/server_addresses', { signal }), {
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })

export const productSettings = () =>
  adminRequest(signal => adminApi.GET('/admin/config/product_settings', { signal }), productSettingOptions)

type ProductSettingSaveBody = operations['AdminConfigProductSettingsSave']['requestBody']['content']['application/json']

export const saveProductSetting = (name: string, value: ProductSettingSaveBody['value']) =>
  adminRequest(signal => adminApi.POST('/admin/config/product_settings/save', {
    body: { name, value },
    signal,
  }), productSettingOptions)

export const resetProductSetting = (name: string) =>
  adminRequest(signal => adminApi.POST('/admin/config/product_settings/reset', {
    body: { name },
    signal,
  }), productSettingOptions)

export const applyProductSettings = () =>
  adminRequest(signal => adminApi.POST('/admin/config/product_settings/apply', { signal }), productSettingOptions)

export const connectionDiagnostics = () =>
  adminRequest(signal => adminApi.GET('/admin/config/connection_diagnostics', { signal }), {
    timeout: 6 * 1000,
    skipErrorMessage: true,
    skipAuthRedirect: true,
    useServerErrorMessage: true,
  })

// Upgrade discovery: the doctor report is read-only, and the update check
// reaches the published release manifest only when an administrator asks for
// it. The page renders both outcomes inline, so the shared toast is suppressed.
export const configDoctor = () =>
  adminRequest(signal => adminApi.GET('/admin/config/doctor', { signal }), {
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })

export const configUpdateCheck = () =>
  adminRequest(signal => adminApi.POST('/admin/config/update_check', { signal }), {
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })

// --- backup export ---------------------------------------------------------
// Migrated from src/api/backup.js. The backup page renders one scoped status
// for every outcome, so the shared toast is suppressed. A 403 here means a
// recent full login is required, not that the session is invalid: the page
// explains it inline and must not be reloaded to the login screen.
//
// No request timeout: the archive can hold every upload and build artifact,
// and a healthy export of a large deployment easily outlives the default.

type BackupPasswordBody = operations['AdminBackupDownloadEncrypted']['requestBody']['content']['application/json']

// parseAs keeps the ZIP bytes untouched, so the caller receives the archive
// together with the headers it needs for the filename and encryption flag.
type BackupArchive = { data: Blob; headers: Headers }

const backupRequestOptions: AdminRequestOptions = {
  skipErrorMessage: true,
  skipAuthRedirect: true,
  timeout: 0,
}

const backupArchive = (result: AdminResult<Blob>): AdminResult<BackupArchive> => ({
  ...result,
  data: result.response.ok && result.data
    ? { data: result.data, headers: result.response.headers }
    : undefined,
})

export const backupDownload = () =>
  adminRequest(async signal => backupArchive(
    await adminApi.GET('/admin/backup', { parseAs: 'blob', signal }),
  ), backupRequestOptions)

export const backupDownloadEncrypted = (body: BackupPasswordBody) =>
  adminRequest(async signal => backupArchive(
    await adminApi.POST('/admin/backup', { body, parseAs: 'blob', signal }),
  ), backupRequestOptions)

// --- custom builds & presets ------------------------------------------------
// Migrated from src/api/custom_client.js and src/api/custom_preset.js. Every
// function resolves with the response envelope, except the ZIP download, which
// keeps the response headers its caller needs.

type CustomBuildListQuery = NonNullable<operations['AdminCustomBuildList']['parameters']['query']>
type CustomBuildBody = operations['AdminCustomBuildCreate']['requestBody']['content']['application/json']
type CustomPresetListQuery = NonNullable<operations['AdminCustomPresetList']['parameters']['query']>
type CustomPresetBody = operations['AdminCustomPresetCreate']['requestBody']['content']['application/json']

// The caller checks the content type and derives the archive filename from the
// headers, so the download resolves with both the blob and the Headers.
type CustomBuildDownload = { data: Blob; headers: Headers }

export const customBuildList = (query: CustomBuildListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/custom_build/list', { params: { query }, signal }))

export const customBuildCreate = (body: CustomBuildBody) =>
  adminRequest(signal => adminApi.POST('/admin/custom_build/create', { body, signal }), {
    useServerErrorMessage: true,
  })

export const customBuildRemove = (body: Partial<CustomBuildBody>) =>
  adminRequest(signal => adminApi.POST('/admin/custom_build/delete', {
    body: body as CustomBuildBody,
    signal,
  }))

// parseAs keeps the ZIP bytes untouched. A JSON envelope with HTTP 200 is
// rejected by the runtime before it can be saved as a .zip file.
export const customBuildDownload = (id: number) =>
  adminRequest<CustomBuildDownload>(async signal => {
    const result = await adminApi.GET('/admin/custom_build/download/{id}', {
      params: { path: { id } },
      parseAs: 'blob',
      signal,
    })
    return {
      ...result,
      data: result.response.ok && result.data
        ? { data: result.data as Blob, headers: result.response.headers }
        : undefined,
    }
  }, { useServerErrorMessage: true })

export const customBuildVersions = () =>
  adminRequest(signal => adminApi.GET('/admin/custom_build/versions', { signal }), {
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })

export const customPresetList = (query: CustomPresetListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/custom_preset/list', { params: { query }, signal }))

export const customPresetDetail = (id: number) =>
  adminRequest(signal => adminApi.GET('/admin/custom_preset/detail/{id}', {
    params: { path: { id } },
    signal,
  }))

export const customPresetCreate = (body: CustomPresetBody) =>
  adminRequest(signal => adminApi.POST('/admin/custom_preset/create', {
    body,
    signal,
  }), { useServerErrorMessage: true })

export const customPresetUpdate = (body: CustomPresetBody) =>
  adminRequest(signal => adminApi.POST('/admin/custom_preset/update', { body, signal }))

export const customPresetRemove = (body: Partial<CustomPresetBody>) =>
  adminRequest(signal => adminApi.POST('/admin/custom_preset/delete', {
    body: body as CustomPresetBody,
    signal,
  }))

// --- GitHub build configuration ---------------------------------------------
// Migrated from src/api/github_build_config.js. The page renders the bounded
// server message inline, so every call suppresses the shared toast.

type GithubBuildConfigBody = operations['AdminGithubBuildConfigSave']['requestBody']['content']['application/json']

const githubBuildOptions: AdminRequestOptions = { skipErrorMessage: true, useServerErrorMessage: true }

export const githubBuildConfigGet = () =>
  adminRequest(signal => adminApi.GET('/admin/github_build_config/get', { signal }), githubBuildOptions)

export const githubBuildConfigSave = (body: GithubBuildConfigBody) =>
  adminRequest(signal => adminApi.POST('/admin/github_build_config/save', { body, signal }), githubBuildOptions)

export const githubBuildWorkflowTags = () =>
  adminRequest(signal => adminApi.GET('/admin/github_build_config/workflow_tags', { signal }), githubBuildOptions)

export const githubBuildApproveWorkflowRef = (workflowTag: string) =>
  adminRequest(signal => adminApi.POST('/admin/github_build_config/approve_workflow_ref', {
    body: { confirm: true, workflow_tag: workflowTag },
    signal,
  }), githubBuildOptions)

export const githubBuildGenerateKey = () =>
  adminRequest(signal => adminApi.POST('/admin/github_build_config/generate_key', { signal }), githubBuildOptions)

export const githubBuildTest = () =>
  adminRequest(signal => adminApi.POST('/admin/github_build_config/test', { signal }), githubBuildOptions)

export const githubBuildSyncSecret = () =>
  adminRequest(signal => adminApi.POST('/admin/github_build_config/sync_secret', { signal }), githubBuildOptions)

// confirm=true starts a real Actions build (it spends Action minutes), not a
// cheap check.
export const githubBuildDispatchTest = () =>
  adminRequest(signal => adminApi.POST('/admin/github_build_config/dispatch_test', {
    body: { confirm: true },
    signal,
  }), githubBuildOptions)

// --- server commands --------------------------------------------------------
// Migrated from src/api/rustdesk.js. Each call accepts the request options its
// caller needs.

type RustdeskCmdListQuery = NonNullable<operations['AdminRustdeskCmdList']['parameters']['query']>
type RustdeskCmdBody = operations['AdminRustdeskCmdCreate']['requestBody']['content']['application/json']
type RustdeskSendBody = operations['AdminRustdeskSendCmd']['requestBody']['content']['application/json']

export const rustdeskCmdList = (query: RustdeskCmdListQuery, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.GET('/admin/rustdesk/cmdList', { params: { query }, signal }), options)

export const rustdeskCmdCreate = (body: RustdeskCmdBody, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.POST('/admin/rustdesk/cmdCreate', { body, signal }), options)

export const rustdeskCmdUpdate = (body: RustdeskCmdBody, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.POST('/admin/rustdesk/cmdUpdate', { body, signal }), options)

export const rustdeskCmdRemove = (body: RustdeskCmdBody, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.POST('/admin/rustdesk/cmdDelete', { body, signal }), options)

export const rustdeskSendCmd = (body: RustdeskSendBody, options: AdminRequestOptions = {}) =>
  adminRequest(signal => adminApi.POST('/admin/rustdesk/sendCmd', { body, signal }), options)

// --- access control, device tokens, licensing & metrics ---------------------
// Migrated from src/api/access.js, src/api/device_token.js, src/api/license.js
// and src/api/metrics.js. Every function resolves with the response envelope.

type AccessPolicyUpdateBody = operations['AdminAccessPolicyUpdate']['requestBody']['content']['application/json']
type AccessUserGroupRuleListQuery = NonNullable<operations['AdminAccessUserGroupRuleList']['parameters']['query']>
type AccessUserGroupRuleCreateBody = operations['AdminAccessUserGroupRuleCreate']['requestBody']['content']['application/json']
type AccessDeviceGroupGrantListQuery = NonNullable<operations['AdminAccessDeviceGroupGrantList']['parameters']['query']>
type AccessDeviceGroupGrantCreateBody = operations['AdminAccessDeviceGroupGrantCreate']['requestBody']['content']['application/json']
type AccessReportQuery = NonNullable<operations['AdminAccessReport']['parameters']['query']>
type DeviceTokenListQuery = NonNullable<operations['AdminDeviceTokenList']['parameters']['query']>
type DeviceTokenCreateBody = operations['AdminDeviceTokenCreate']['requestBody']['content']['application/json']
type MetricsQuery = NonNullable<operations['AdminMetrics']['parameters']['query']>

export const accessPolicy = () =>
  adminRequest(signal => adminApi.GET('/admin/access/policy', { signal }))

export const accessPolicyUpdate = (body: AccessPolicyUpdateBody) =>
  adminRequest(signal => adminApi.POST('/admin/access/policy', { body, signal }))

export const accessPolicyReset = () =>
  adminRequest(signal => adminApi.POST('/admin/access/policy/reset', { signal }))

export const accessUserGroupRuleList = (query: AccessUserGroupRuleListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/access/user_group_rule/list', { params: { query }, signal }))

export const accessUserGroupRuleCreate = (body: AccessUserGroupRuleCreateBody) =>
  adminRequest(signal => adminApi.POST('/admin/access/user_group_rule/create', { body, signal }))

// A delete or revoke names one row: the id is the natural argument, and the
// single-field form object the API requires is built here at the wire boundary.
export const accessUserGroupRuleDelete = (id: number) =>
  adminRequest(signal => adminApi.POST('/admin/access/user_group_rule/delete', { body: { id }, signal }))

export const accessDeviceGroupGrantList = (query: AccessDeviceGroupGrantListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/access/device_group_grant/list', { params: { query }, signal }))

export const accessDeviceGroupGrantCreate = (body: AccessDeviceGroupGrantCreateBody) =>
  adminRequest(signal => adminApi.POST('/admin/access/device_group_grant/create', { body, signal }))

export const accessDeviceGroupGrantDelete = (id: number) =>
  adminRequest(signal => adminApi.POST('/admin/access/device_group_grant/delete', { body: { id }, signal }))

// The HBBS MUST_LOGIN read can fail with HTTP 503; the caller renders an error
// state from the server message, never a zero-filled report.
export const accessReport = (query: AccessReportQuery) =>
  adminRequest(signal => adminApi.GET('/admin/access/report', { params: { query }, signal }), {
    useServerErrorMessage: true,
  })

export const deviceTokenList = (query: DeviceTokenListQuery) =>
  adminRequest(signal => adminApi.GET('/admin/device_token/list', { params: { query }, signal }))

// The response carries the only copy of the secret; it is never stored.
export const deviceTokenCreate = (body: DeviceTokenCreateBody) =>
  adminRequest(signal => adminApi.POST('/admin/device_token/create', { body, signal }))

export const deviceTokenRevoke = (id: number) =>
  adminRequest(signal => adminApi.POST('/admin/device_token/revoke', { body: { id }, signal }))

// Commercial activation API. The status payload is secret-free (no artifact,
// signature or public keys), and each call renders the bounded server message.
const licenseRequestOptions: AdminRequestOptions = { skipErrorMessage: true, useServerErrorMessage: true }

export const licenseStatus = () =>
  adminRequest(signal => adminApi.GET('/admin/license/status', { signal }), licenseRequestOptions)

export const licenseImport = (artifact: string) =>
  adminRequest(signal => adminApi.POST('/admin/license/import', { body: { artifact }, signal }), licenseRequestOptions)

export const licenseProfileUpdate = (profile: string, confirm?: boolean) =>
  adminRequest(signal => adminApi.POST('/admin/license/profile', {
    body: { profile, confirm },
    signal,
  }), licenseRequestOptions)

export const licenseRevoke = () =>
  adminRequest(signal => adminApi.POST('/admin/license/revoke', { body: { confirm: true }, signal }), licenseRequestOptions)

// Lowers the persisted clock watermark after a forward clock error. The UI asks
// for confirmation first; the license itself is never changed.
export const licenseResetClock = () =>
  adminRequest(signal => adminApi.POST('/admin/license/reset-clock', { body: { confirm: true }, signal }), licenseRequestOptions)

// Admin-only observability snapshot. The Prometheus text form is intentionally
// not consumed by the admin UI.
export const serverMetrics = (query?: MetricsQuery) =>
  adminRequest(signal => adminApi.GET('/admin/metrics', { params: { query }, signal }), licenseRequestOptions)

// --- organization portal (U1 context/cache reads) ---------------------------
// OrgGuard 403 responses are context outcomes, not an invalid admin session:
// skip the login reload and let the org context gate or caller localize errors.
// Only a global administrator sends ?org_id=N; organization principals omit it.

type OrgCurrentQuery = NonNullable<operations['AdminOrgCurrent']['parameters']['query']>
type OrgDashboardQuery = NonNullable<operations['AdminOrgDashboard']['parameters']['query']>
type OrgLicenseQuery = NonNullable<operations['AdminOrgLicense']['parameters']['query']>
type OrganizationListQuery = NonNullable<operations['AdminOrganizationList']['parameters']['query']>
type OrganizationCreateBody = operations['AdminOrganizationCreate']['requestBody']['content']['application/json']
type OrganizationUpdateBody = operations['AdminOrganizationUpdate']['requestBody']['content']['application/json']
type OrganizationDisableBody = operations['AdminOrganizationDisable']['requestBody']['content']['application/json']
type OrganizationDeleteBody = operations['AdminOrganizationDelete']['requestBody']['content']['application/json']

const orgRequestOptions: AdminRequestOptions = {
  skipAuthRedirect: true,
  skipErrorMessage: true,
}

const requireGlobalAdminStore = () => {
  const orgStore = useOrgStore(pinia)
  if (!orgStore.isGlobalAdmin) throw new OrgAdminRequiredError()
  return orgStore
}

const orgScopeQuery = (): OrgCurrentQuery => {
  const orgStore = useOrgStore(pinia)
  return orgScopeQueryFor(orgStore.isGlobalAdmin, orgStore.selectedOrgId)
}

export const orgCurrent = async (options: AdminRequestOptions = {}) => {
  const query: OrgCurrentQuery = orgScopeQuery()
  return adminRequest(signal => adminApi.GET('/admin/org/current', {
    params: { query },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgDashboard = async (options: AdminRequestOptions = {}) => {
  const query: OrgDashboardQuery = orgScopeQuery()
  return adminRequest(signal => adminApi.GET('/admin/org/dashboard', {
    params: { query },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgLicense = async (options: AdminRequestOptions = {}) => {
  const query: OrgLicenseQuery = orgScopeQuery()
  return adminRequest(signal => adminApi.GET('/admin/org/license', {
    params: { query },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const organizationList = async (
  query: OrganizationListQuery = {},
  options: AdminRequestOptions = {},
) => {
  requireGlobalAdminStore()
  return adminRequest(signal => adminApi.GET('/admin/organization/list', {
    params: { query },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const organizationDetail = async (id: number, options: AdminRequestOptions = {}) => {
  requireGlobalAdminStore()
  return adminRequest(signal => adminApi.GET('/admin/organization/detail/{id}', {
    params: { path: { id } },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const organizationCreate = async (body: OrganizationCreateBody, options: AdminRequestOptions = {}) => {
  requireGlobalAdminStore()
  return adminRequest(signal => adminApi.POST('/admin/organization/create', { body, signal }), {
    ...orgRequestOptions,
    ...options,
  })
}

export const organizationUpdate = async (body: OrganizationUpdateBody, options: AdminRequestOptions = {}) => {
  requireGlobalAdminStore()
  return adminRequest(signal => adminApi.POST('/admin/organization/update', { body, signal }), {
    ...orgRequestOptions,
    ...options,
  })
}

export const organizationDisable = async (body: OrganizationDisableBody, options: AdminRequestOptions = {}) => {
  requireGlobalAdminStore()
  return adminRequest(signal => adminApi.POST('/admin/organization/disable', { body, signal }), {
    ...orgRequestOptions,
    ...options,
  })
}

export const organizationDelete = async (body: OrganizationDeleteBody, options: AdminRequestOptions = {}) => {
  requireGlobalAdminStore()
  return adminRequest(signal => adminApi.POST('/admin/organization/delete', { body, signal }), {
    ...orgRequestOptions,
    ...options,
  })
}

// --- organization portal (U3 user management + group directory) ------------
// Every org wrapper uses the same scoped query policy as the U1 reads: only a
// global administrator sends ?org_id=N, organization principals always omit it,
// and org 403 responses stay local so the org context gate owns the session decision.

type OrgUsersQuery = NonNullable<operations['AdminOrgUsers']['parameters']['query']>
type OrgUserDetailQuery = NonNullable<operations['AdminOrgUsersDetail']['parameters']['query']>
type OrgGroupListQuery = NonNullable<operations['AdminOrgGroupList']['parameters']['query']>
type OrgUserCreateBody = operations['AdminOrgUsersCreate']['requestBody']['content']['application/json']
type OrgUserUpdateBody = operations['AdminOrgUsersUpdate']['requestBody']['content']['application/json']
type OrgUserStatusBody = operations['AdminOrgUsersStatus']['requestBody']['content']['application/json']
type OrgUserDeleteBody = operations['AdminOrgUsersDelete']['requestBody']['content']['application/json']
type OrgUserPasswordBody = operations['AdminOrgUsersChangePwd']['requestBody']['content']['application/json']

const orgScopedQuery = <T extends object>(extra?: T) => {
  const orgStore = useOrgStore(pinia)
  return orgScopeQueryFor(orgStore.isGlobalAdmin, orgStore.selectedOrgId, extra)
}

export const orgUsers = async (query: OrgUsersQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/users', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgUserDetail = async (id: number, options: AdminRequestOptions = {}) => {
  const query: OrgUserDetailQuery = orgScopedQuery()
  return adminRequest(signal => adminApi.GET('/admin/org/users/detail/{id}', {
    params: { path: { id }, query },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgUserCreate = async (body: OrgUserCreateBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/users/create', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgUserUpdate = async (body: OrgUserUpdateBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/users/update', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgUserUpdateStatus = async (body: OrgUserStatusBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/users/status', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgUserDelete = async (body: OrgUserDeleteBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/users/delete', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgUserChangePwd = async (body: OrgUserPasswordBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/users/changePwd', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgGroupList = async (query: OrgGroupListQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/group/list', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}

// --- organization portal (U4 devices + device groups) -----------------------
// Same scoped query policy as the U3 wrappers: only a global administrator
// sends ?org_id=N, organization principals always omit it, and org errors stay
// local so the org context gate owns the session decision.

type OrgPeerListQuery = NonNullable<operations['AdminOrgPeerList']['parameters']['query']>
type OrgPeerDetailQuery = NonNullable<operations['AdminOrgPeerDetail']['parameters']['query']>
type OrgPeerStatusBody = operations['AdminOrgPeerStatus']['requestBody']['content']['application/json']
type OrgPeerAssignBody = operations['AdminOrgPeerAssign']['requestBody']['content']['application/json']
type OrgPeerDeleteBody = operations['AdminOrgPeerDelete']['requestBody']['content']['application/json']
type OrgDeviceGroupListQuery = NonNullable<operations['AdminOrgDeviceGroupList']['parameters']['query']>
type OrgDeviceGroupDetailQuery = NonNullable<operations['AdminOrgDeviceGroupDetail']['parameters']['query']>
type OrgDeviceGroupCreateBody = operations['AdminOrgDeviceGroupCreate']['requestBody']['content']['application/json']
type OrgDeviceGroupUpdateBody = operations['AdminOrgDeviceGroupUpdate']['requestBody']['content']['application/json']
type OrgDeviceGroupDeleteBody = operations['AdminOrgDeviceGroupDelete']['requestBody']['content']['application/json']

export const orgPeerList = async (query: OrgPeerListQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/peer/list', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgPeerDetail = async (id: number, options: AdminRequestOptions = {}) => {
  const query: OrgPeerDetailQuery = orgScopedQuery()
  return adminRequest(signal => adminApi.GET('/admin/org/peer/detail/{id}', {
    params: { path: { id }, query },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgPeerStatus = async (body: OrgPeerStatusBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/peer/status', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgPeerAssign = async (body: OrgPeerAssignBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/peer/assign', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgPeerDelete = async (body: OrgPeerDeleteBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/peer/delete', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgDeviceGroupList = async (query: OrgDeviceGroupListQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/device_group/list', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgDeviceGroupDetail = async (id: number, options: AdminRequestOptions = {}) => {
  const query: OrgDeviceGroupDetailQuery = orgScopedQuery()
  return adminRequest(signal => adminApi.GET('/admin/org/device_group/detail/{id}', {
    params: { path: { id }, query },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgDeviceGroupCreate = async (body: OrgDeviceGroupCreateBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/device_group/create', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgDeviceGroupUpdate = async (body: OrgDeviceGroupUpdateBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/device_group/update', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgDeviceGroupDelete = async (body: OrgDeviceGroupDeleteBody, options: AdminRequestOptions = {}) => {
  const query = orgScopedQuery()
  return adminRequest(signal => adminApi.POST('/admin/org/device_group/delete', {
    params: { query },
    body,
    signal,
  }), { ...orgRequestOptions, ...options })
}

// --- organization portal (U5 read-only audit) -------------------------------
// Read-only wrappers reuse the same scoped query policy: only a global
// administrator sends ?org_id=N, organization principals omit it, and failures stay local.

type OrgLoginLogListQuery = NonNullable<operations['AdminOrgLoginLogList']['parameters']['query']>
type OrgAuditConnListQuery = NonNullable<operations['AdminOrgAuditConnList']['parameters']['query']>
type OrgAuditFileListQuery = NonNullable<operations['AdminOrgAuditFileList']['parameters']['query']>
type OrgServerAuditListQuery = NonNullable<operations['AdminOrgServerAuditList']['parameters']['query']>

export const orgLoginLogList = async (query: OrgLoginLogListQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/login_log/list', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgAuditConnList = async (query: OrgAuditConnListQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/audit_conn/list', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgAuditFileList = async (query: OrgAuditFileListQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/audit_file/list', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}

export const orgServerAuditList = async (query: OrgServerAuditListQuery = {}, options: AdminRequestOptions = {}) => {
  const scoped = orgScopedQuery(query)
  return adminRequest(signal => adminApi.GET('/admin/org/server_audit/list', {
    params: { query: scoped },
    signal,
  }), { ...orgRequestOptions, ...options })
}
