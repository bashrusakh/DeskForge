import { defineStore, acceptHMRUpdate } from 'pinia'
import logo from '@/assets/logo.png'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import en from 'element-plus/es/locale/lang/en'
import ruBase from 'element-plus/es/locale/lang/ru'
import { admin, app, server } from '@/api/config'
import { readServerIdentity } from '@/utils/serverIdentity.mjs'
import { readServerTimeConfig } from '@/utils/serverTime.mjs'

const SIDEBAR_WIDTH = '240px'
const RU_SIDEBAR_WIDTH = '264px'
// Element Plus 2.14 ru locale leaves the dialog and messagebox close labels in English; override without mutating the shared import.
const ru = {
  ...ruBase,
  el: {
    ...ruBase.el,
    dialog: { ...ruBase.el.dialog, close: 'Закрыть это диалоговое окно' },
    messagebox: { ...ruBase.el.messagebox, close: 'Закрыть это диалоговое окно' },
  },
}
const langs = {
  'zh-CN': { name: '中文', value: zhCn, sideBarWidth: SIDEBAR_WIDTH },
  'en': { name: 'English', value: en, sideBarWidth: SIDEBAR_WIDTH },
  'ru': { name: 'Русский', value: ru, sideBarWidth: RU_SIDEBAR_WIDTH },
}

function applyDocumentLang (lang) {
  if (typeof document === 'undefined') return
  document.documentElement.lang = langs[lang] ? lang : 'en'
}
const defaultLang = localStorage.getItem('lang') || 'en'
const defaultThemeMode = localStorage.getItem('theme-mode') || 'auto'
const systemTheme = window.matchMedia('(prefers-color-scheme: dark)')
const mobileViewport = window.matchMedia('(max-width: 768px)')

function resolveTheme (mode) {
  return mode === 'auto' ? (systemTheme.matches ? 'dark' : 'light') : mode
}

function applyTheme (mode) {
  const theme = resolveTheme(mode)
  document.documentElement.dataset.theme = mode
  document.documentElement.classList.toggle('dark', theme === 'dark')
}

export const useAppStore = defineStore('App', {
  state: () => ({
    setting: {
      title: 'DeskForge Admin',
      hello: '',
      sideIsCollapse: false,
      isMobile: mobileViewport.matches,
      mobileMenuOpen: false,
      themeMode: defaultThemeMode,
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
      // Server display zone from the app config; unknown states never fall back to UTC.
      serverTime: {
        state: 'loading',
        zone: null,
        name: null,
        offsetSeconds: null,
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
    setThemeMode (mode) {
      this.setting.themeMode = mode
      localStorage.setItem('theme-mode', mode)
      applyTheme(mode)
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
    setLang (lang) {
      this.setting.lang = lang
      this.setting.locale = langs[lang]
      localStorage.setItem('lang', lang)
      applyDocumentLang(lang)
    },
    changeLang (v) {
      this.setLang(v)
    },
    loadConfig () {
      this.getAppConfig()
      this.getAdminConfig()
      this.loadRustdeskConfig()
    },
    getAppConfig () {
      this.setting.appConfig.show_swagger = 0
      return app().then(res => {
        this.setting.appConfig = res.data || { web_client: null, show_swagger: 0 }
        this.setting.serverTime = readServerTimeConfig(res.data)
      }).catch(() => {
        this.setting.appConfig = { web_client: null, show_swagger: 0 }
        const current = this.setting.serverTime
        if (!current || current.state !== 'ready') {
          this.setting.serverTime = { state: 'error', zone: null, name: null, offsetSeconds: null }
        }
      })
    },
    getAdminConfig () {
      return admin().then(res => {
        this.replaceAdminTitle(res.data.title)
        this.setting.hello = res.data.hello
        this.setting.serverIdentity = readServerIdentity(res.data)
      }).catch(err => {
        // Keep a previously loaded identity; only report a failure while unknown.
        const identity = this.setting?.serverIdentity
        if (identity && identity.state !== 'ready') identity.state = 'error'
        // Bounded diagnostic: the raw AxiosError carries config.headers['api-token'].
        console.warn('Failed to load admin config:', err?.message || String(err))
      })
    },
    replaceAdminTitle (newTitle) {
      document.title = document.title.replace(`- ${this.setting.title}`, `- ${newTitle}`)
      this.setting.title = newTitle
    },
    async loadRustdeskConfig () {
      const res = await server().catch(_ => false)
      if (!res || !res.data) return
      this.setting.rustdeskConfig = res.data
    },
  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useAppStore, import.meta.hot))
}
