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
    session.user = { id: 'admin-1', username: 'admin', role: 'admin', home_node_id: '' }
    vi.spyOn(session, 'initialize').mockResolvedValue()
    const router = createAppRouter()
    await router.push('/dashboard')
    expect(router.currentRoute.value.name).toBe('admin')
    session.user = { id: 'user-1', username: 'user', role: 'user', home_node_id: 'node-01' }
    await router.push('/dashboard')
    await router.push('/admin')
    expect(router.currentRoute.value.name).toBe('dashboard')
  })
})
