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

const statsSnapshot = {
  generated_at: '2026-08-01T00:00:00Z', interval_seconds: 1800,
  redis: { used_memory_bytes: 2097152, connected_clients: 1, keys: 2 },
  database: {
    size_bytes: 4096, users: 2, admins: 1, batches: 1, formal_batches: 1,
    trial_batches: 0, mailboxes: 5, messages: 0, activation_codes: 2,
    redeemed_codes: 1, audit_events: 3,
    max_open_connections: 16, open_connections: 1, in_use_connections: 0,
    idle_connections: 1, wait_count: 0, wait_duration_ms: 0,
  },
  runtime: { cpu_percent: 12.5, cores: 4, memory_bytes: 8388608 },
  disk: { total_bytes: 1073741824, used_bytes: 1048576, available_bytes: 1072693248 },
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
    capacity: { mailbox_units: 2, max_mailbox_units: 99, sending_units: 1, max_sending_units: 2 },
  },
}, {
  id: 'user-3', username: 'custom-operator', role: 'user', created_at: '2026-07-31T00:00:00Z',
  batch: {
    kind: 'custom',
    created_at: '2026-07-31T00:00:00Z',
    expires_at: '2026-08-02T00:00:00Z',
    mailbox_count: 15,
    quota: { mailbox_hourly_limit: 30, batch_lifetime_limit: 0, batch_daily_limit: 300 },
    capacity: {
      mailbox_units: 3, max_mailbox_units: 99,
      sending_units: 2, max_sending_units: 2,
      remaining_days: 5, max_remaining_days: 30,
    },
  },
}]

describe('AdminDashboard', () => {
  beforeEach(() => Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: vi.fn().mockResolvedValue(undefined) },
  }))

  it('renders only current user and batch metadata', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length })).mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })

    expect(await screen.findByText('operator')).toBeVisible()
    expect(screen.getByText('试用版')).toBeVisible()
    expect(screen.getByText('正式版')).toBeVisible()
    expect(screen.getByText('自定义版')).toBeVisible()
    expect(screen.getByText('至 2026/7/29 08:00')).toBeVisible()
    expect(screen.getByText('邮箱/小时 5 封')).toBeVisible()
    expect(screen.getByText('生命周期 20 封')).toBeVisible()
    expect(screen.getByText('邮箱 12 个')).toBeVisible()
    expect(screen.getByText('邮箱单元 2 / 99')).toBeVisible()
    expect(screen.getByText('发件单元 1 / 2')).toBeVisible()
    expect(screen.getByText('邮箱 15 个')).toBeVisible()
    expect(screen.getByText('邮箱单元 3 / 99')).toBeVisible()
    expect(screen.getByText('发件单元 2 / 2')).toBeVisible()
    expect(screen.getByText('剩余 5 天')).toBeVisible()
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/users?limit=20&offset=0&q=', expect.anything())
    expect(screen.getAllByRole('columnheader').map((header) => header.textContent)).toEqual([
      '用户', '角色', '批次', '时间', '容量状态', '额度上限',
    ])
    expect(screen.queryByText(sensitiveValues.passwordHash)).not.toBeInTheDocument()
    expect(screen.queryByText(sensitiveValues.mailboxAddress)).not.toBeInTheDocument()
    expect(screen.queryByText(sensitiveValues.subject)).not.toBeInTheDocument()
  })

  it('generates 单元兑换码 with the requested count', async () => {
    const count = 3
    const code = { id: 'code-unit', code: 'UNIT-CODE', created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockResolvedValueOnce(jsonResponse({ codes: [code] }, 201))
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), String(count))
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))

    expect(await screen.findByText('UNIT-CODE')).toBeVisible()
    expect(screen.getByRole('dialog', { name: '单元兑换码' })).toBeVisible()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/activation-codes', expect.objectContaining({
      body: JSON.stringify({ count }),
    }))
  })

  it.each([0, 101])('does not submit code count %i outside the 1..100 boundary', async (count) => {
    const fetchMock = vi.fn().mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length })).mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), String(count))

    expect(screen.getByLabelText('生成数量')).toBeInvalid()
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('labels delayed results when controls change during the request', async () => {
    const code = { id: 'code-unit', code: 'UNIT-DELAYED-CODE', created_at: '2026-07-28T00:00:00Z' }
    let resolveGeneration!: (response: Response) => void
    const generationResponse = new Promise<Response>((resolve) => { resolveGeneration = resolve })
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockReturnValueOnce(generationResponse)
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), '2')
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3))

    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), '3')
    resolveGeneration(jsonResponse({ codes: [code] }, 201))

    expect(await screen.findByText('UNIT-DELAYED-CODE')).toBeVisible()
    expect(screen.getByRole('dialog', { name: '单元兑换码' })).toBeVisible()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/activation-codes', expect.objectContaining({
      body: JSON.stringify({ count: 2 }),
    }))
  })

  it('clears generated activation codes from memory when the dialog closes', async () => {
    const code = { id: 'code-1', code: 'DISPLAY-ONCE-CODE', created_at: '2026-07-28T00:00:00Z' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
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
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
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
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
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
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockResolvedValueOnce(jsonResponse({ enabled: false }))
      .mockResolvedValueOnce(jsonResponse({ secret: 'ABCDEFGHIJKLMNOP', uri: 'otpauth://totp/mailcrate.dev:admin?secret=ABCDEFGHIJKLMNOP' }))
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
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockResolvedValueOnce(jsonResponse({ events, has_more: false, total: events.length }))
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await userEvent.click(screen.getByRole('button', { name: '查看审计事件' }))

    expect(await screen.findByText('登录')).toBeVisible()
    expect(screen.getByText('启用两步验证')).toBeVisible()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/admin/audit-events?limit=20&offset=0', expect.anything())
  })

  it('exports generated codes as a plain text file', async () => {
    const generated = Array.from({ length: 2 }, (_, index) => ({
      id: `code-export-${index}`, code: `EXPORT-CODE-${index}`, created_at: '2026-07-28T00:00:00Z',
    }))
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockResolvedValueOnce(jsonResponse({ codes: generated }, 201))
    vi.stubGlobal('fetch', fetchMock)
    const createObjectURL = vi.fn(() => 'blob:test')
    const revokeObjectURL = vi.fn()
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL, revokeObjectURL }))
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), '2')
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))
    await screen.findByText('EXPORT-CODE-0')

    await user.click(screen.getByRole('button', { name: '导出全部' }))
    expect(createObjectURL).toHaveBeenCalledTimes(1)
    const blob = createObjectURL.mock.calls[0][0] as Blob
    const text = await new Promise<string>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(String(reader.result))
      reader.onerror = () => reject(reader.error)
      reader.readAsText(blob)
    })
    expect(text).toBe('EXPORT-CODE-0\nEXPORT-CODE-1\n')
    const anchor = clickSpy.mock.instances[0] as HTMLAnchorElement
    expect(anchor.download).toBe('activation-codes-unit.txt')
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:test')
  })

  it('collapses generated code lists beyond the first twenty', async () => {
    const generated = Array.from({ length: 25 }, (_, index) => ({
      id: `code-${index}`, code: `CODE-${index}`, created_at: '2026-07-28T00:00:00Z',
    }))
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockResolvedValueOnce(jsonResponse({ codes: generated }, 201))
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.clear(screen.getByLabelText('生成数量'))
    await user.type(screen.getByLabelText('生成数量'), '25')
    await user.click(screen.getByRole('button', { name: '生成兑换码' }))
    await screen.findByText('CODE-0')

    expect(screen.getByText('CODE-19')).toBeVisible()
    expect(screen.queryByText('CODE-20')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '展开全部（25 个）' }))
    expect(screen.getByText('CODE-24')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '收起' }))
    expect(screen.queryByText('CODE-24')).not.toBeInTheDocument()
  })

  it('paginates the user metadata table', async () => {
    const page1 = [
      { id: 'user-1', username: 'operator', role: 'user' as const, created_at: '2026-07-28T00:00:00Z', batch: null },
      ...Array.from({ length: 19 }, (_, index) => ({
        id: `user-${index + 2}`, username: `user-${index + 2}`, role: 'user' as const,
        created_at: '2026-07-28T00:00:00Z', batch: null,
      })),
    ]
    const page2 = [{ id: 'id-last', username: 'user-last', role: 'user' as const, created_at: '2026-07-28T00:00:00Z', batch: null }]
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users: page1, has_more: true, total: 25 }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockResolvedValueOnce(jsonResponse({ users: page2, has_more: false, total: 25 }))
      .mockResolvedValueOnce(jsonResponse({ users: page1, has_more: true, total: 25 }))
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('operator')
    await user.click(screen.getByRole('button', { name: '下一页' }))
    expect(await screen.findByText('user-last')).toBeVisible()
    expect(fetchMock).toHaveBeenLastCalledWith('/api/v1/admin/users?limit=20&offset=20&q=', expect.anything())
    await user.click(screen.getByRole('button', { name: '上一页' }))
    expect(await screen.findByText('operator')).toBeVisible()
    expect(fetchMock).toHaveBeenLastCalledWith('/api/v1/admin/users?limit=20&offset=0&q=', expect.anything())
  })

  it('filters users by username', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({
        users: [
          { id: 'user-1', username: 'operator', role: 'user' as const, created_at: '2026-07-28T00:00:00Z', batch: null },
          { id: 'user-2', username: 'zoe', role: 'user' as const, created_at: '2026-07-28T00:00:00Z', batch: null },
        ],
        has_more: false,
        total: 2,
      }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
      .mockResolvedValueOnce(jsonResponse({
        users: [{ id: 'user-1', username: 'operator', role: 'user' as const, created_at: '2026-07-28T00:00:00Z', batch: null }],
        has_more: false,
        total: 1,
      }))
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()

    render(AdminDashboard, { global: { plugins: [createPinia()] } })
    await screen.findByText('zoe')
    await user.type(screen.getByLabelText('用户名'), 'oper')
    await user.click(screen.getByRole('button', { name: '查询' }))
    expect(await screen.findByText('operator')).toBeVisible()
    expect(screen.queryByText('zoe')).not.toBeInTheDocument()
    expect(fetchMock).toHaveBeenLastCalledWith('/api/v1/admin/users?limit=20&offset=0&q=oper', expect.anything())
  })

  it('shows the runtime stats panel', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ users, has_more: false, total: users.length }))
      .mockResolvedValueOnce(jsonResponse({ stats: statsSnapshot }))
    vi.stubGlobal('fetch', fetchMock)

    render(AdminDashboard, { global: { plugins: [createPinia()] } })

    expect(await screen.findByText('系统资源与统计')).toBeVisible()
    expect(screen.getByText('12.5%')).toBeVisible()
    expect(screen.getByText('2.0 MB')).toBeVisible()
    expect(screen.getByText(/4 核 \/ 进程内存 8\.0 MB/)).toBeVisible()
    expect(screen.getByText(/每 30 分钟自动更新/)).toBeVisible()
    expect(screen.getByText(/用户 2/)).toBeVisible()
    expect(screen.getByRole('link', { name: 'me@devbug.site' })).toHaveAttribute('href', 'mailto:me@devbug.site')
  })
})
