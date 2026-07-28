import { createApp } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import App from './App.vue'
import { createAppRouter } from './router'
import { useSessionStore } from './stores/session'
import { installUnauthorizedHandling } from './auth-flow'
import './styles.css'

const pinia = createPinia()
setActivePinia(pinia)
const router = createAppRouter(undefined, pinia)
const app = createApp(App)
app.use(pinia)
app.use(router)
installUnauthorizedHandling(useSessionStore(pinia), router)
app.mount('#app')
