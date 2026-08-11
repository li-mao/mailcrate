import { createRouter, createWebHistory, type RouterHistory } from 'vue-router'
import type { Pinia } from 'pinia'
import { useSessionStore, type UserRole } from './stores/session'
import LandingView from './views/LandingView.vue'
import LoginView from './views/LoginView.vue'
import HelpView from './views/HelpView.vue'
import UserDashboard from './views/UserDashboard.vue'
import AdminDashboard from './views/AdminDashboard.vue'

declare module 'vue-router' {
  interface RouteMeta {
    requiresAuth?: boolean
    role?: UserRole
  }
}

export function createAppRouter(history: RouterHistory = createWebHistory(), pinia?: Pinia) {
  const router = createRouter({
    history,
    routes: [
      { path: '/', name: 'home', component: LandingView },
      { path: '/login', name: 'login', component: LoginView },
      { path: '/help', name: 'help', component: HelpView },
      { path: '/dashboard', name: 'dashboard', component: UserDashboard, meta: { requiresAuth: true, role: 'user' } },
      { path: '/admin', name: 'admin', component: AdminDashboard, meta: { requiresAuth: true, role: 'admin' } },
      { path: '/:pathMatch(.*)*', redirect: '/' },
    ],
  })
  router.beforeEach(async (to) => {
    const session = useSessionStore(pinia)
    await session.initialize()
    if (to.name === 'login' && session.user) return { name: session.user.role === 'admin' ? 'admin' : 'dashboard' }
    if (to.name === 'home' && session.user) return { name: session.user.role === 'admin' ? 'admin' : 'dashboard' }
    if (to.meta.requiresAuth && !session.user) return { name: 'login', query: { redirect: to.fullPath } }
    if (to.meta.role && session.user?.role !== to.meta.role) {
      return { name: session.user?.role === 'admin' ? 'admin' : 'dashboard' }
    }
  })
  return router
}
