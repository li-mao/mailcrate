import { createPinia } from 'pinia'
import { render, screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AdminDashboard from './AdminDashboard.vue'
import { jsonResponse } from '../test/fixtures'

const sensitiveValues = {
  passwordHash: 'SENSITIVE_PASSWORD_HASH_SENTINEL',
  mailboxAddress: 'sensitive-mailbox@mail.test',
  subject: 'SENSITIVE_SUBJECT_SENTINEL',
}

const users = [{
  id: 'user-1', username: 'operator', role: 'user', created_at: '2026-07-28T00:00:00Z',
  password_hash: sensitiveValues.passwordHash,
  mailbox_address: sensitiveValues.mailboxAddress,
  subject: sensitiveValues.subject,
  batch: {
    kind: 'trial',
    created_at: '2026-07-28T00:00:00Z',
    expires_at: '2026-07-29T00:00:00Z',
    mailbox_count: 2,
    quota: { mailbox_hourly_limit: 5, batch_lifetime_limit: 20, batch_daily_limit: 0 },
  },
}, {
  id: 'user-2', username: 'formal-operator', role: 'user', created_at: '2026-07-30T00:00:00Z',
  batch: {
    kind: 'formal',
    created_at: '2026-07-30T00:00:00Z',
    expires_at: '2026-08-06T00:00:00Z',
    mailbox_count: 12,
    quota: { mailbox_hourly_limit: 15, batch_lifetime_limit: 0, batch_daily_limit: 100 },
    capacity: { mailbox_units: 2, max_mailbox_units: 99, sending_days: 2, sending_layers: 3 },
  },
}]

describe('AdminDashboard', () => {
  beforeEach(() => Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: vi.fn().mockResolvedValue(undefined) },
  }))

  it('renders only current user and batch metadata', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(jsonResponse({ users }))
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })

    expect(await screen.findByText('operator')).toBeVisible()
    expect(screen.getByText('试用版')).toBeVisible()
    expect(screen.getByText('至 2026/7/29 08:00')).toBeVisible()
    expect(screen.getByText('邮箱/小时 5')).toBeVisible()
    expect(screen.getByText('生命周期 20')).toBeVisible()
    expect(screen.getByText('邮箱 12 个')).toBeVisible()
    expect(screen.getByText('邮箱单元 2 / 99')).toBeVisible()
    expect(screen.getByText('发信加量 3 层 / 2 天')).toBeVisible()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/users', expect.anything())
    expect(screen.getAllByRole('columnheader').map((header) => header.textContent)).toEqual([
      '用户', '角色', '批次', '时间', '容量状态', '额度上限',
    ])
    expect(screen.queryByText(sensitiveValues.passwordHash)).not.toBeInTheDocument()
    expect(screen.queryByText(sensitiveValues.mailboxAddress)).not.toBeInTheDocument()
    expect(screen.queryByText(sensitiveValues.subject)).not.toBeInTheDocument()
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

  it.each([0, 101])('does not submit code count %i outside the 1..100 boundary', async (count) => {
    const fetchMock = vi.fn().mockResolvedValueOnce(jsonResponse({ users }))
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), String(count))

    expect(screen.getByLabelText('生成数量')).toBeInvalid()
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))
    expect(fetchMock).toHaveBeenCalledTimes(1)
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
    const code = { id: 'code-1', code: 'DISPLAY-ONCE-CODE', created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ codes: [code] }, 201))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)
    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '生成兑换码' }))
    expect(await screen.findByText('DISPLAY-ONCE-CODE')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '禁用兑换码 code-1' }))
    expect(await screen.findByText('已禁用')).toBeVisible()
    await userEvent.click(screen.getByRole('button', { name: '关闭兑换码' }))
    expect(screen.queryByText('DISPLAY-ONCE-CODE')).not.toBeInTheDocument()
    expect(screen.queryByText('code-1')).not.toBeInTheDocument()
  })

  it('copies the selected generated activation code', async () => {
    const code = { id: 'code-copy', code: 'COPY-SENTINEL-CODE', created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ codes: [code] }, 201))
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '生成兑换码' }))
    await userEvent.click(await screen.findByRole('button', { name: '复制兑换码 code-copy' }))

    expect(writeText).toHaveBeenCalledWith('COPY-SENTINEL-CODE')
  })

  it('surfaces clipboard failures in the recoverable error area', async () => {
    const code = { id: 'code-copy-failure', code: 'COPY-FAILURE-CODE', created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ codes: [code] }, 201))
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: vi.fn().mockRejectedValue(new Error('clipboard denied')) },
    })
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '生成兑换码' }))
    await userEvent.click(await screen.findByRole('button', { name: '复制兑换码 code-copy-failure' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('复制兑换码失败，请检查浏览器权限。')
  })

  it('enrolls and confirms two-factor authentication', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ enabled: false }))
      .mockResolvedValueOnce(jsonResponse({ secret: 'ABCDEFGHIJKLMNOP', uri: 'otpauth://totp/MailSendBox:admin?secret=ABCDEFGHIJKLMNOP' }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })

    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '管理两步验证' }))
    await screen.findByText('当前未启用。')
    await userEvent.click(screen.getByRole('button', { name: '启用两步验证' }))
    await screen.findByDisplayValue('ABCDEFGHIJKLMNOP')
    await userEvent.type(screen.getByLabelText('验证码'), '123456')
    await userEvent.click(screen.getByRole('button', { name: '确认启用' }))

    expect(await screen.findByText(/已启用/)).toBeVisible()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/totp/confirm', expect.objectContaining({ method: 'POST' }))
  })

  it('shows audit events after opening the panel', async () => {
    const events = [
      { id: 'event-1', actor_username: 'admin', action: 'login', subject_type: 'user', subject_id: 'admin-1', created_at: '2026-08-02T00:01:00Z' },
      { id: 'event-2', actor_username: 'admin', action: 'totp_enrolled', subject_type: 'user', subject_id: 'admin-1', created_at: '2026-08-02T00:02:00Z' },
    ]
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users }))
      .mockResolvedValueOnce(jsonResponse({ events, has_more: false }))
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '查看审计事件' }))

    expect(await screen.findByText('登录')).toBeVisible()
    expect(screen.getByText('启用两步验证')).toBeVisible()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/audit-events?limit=20&offset=0', expect.anything())
  })
})
