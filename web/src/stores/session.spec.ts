import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, expect, it, vi } from 'vitest'
import { useSessionStore } from './session'
import { jsonResponse, user } from '../test/fixtures'

beforeEach(() => setActivePinia(createPinia()))

it('keeps the session only in memory while logging in', async () => {
  document.cookie = 'mailsendbox_csrf=signed-token; Path=/'
  const localStorageSpy = vi.spyOn(Storage.prototype, 'setItem')
  vi.stubGlobal('fetch', vi.fn()
    .mockResolvedValueOnce(new Response(null, { status: 204 }))
    .mockResolvedValueOnce(jsonResponse(user)))
  const session = useSessionStore()

  await session.login('operator', 'correct-password')

  expect(session.user).toEqual(user)
  expect(localStorageSpy).not.toHaveBeenCalled()
})

it('clears a prior logout warning after the next successful login', async () => {
  document.cookie = 'mailsendbox_csrf=signed-token; Path=/'
  vi.stubGlobal('fetch', vi.fn()
    .mockResolvedValueOnce(new Response(null, { status: 204 }))
    .mockResolvedValueOnce(jsonResponse(user)))
  const session = useSessionStore()
  session.logoutWarning = '服务端会话失效未确认。'

  await session.login('operator', 'correct-password')

  expect(session.logoutWarning).toBe('')
})

it('passes the two-factor code to the login request', async () => {
  document.cookie = 'mailsendbox_csrf=signed-token; Path=/'
  const fetchMock = vi.fn()
    .mockResolvedValueOnce(new Response(null, { status: 204 }))
    .mockResolvedValueOnce(jsonResponse(user))
  vi.stubGlobal('fetch', fetchMock)
  const session = useSessionStore()

  await session.login('operator', 'correct-password', '123456')

  expect(fetchMock).toHaveBeenCalledWith('/api/v1/session', expect.objectContaining({
    method: 'POST',
    body: JSON.stringify({ username: 'operator', password: 'correct-password', code: '123456' }),
  }))
})
