import { setUnauthorizedHandler } from './api/client'

interface SessionControl { clear(): void }
interface LoginNavigation {
  currentRoute: { value: { name?: unknown; meta?: { requiresAuth?: boolean } } }
  replace(path: string): unknown
}

export function installUnauthorizedHandling(session: SessionControl, navigation: LoginNavigation): void {
  setUnauthorizedHandler(() => {
    session.clear()
    const route = navigation.currentRoute.value
    if (route.name !== 'login' && route.meta?.requiresAuth) void navigation.replace('/login')
  })
}
