// Explicit product UI vocabulary. Do not generate forms from arbitrary API keys.
export const settingGroups = [
  { title: 'ProductGeneral', help: 'ProductGeneralHelp', fields: [
    { name: 'admin.title', label: 'ConfigTitle', type: 'text', help: 'ProductTitleHelp' },
    { name: 'app.web-client', label: 'ConfigWebClient', type: 'flag', help: 'ProductWebClientHelp' },
  ] },
  { title: 'ProductConnection', help: 'ProductConnectionHelp', fields: [
    { name: 'rustdesk.id-server', label: 'ProductIdEndpoint', type: 'text', help: 'ProductIdHelp' },
    { name: 'rustdesk.relay-server', label: 'ProductRelayEndpoint', type: 'text', help: 'ProductRelayHelp' },
    { name: 'rustdesk.api-server', label: 'ProductApiEndpoint', type: 'text', help: 'ProductApiHelp' },
    { name: 'rustdesk.ws-proxy', label: 'ProductWebsocketMode', type: 'gateway', help: 'ProductGatewayHelp' },
    { name: 'rustdesk.ws-host', label: 'ProductDirectWebsocket', type: 'text', help: 'ProductDirectWebsocketHelp', visible: drafts => drafts['rustdesk.ws-proxy'] === false },
    { name: 'gin.trust-proxy', label: 'ProductTrustedProxies', type: 'text', help: 'ProductTrustedProxiesHelp' },
  ] },
  { title: 'ProductSecurity', help: 'ProductSecurityHelp', fields: [
    { name: 'app.register', label: 'ProductRegistration', type: 'switch', help: 'ProductRegistrationHelp' },
    { name: 'app.require-admin-mfa', label: 'ProductAdminMFA', type: 'switch', help: 'ProductAdminMFAHelp' },
    { name: 'app.captcha-threshold', label: 'ProductCaptcha', type: 'number', min: -1, help: 'ProductCaptchaHelp' },
    { name: 'app.ban-threshold', label: 'ProductBan', type: 'number', min: 0, help: 'ProductBanHelp' },
    { name: 'app.token-expire', label: 'ProductSessionMinutes', type: 'duration', min: 1, help: 'ProductSessionHelp' },
  ] },
  { title: 'ProductIntegrations', help: 'ProductIntegrationsHelp', fields: [
    { name: 'proxy.enable', label: 'ProductOutgoingProxy', type: 'switch', help: 'ProductOutgoingProxyHelp' },
    { name: 'proxy.host', label: 'ProductProxyAddress', type: 'text', help: 'ProductProxyAddressHelp', visible: drafts => drafts['proxy.enable'] === true },
  ] },
  { title: 'ProductBuilder', help: 'ProductBuilderHelp', fields: [
    { name: 'rustdesk.public-id-server', label: 'ProductPublicId', type: 'text', help: 'ProductOptionalAddress' },
    { name: 'rustdesk.public-relay-server', label: 'ProductPublicRelay', type: 'text', help: 'ProductOptionalAddress' },
    { name: 'rustdesk.public-api-server', label: 'ProductPublicApi', type: 'text', help: 'ProductPublicApiHelp' },
  ] },
]

export const settingFields = settingGroups.flatMap(group => group.fields)
export const sourceLabels = {
  override: 'ProductSourceOverride',
  env: 'ProductSourceEnv',
  default: 'ProductSourceDefault',
  deployment: 'ProductSourceLocked',
}

const durationUnits = { h: 60, m: 1, s: 1 / 60, ms: 1 / 60000, 'µs': 1 / 60000000, ns: 1 / 60000000000 }
export function durationMinutes (value) {
  if (typeof value !== 'string') return undefined
  const pieces = [...value.matchAll(/(\d+(?:\.\d+)?)(ms|µs|ns|h|m|s)/g)]
  if (pieces.map(part => part[0]).join('') !== value) return undefined
  return pieces.reduce((sum, part) => sum + Number(part[1]) * durationUnits[part[2]], 0)
}
export function draftValue (field, row) {
  if (row.redacted) return null
  return field.type === 'duration' ? durationMinutes(row.desired) : row.desired
}
export function requestValue (field, value) {
  return field.type === 'duration' ? String(value) + 'm' : value
}
export function isDirty (field, row, drafts) {
  return !!row && !row.locked && !Object.is(drafts[field.name], draftValue(field, row))
}
export function validDraft (field, value) {
  if (field.type === 'duration') return Number.isInteger(value) && value >= 1 && value <= 525600
  if (field.type === 'number') return Number.isInteger(value) && value >= field.min && value <= 1000000
  if (field.type === 'flag') return value === 0 || value === 1
  if (field.type === 'switch' || field.type === 'gateway') return typeof value === 'boolean'
  return typeof value === 'string'
}
export function visibleField (field, row, drafts) {
  return !!row && (!field.visible || field.visible(drafts) || row.pending || isDirty(field, row, drafts))
}
