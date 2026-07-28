import { describe, expect, it, vi } from 'vitest'
import { ApiError, apiRequest, setUnauthorizedHandler } from './client'
import { jsonResponse } from '../test/fixtures'

describe('apiRequest', () => {
  it('includes cookies and the CSRF cookie value on state-changing requests', async () => {
    document.cookie = 'mailsendbox_csrf=signed-token; Path=/'
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)

    await apiRequest('/api/v1/session', { method: 'DELETE' })

    expect(fetchMock).toHaveBeenCalledWith('/api/v1/session', expect.objectContaining({
      method: 'DELETE', credentials: 'include',
    }))
    const headers = fetchMock.mock.calls[0][1].headers as Headers
    expect(headers.get('X-CSRF-Token')).toBe('signed-token')
  })

  it('clears the session through the 401 handler', async () => {
    const unauthorized = vi.fn()
    setUnauthorizedHandler(unauthorized)
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ error: { code: 'unauthenticated', message: 'authentication required' } }, 401)))

    await expect(apiRequest('/api/v1/me')).rejects.toMatchObject({ status: 401 })
    expect(unauthorized).toHaveBeenCalledOnce()
  })

  it('preserves a 403 as a permission error for the view to show', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ error: { code: 'forbidden', message: 'administrator access required' } }, 403)))
    await expect(apiRequest('/api/v1/admin/users')).rejects.toEqual(expect.objectContaining<ApiError>({ status: 403, code: 'forbidden' }))
  })
})
