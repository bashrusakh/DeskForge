import { defineStore, acceptHMRUpdate } from 'pinia'
import logo from '@/assets/logo.png'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import en from 'element-plus/es/locale/lang/en'
import ruBase from 'element-plus/es/locale/lang/ru'
import { adminConfig, appConfig, serverConfig } from '@/api/client'
import { readServerIdentity } from '@/utils/serverIdentity.ts'
import { readDisplayTimezone, writeDisplayTimezone } from '@/utils/displayTime.ts'
import type { AdminConfig, AppConfig, RustdeskConfig, ServerIdentity } from '@/types/api'

const SIDEBAR_WIDTH = '240px'
const RU_SIDEBAR_WIDTH = '264px'
// Element Plus 2.14 ru locale leaves the dialog and messagebox close labels in English; override without mutating the shared import.
const ru = {
  ...ruBase,
  el: {
    ...ruBase.el,
    dialog: { ...ruBase.el.dialog, close: 'Закрыть это диалоговое окно' },
    messagebox: { ...ruBase.el.messagebox, close: 'Закрыть это диалоговое окно' },
    table: { ...ruBase.el.table, sortLabel: 'Сортировать по {column}' },
  },
}
type LangEntry = { name: string; value: unknown; sideBarWidth: string }
const langs: Record<string, LangEntry> = {
  'zh-CN': { name: '中文', value: zhCn, sideBarWidth: SIDEBAR_WIDTH },
  'en': { name: 'English', value: en, sideBarWidth: SIDEBAR_WIDTH },
  'ru': { name: 'Русский', value: ru, sideBarWidth: RU_SIDEBAR_WIDTH },
}

function applyDocumentLang (lang: string) {
  if (typeof document === 'undefined') return
  document.documentElement.lang = langs[lang] ? lang : 'en'
}
const defaultLang = localStorage.getItem('lang') || 'en'
const defaultThemeMode = localStorage.getItem('theme-mode') || 'auto'
const defaultDisplayTimezone = readDisplayTimezone()
const systemTheme = window.matchMedia('(prefers-color-scheme: dark)')
const mobileViewport = window.matchMedia('(max-width: 768px)')

function resolveTheme (mode: string) {
  return mode === 'auto' ? (systemTheme.matches ? 'dark' : 'light') : mode
}

function applyTheme (mode: string) {
  const theme = resolveTheme(mode)
  document.documentElement.dataset.theme = mode
  document.documentElement.classList.toggle('dark', theme === 'dark')
}

type AppSetting = {
  title: string
  hello: string
  sideIsCollapse: boolean
  isMobile: boolean
  mobileMenuOpen: boolean
  themeMode: string
  displayTimezone: string
  logo: string
  langs: Record<string, LangEntry>
  lang: string
  locale: LangEntry
  appConfig: AppConfig
  serverIdentity: ServerIdentity
  rustdeskConfig: RustdeskConfig
}

type AppState = { setting: AppSetting }

export const useAppStore = defineStore('App', {
  state: (): AppState => ({
    setting: {
      title: 'DeskForge Admin',
      hello: '',
      sideIsCollapse: false,
      isMobile: mobileViewport.matches,
      mobileMenuOpen: false,
      themeMode: defaultThemeMode,
      displayTimezone: defaultDisplayTimezone,
      logo,
      langs: langs,
      lang: defaultLang,
      locale: langs[defaultLang] ? langs[defaultLang] : langs['en'],
      appConfig: {
        web_client: null,
        show_swagger: 0,
      },
      // Public admin config identity: loading until the pre-auth request settles.
      serverIdentity: {
        version: '',
        commit: '',
        beta: false,
        state: 'loading',
      },
      rustdeskConfig: {
        'id_server': '',
        'key': '',
        'relay_server': '',
        'api_server': '',
      },
    },
  }),

  actions: {
    initViewport () {
      this.setting.isMobile = mobileViewport.matches
      mobileViewport.addEventListener('change', (event) => {
        this.setting.isMobile = event.matches
        if (!event.matches) {
          this.setting.mobileMenuOpen = false
        }
      })
    },
    initTheme () {
      applyTheme(this.setting.themeMode)
      systemTheme.addEventListener('change', () => {
        if (this.setting.themeMode === 'auto') {
          applyTheme('auto')
        }
      })
    },
    setThemeMode (mode: string) {
      this.setting.themeMode = mode
      localStorage.setItem('theme-mode', mode)
      applyTheme(mode)
    },
    setDisplayTimezone (timezone: string) {
      this.setting.displayTimezone = writeDisplayTimezone(timezone)
    },
    sideCollapse () {
      this.setting.sideIsCollapse = !this.setting.sideIsCollapse
    },
    toggleNavigation () {
      if (this.setting.isMobile) {
        this.setting.mobileMenuOpen = !this.setting.mobileMenuOpen
      } else {
        this.sideCollapse()
      }
    },
    closeMobileMenu () {
      this.setting.mobileMenuOpen = false
    },
    initLang () {
      applyDocumentLang(this.setting.lang)
    },
    setLang (lang: string) {
      this.setting.lang = lang
      this.setting.locale = langs[lang]
      localStorage.setItem('lang', lang)
      applyDocumentLang(lang)
    },
    changeLang (v: string) {
      this.setLang(v)
    },
    loadConfig () {
      this.getAppConfig()
      this.getAdminConfig()
      this.loadRustdeskConfig()
    },
    getAppConfig () {
      this.setting.appConfig.show_swagger = 0
      return appConfig().then(res => {
        this.setting.appConfig = (res.data as AppConfig) || { web_client: null, show_swagger: 0 }
      }).catch(() => {
        this.setting.appConfig = { web_client: null, show_swagger: 0 }
      })
    },
    getAdminConfig () {
      return adminConfig().then(res => {
        const data = res.data as AdminConfig
        this.replaceAdminTitle(data.title)
        this.setting.hello = data.hello
        this.setting.serverIdentity = readServerIdentity(data)
      }).catch(err => {
        // Keep a previously loaded identity; only report a failure while unknown.
        const identity = this.setting?.serverIdentity
        if (identity && identity.state !== 'ready') identity.state = 'error'
        // Bounded diagnostic: a raw request error can carry the api-token.
        console.warn('Failed to load admin config:', err?.message || String(err))
      })
    },
    replaceAdminTitle (newTitle: string) {
      document.title = document.title.replace(`- ${this.setting.title}`, `- ${newTitle}`)
      this.setting.title = newTitle
    },
    async loadRustdeskConfig () {
      const res = await serverConfig().catch((): false => false)
      if (!res || !res.data) return
      this.setting.rustdeskConfig = res.data as RustdeskConfig
    },
  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useAppStore, import.meta.hot))
}
