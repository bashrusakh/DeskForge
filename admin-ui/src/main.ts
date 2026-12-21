import { computed, createApp } from 'vue'
import 'element-plus/dist/index.css'
import App from './App.vue'
import ElementPlus, { provideGlobalConfig } from 'element-plus'
import { router } from '@/router'
import 'normalize.css/normalize.css'
import { pinia } from '@/store'
import { useAppStore } from '@/store/app'
import '@/permission'
import 'element-plus/theme-chalk/dark/css-vars.css'
import '@/styles/style.scss'
import * as ElementIcons from '@element-plus/icons-vue'
import type { Language } from 'element-plus/es/locale'

const app = createApp(App)
app.use(ElementPlus)
app.use(pinia)
const appStore = useAppStore()
appStore.initViewport()
appStore.initTheme()
appStore.initLang()
provideGlobalConfig(computed(() => ({ locale: appStore.setting.locale.value as Language })), app, true)
app.use(router)
for (const [icon, component] of Object.entries(ElementIcons)) {
  app.component(`ElIcon${icon}`, component)
}
app.mount('#app')
