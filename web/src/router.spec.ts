import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createAppRouter } from './router'
import { useSessionStore } from './stores/session'

describe('role route guards', () => {
  beforeEach(() => setActivePinia(createPinia()))

  it('sends unauthenticated visitors to login', async () => {
    const session = useSessionStore()
    vi.spyOn(session, 'initialize').mockResolvedValue()
    const router = createAppRouter()
    await router.push('/dashboard')
    await router.isReady()
    expect(router.currentRoute.value.name).toBe('login')
  })

  it('keeps administrators out of the mailbox batch page and users out of admin', async () => {
    const session = useSessionStore()
    session.user = { id: 'admin-1', username: 'admin', role: 'admin' }
    vi.spyOn(session, 'initialize').mockResolvedValue()
    const router = createAppRouter()
    await router.push('/dashboard')
    expect(router.currentRoute.value.name).toBe('admin')
    session.user = { id: 'user-1', username: 'user', role: 'user' }
    await router.push('/dashboard')
    await router.push('/admin')
    expect(router.currentRoute.value.name).toBe('dashboard')
  })

  it('shows the landing page to unauthenticated visitors', async () => {
    const session = useSessionStore()
    vi.spyOn(session, 'initialize').mockResolvedValue()
    const router = createAppRouter()
    await router.push('/')
    await router.isReady()
    expect(router.currentRoute.value.name).toBe('home')
  })

  it('lets unauthenticated visitors open the help page', async () => {
    const session = useSessionStore()
    vi.spyOn(session, 'initialize').mockResolvedValue()
    const router = createAppRouter()
    await router.push('/help')
    await router.isReady()
    expect(router.currentRoute.value.name).toBe('help')
  })

  it('sends logged-in visitors from the landing page to their console', async () => {
    const session = useSessionStore()
    session.user = { id: 'user-1', username: 'user', role: 'user' }
    vi.spyOn(session, 'initialize').mockResolvedValue()
    const router = createAppRouter()
    await router.push('/')
    expect(router.currentRoute.value.name).toBe('dashboard')
    session.user = { id: 'admin-1', username: 'admin', role: 'admin' }
    await router.push('/')
    expect(router.currentRoute.value.name).toBe('admin')
  })
})
