// Tab identity and field membership for the custom client builder form.
// Kept outside the SFC so the template's tab panes, the per-field routing and
// the tests can share one source of truth instead of copying the structure.
export type BuilderTabName = 'client' | 'connection' | 'security' | 'interface' | 'branding'

export interface BuilderTab {
  name: BuilderTabName
  labelKey: string
}

export const BUILDER_TABS: BuilderTab[] = [
  { name: 'client', labelKey: 'BuilderTabClient' },
  { name: 'connection', labelKey: 'CustomServer' },
  { name: 'security', labelKey: 'Security' },
  { name: 'interface', labelKey: 'BuilderGroupInterface' },
  { name: 'branding', labelKey: 'Branding' },
]

// Every FORM_DEFAULTS key belongs to exactly one tab. The entry order is the
// canonical visual field order (tab order, then position within the tab), and
// focusFirstInvalid follows it to reveal the tab holding a field before
// focusing that field.
export const FIELD_TAB: Record<string, BuilderTabName> = {
  // Client
  platform: 'client',
  version: 'client',
  app_name: 'client',
  company_name: 'client',
  download_url: 'client',
  website_url: 'client',
  privacy_policy_url: 'client',
  // Connection
  server_ip: 'connection',
  key: 'connection',
  api_server: 'connection',
  relay_server: 'connection',
  // Security
  pass_approve_mode: 'security',
  permanent_password: 'security',
  direction: 'security',
  deny_lan: 'security',
  enable_direct_ip: 'security',
  auto_close: 'security',
  hide_cm: 'security',
  permissions_type: 'security',
  enable_keyboard: 'security',
  enable_clipboard: 'security',
  enable_file_transfer: 'security',
  enable_audio: 'security',
  enable_tcp: 'security',
  enable_remote_restart: 'security',
  enable_recording: 'security',
  enable_blocking_input: 'security',
  enable_remote_modi: 'security',
  enable_printer: 'security',
  enable_camera: 'security',
  enable_terminal: 'security',
  one_way_clipboard_redirection: 'security',
  one_way_file_transfer: 'security',
  allow_logon_screen_password: 'security',
  disable_change_id: 'security',
  disable_change_permanent_password: 'security',
  // Interface
  theme: 'interface',
  remove_wallpaper: 'interface',
  hide_powered_by: 'interface',
  hide_help_cards: 'interface',
  hide_username_on_card: 'interface',
  main_window_always_on_top: 'interface',
  hide_account_password_login: 'interface',
  hide_general_settings: 'interface',
  hide_security_settings: 'interface',
  hide_network_settings: 'interface',
  hide_server_settings: 'interface',
  hide_proxy_settings: 'interface',
  hide_remote_printer_settings: 'interface',
  hide_websocket_settings: 'interface',
  hide_stop_service: 'interface',
  cycle_monitor: 'interface',
  x_offline: 'interface',
  remove_new_version_notif: 'interface',
  android_app_id: 'interface',
  // Branding
  app_icon_url: 'branding',
  app_logo_url: 'branding',
  privacy_screen_url: 'branding',
}
