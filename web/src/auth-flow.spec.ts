import { expect, it, vi } from 'vitest'
import { apiRequest } from './api/client'
import { installUnauthorizedHandling } from './auth-flow'
import { jsonResponse } from './test/fixtures'

it('clears the in-memory session and navigates to login after a 401', async () => {
  const session = { clear: vi.fn() }
  const navigation = {
    currentRoute: { value: { name: 'dashboard', meta: { requiresAuth: true } } },
    replace: vi.fn().mockResolvedValue(undefined),
  }
  installUnauthorizedHandling(session, navigation)
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ error: { code: 'unauthenticated', message: 'authentication required' } }, 401)))

  await expect(apiRequest('/api/v1/batch')).rejects.toMatchObject({ status: 401 })

  expect(session.clear).toHaveBeenCalledOnce()
  expect(navigation.replace).toHaveBeenCalledWith('/login')
})

it('does not navigate away from a public page after a 401', async () => {
  const session = { clear: vi.fn() }
  const navigation = {
    currentRoute: { value: { name: 'home', meta: {} } },
    replace: vi.fn().mockResolvedValue(undefined),
  }
  installUnauthorizedHandling(session, navigation)
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ error: { code: 'unauthenticated', message: 'authentication required' } }, 401)))

  await expect(apiRequest('/api/v1/batch')).rejects.toMatchObject({ status: 401 })

  expect(session.clear).toHaveBeenCalledOnce()
  expect(navigation.replace).not.toHaveBeenCalled()
})
