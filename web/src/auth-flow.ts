import { setUnauthorizedHandler } from './api/client'

interface SessionControl { clear(): void }
interface LoginNavigation {
  currentRoute: { value: { name?: unknown } }
  replace(path: string): unknown
}

export function installUnauthorizedHandling(session: SessionControl, navigation: LoginNavigation): void {
  setUnauthorizedHandler(() => {
    session.clear()
    if (navigation.currentRoute.value.name !== 'login') void navigation.replace('/login')
  })
}
