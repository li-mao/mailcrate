import { createPinia } from 'pinia'
import { render, screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AdminDashboard from './AdminDashboard.vue'
import { jsonResponse } from '../test/fixtures'

const users = [{
  id: 'user-1', username: 'operator', role: 'user', created_at: '2026-07-28T00:00:00Z',
  batch: {
    kind: 'trial',
    created_at: '2026-07-28T00:00:00Z',
    expires_at: '2026-07-29T00:00:00Z',
    quota: { mailbox_hourly_limit: 5, batch_lifetime_limit: 20, batch_daily_limit: 0 },
  },
}]

describe('AdminDashboard', () => {
  beforeEach(() => Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: vi.fn().mockResolvedValue(undefined) },
  }))

  it('loads only users and renders current batch metadata without legacy columns', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(jsonResponse({ users }))
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })

    expect(await screen.findByText('operator')).toBeVisible()
    expect(screen.getByText('试用版')).toBeVisible()
    expect(screen.getByText('至 2026/7/29 08:00')).toBeVisible()
    expect(screen.getByText('邮箱/小时 5')).toBeVisible()
    expect(screen.getByText('生命周期 20')).toBeVisible()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/users', expect.anything())
    expect(screen.queryByRole('columnheader', { name: /节点|node/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('columnheader', { name: /续期|extension/i })).not.toBeInTheDocument()
    expect(screen.queryByText(/password|hash|邮件地址|subject|正文|raw mime/i)).toBeNull()
  })

  it.each([
    { kind: 'formal', count: 1, kindLabel: '正式兑换码' },
    { kind: 'unit', count: 3, kindLabel: '单元兑换码' },
  ])('generates $kindLabel with the selected kind and count', async ({ kind, count, kindLabel }) => {
    const code = { id: `code-${kind}`, code: `${kind.toUpperCase()}-CODE`, created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ codes: [code] }, 201))
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.selectOptions(screen.getByLabelText('兑换码类型'), kind)
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), String(count))
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))

    expect(await screen.findByText(`${kind.toUpperCase()}-CODE`)).toBeVisible()
    expect(screen.getByRole('dialog', { name: kindLabel })).toBeVisible()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/activation-codes', expect.objectContaining({
      body: JSON.stringify({ kind, count }),
    }))
  })

  it('labels delayed results with the submitted kind when controls change during the request', async () => {
    const code = { id: 'code-formal', code: 'FORMAL-DELAYED-CODE', created_at: '2026-07-28T00:00:00Z' }
    let resolveGeneration!: (response: Response) => void
    const generationResponse = new Promise<Response>((resolve) => { resolveGeneration = resolve })
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockReturnValueOnce(generationResponse)
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.selectOptions(screen.getByLabelText('兑换码类型'), 'formal')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), '2')
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2))

    await user.selectOptions(screen.getByLabelText('兑换码类型'), 'unit')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), '3')
    resolveGeneration(jsonResponse({ codes: [code] }, 201))

    expect(await screen.findByText('FORMAL-DELAYED-CODE')).toBeVisible()
    expect(screen.getByRole('dialog', { name: '正式兑换码' })).toBeVisible()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/activation-codes', expect.objectContaining({
      body: JSON.stringify({ kind: 'formal', count: 2 }),
    }))
  })

  it('clears generated activation codes from memory when the dialog closes', async () => {
    const code = { id: 'code-1', code: 'ONE-TIME-CODE', created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ codes: [code] }, 201))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)
    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '生成兑换码' }))
    expect(await screen.findByText('ONE-TIME-CODE')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '禁用兑换码 code-1' }))
    expect(await screen.findByText('已禁用')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '关闭兑换码' }))
    expect(screen.queryByText('ONE-TIME-CODE')).not.toBeInTheDocument()
    expect(screen.queryByText('code-1')).not.toBeInTheDocument()
  })
})
