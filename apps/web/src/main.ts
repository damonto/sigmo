import './assets/main.css'
import './assets/flags.scss'

import { createPinia } from 'pinia'
import { createApp } from 'vue'

import App from './App.vue'
import { useTheme } from './composables/useTheme'
import i18n from './i18n'
import { setSessionExpiredHandler } from './lib/authSession'
import { pageLoadFailed } from './lib/pageLoad'
import { bootstrapWebPush } from './lib/webPush'
import { prepareCallClient } from './lib/callClient'
import router from './router'

useTheme()
document.documentElement.lang = i18n.global.locale.value

const app = createApp(App)

app.use(createPinia())
app.use(i18n)
setSessionExpiredHandler(async () => {
  if (router.currentRoute.value.name !== 'auth') await router.replace({ name: 'auth' })
})
window.addEventListener('vite:preloadError', () => {
  // Let the router reject the navigation and keep the current page mounted.
  pageLoadFailed.value = true
})
app.use(router)

void prepareCallClient().then(async () => {
  app.mount('#app')
  try {
    await router.isReady()
  } catch (error) {
    if (pageLoadFailed.value) return
    throw error
  }
  await bootstrapWebPush()
})
