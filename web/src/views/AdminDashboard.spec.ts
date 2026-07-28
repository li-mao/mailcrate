import { createPinia } from 'pinia'
import { render, screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AdminDashboard from './AdminDashboard.vue'
import { jsonResponse } from '../test/fixtures'

const users = [{
  id: 'user-1', username: 'operator', role: 'user', home_node_id: 'node-01', created_at: '2026-07-28T00:00:00Z',
  batch: { kind: 'trial', created_at: '2026-07-28T00:00:00Z', expires_at: '2026-07-29T00:00:00Z', extension_count: 0, quota: { mailbox_hourly_limit: 5, batch_lifetime_limit: 20, batch_daily_limit: 0 } },
}]
const nodes = [{
  id: 'node-01', smtp_hostname: 'smtp.mail.test', imap_hostname: 'imap.mail.test', user_capacity: 10,
  accepting_assignments: true, healthy: true, assigned_users: 1, created_at: '2026-07-28T00:00:00Z',
}]

describe('AdminDashboard', () => {
  beforeEach(() => Object.assign(navigator, { clipboard: { writeText: vi.fn().mockResolvedValue(undefined) } }))

  it('renders safe user and batch metadata without sensitive content fields', async () => {
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ nodes })))
    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    expect(await screen.findByText('operator')).toBeVisible()
    expect(screen.getAllByText('node-01')).toHaveLength(2)
    expect(screen.queryByText(/password|hash|邮件地址|subject|正文|raw mime/i)).toBeNull()
  })

  it('clears generated activation codes from memory when the dialog closes', async () => {
    const code = { id: 'code-1', code: 'ONE-TIME-CODE', created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ nodes }))
      .mockResolvedValueOnce(jsonResponse({ codes: [code] }, 201))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)
    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '生成开通码' }))
    expect(await screen.findByText('ONE-TIME-CODE')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '禁用开通码 code-1' }))
    expect(await screen.findByText('已禁用')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '关闭开通码' }))
    expect(screen.queryByText('ONE-TIME-CODE')).not.toBeInTheDocument()
    expect(screen.queryByText('code-1')).not.toBeInTheDocument()
  })

  it('updates node assignment availability with the capacity preserved', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ nodes }))
      .mockResolvedValueOnce(jsonResponse({ ...nodes[0], accepting_assignments: false }))
    vi.stubGlobal('fetch', fetchMock)
    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    const toggle = await screen.findByRole('checkbox', { name: '允许 node-01 接收新分配' })
    await userEvent.click(toggle)
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3))
    expect(JSON.parse(fetchMock.mock.calls[2][1].body)).toEqual({ accepting_assignments: false })
    expect(screen.getByText('1 / 10')).toBeVisible()
  })
})
