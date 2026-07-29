import { createPinia } from 'pinia'
import { render, screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserDashboard from './UserDashboard.vue'
import { jsonResponse, trialBatch, trialCredentials } from '../test/fixtures'

describe('UserDashboard', () => {
  beforeEach(() => Object.assign(navigator, { clipboard: { writeText: vi.fn().mockResolvedValue(undefined) } }))

  it('creates the first trial after GET returns 404 and warns that passwords display once', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ error: { code: 'batch_not_found', message: 'not found' } }, 404))
      .mockResolvedValueOnce(jsonResponse({ batch: trialBatch, credentials: trialCredentials }))
    vi.stubGlobal('fetch', fetchMock)
    render(UserDashboard, { global: { plugins: [createPinia()] } })

    expect(await screen.findByText('密码只显示一次')).toBeVisible()
    expect(screen.getByText('one-time-1')).toBeVisible()
    expect(fetchMock.mock.calls.map(([path]) => path)).toEqual(['/api/v1/batch', '/api/v1/batch'])
    expect(fetchMock.mock.calls[1][1]).toEqual(expect.objectContaining({ method: 'POST' }))
  })

  it.each([
    [403, '当前账户没有执行此操作的权限。'],
    [503, 'service unavailable'],
  ])('ends initial loading and shows the trial creation failure for POST %i', async (status, message) => {
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce(jsonResponse({ error: { code: 'batch_not_found', message: 'not found' } }, 404))
      .mockResolvedValueOnce(jsonResponse({ error: { code: 'request_failed', message } }, status)))

    render(UserDashboard, { global: { plugins: [createPinia()] } })

    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    await waitFor(() => expect(screen.queryByText('正在读取批次...')).not.toBeInTheDocument())
  })

  it('refreshes with GET only and never reveals an old password', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ batch: trialBatch }))
    vi.stubGlobal('fetch', fetchMock)
    render(UserDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText(trialBatch.mailboxes[0].address)
    await userEvent.click(screen.getByRole('button', { name: '刷新批次' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2))
    expect(fetchMock.mock.calls.every(([, options]) => !options?.method || options.method === 'GET')).toBe(true)
    expect(screen.queryByText(/one-time-/)).not.toBeInTheDocument()
  })

  it('shows reset and formal activation credentials once, then clears them on close', async () => {
    const reset = { mailbox_id: 'mailbox-1', address: trialBatch.mailboxes[0].address, password: 'reset-once' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ batch: trialBatch }))
      .mockResolvedValueOnce(jsonResponse({ credential: reset }))
      .mockResolvedValueOnce(jsonResponse({ batch: { ...trialBatch, kind: 'formal' }, credentials: [{ ...reset, password: 'formal-once' }] }))
    vi.stubGlobal('fetch', fetchMock)
    render(UserDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText(trialBatch.mailboxes[0].address)
    await userEvent.click(screen.getAllByRole('button', { name: '重置密码' })[0])
    expect(await screen.findByText('reset-once')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '关闭一次性凭据' }))
    expect(screen.queryByText('reset-once')).not.toBeInTheDocument()

    await userEvent.type(screen.getByLabelText('正式版开通码'), 'FORMAL-CODE')
    await userEvent.click(screen.getByRole('button', { name: '开通正式版' }))
    expect(await screen.findByText('formal-once')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '关闭一次性凭据' }))
    expect(screen.queryByText('formal-once')).not.toBeInTheDocument()
  })

  it('never renders mail content fields or navigation', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: trialBatch })))
    render(UserDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText(trialBatch.mailboxes[0].address)
    expect(screen.queryByText(/邮件正文|message body|subject|邮件主题|原始邮件/i)).toBeNull()
  })
})
