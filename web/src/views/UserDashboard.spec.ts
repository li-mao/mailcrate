import { createPinia } from 'pinia'
import { render, screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserDashboard from './UserDashboard.vue'
import { customBatch, formalBatch, jsonResponse, trialBatch } from '../test/fixtures'

const currentTrial = {
  ...trialBatch,
  mailboxes: trialBatch.mailboxes.map((mailbox, index) => ({ ...mailbox, password: `trial-password-${index + 1}` })),
}

function renderDashboard() {
  return render(UserDashboard, { global: { plugins: [createPinia()] } })
}

describe('UserDashboard', () => {
  beforeEach(() => Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: vi.fn().mockResolvedValue(undefined) },
  }))

  it('renders current mailbox passwords masked by default', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: currentTrial })))
    renderDashboard()

    await screen.findByText(currentTrial.mailboxes[0].address)
    expect(screen.getAllByLabelText('密码已隐藏')).toHaveLength(2)
    expect(screen.getByRole('link', { name: 'me@devbug.site' })).toHaveAttribute('href', 'mailto:me@devbug.site')
    expect(screen.queryByText('trial-password-1')).not.toBeInTheDocument()
    expect(screen.queryByText('trial-password-2')).not.toBeInTheDocument()
  })

  it('renders lifecycle timestamps in Asia/Shanghai and labels the timezone', async () => {
    const boundaryBatch = {
      ...currentTrial,
      created_at: '2026-07-30T16:30:00Z',
      expires_at: '2026-07-31T16:30:00Z',
    }
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: boundaryBatch })))
    renderDashboard()

    await screen.findByText(boundaryBatch.mailboxes[0].address)

    expect(screen.getByText(/2026年7月31日.*Asia\/Shanghai/)).toBeVisible()
    expect(screen.getByText(/2026年8月1日.*Asia\/Shanghai/)).toBeVisible()
  })

  it('keeps a reset password masked and tracks the busy mailbox until the response arrives', async () => {
    const user = userEvent.setup()
    const reset = { mailbox_id: 'mailbox-1', address: currentTrial.mailboxes[0].address, password: 'replacement-password' }
    let resolveReset!: (response: Response) => void
    const resetResponse = new Promise<Response>((resolve) => { resolveReset = resolve })
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce(jsonResponse({ batch: currentTrial }))
      .mockReturnValueOnce(resetResponse))
    renderDashboard()

    await screen.findByText(currentTrial.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: `显示 ${currentTrial.mailboxes[0].address} 的密码` }))
    expect(screen.getByText(currentTrial.mailboxes[0].password)).toBeVisible()
    await user.click(screen.getByRole('button', { name: `重置 ${currentTrial.mailboxes[0].address} 的密码` }))
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2))

    expect(screen.getByRole('button', { name: `重置 ${currentTrial.mailboxes[0].address} 的密码` })).toBeDisabled()
    expect(screen.getByRole('button', { name: `重置 ${currentTrial.mailboxes[0].address} 的密码` })).toHaveAttribute('aria-busy', 'true')
    expect(screen.getByRole('button', { name: `重置 ${currentTrial.mailboxes[1].address} 的密码` })).toBeDisabled()
    expect(screen.getByRole('button', { name: '刷新批次' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '升级正式版（免费）' })).toBeDisabled()

    resolveReset(jsonResponse({ credential: reset }))

    expect(await screen.findByRole('button', { name: `显示 ${currentTrial.mailboxes[0].address} 的密码` })).toBeEnabled()
    expect(screen.queryByText('replacement-password')).not.toBeInTheDocument()
    expect(screen.queryByText(currentTrial.mailboxes[1].password)).not.toBeInTheDocument()
  })

  it('shows a recoverable error instead of exporting a batch with missing passwords', async () => {
    const user = userEvent.setup()
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: trialBatch })))
    renderDashboard()

    await screen.findByText(trialBatch.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: '下载邮箱配置' }))

    expect(screen.getByRole('alert')).toHaveTextContent('有 2 个邮箱缺少当前密码，无法导出')
  })

  it('downloads the valid current batch configuration', async () => {
    const user = userEvent.setup()
    const createObjectURL = vi.fn(() => 'blob:mailbox-export')
    const revokeObjectURL = vi.fn()
    vi.stubGlobal('URL', { ...URL, createObjectURL, revokeObjectURL })
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: formalBatch })))
    renderDashboard()

    await screen.findByText(formalBatch.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: '下载邮箱配置' }))

    expect(createObjectURL).toHaveBeenCalledOnce()
    expect(click).toHaveBeenCalledOnce()
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mailbox-export')
  })

  it('renders capacity controls for formal and custom batches but not trial', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: currentTrial })))
    const trialRender = renderDashboard()
    await screen.findByText(currentTrial.mailboxes[0].address)
    expect(screen.queryByRole('heading', { name: '容量管理' })).not.toBeInTheDocument()
    trialRender.unmount()

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: formalBatch })))
    const formalRender = renderDashboard()
    expect(await screen.findByRole('heading', { name: '容量管理' })).toBeVisible()
    formalRender.unmount()

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: customBatch })))
    renderDashboard()
    expect(await screen.findByRole('heading', { name: '容量管理' })).toBeVisible()
    expect(screen.getByText('自定义版')).toBeVisible()
  })

  it('ignores an older refresh after a newer formal upgrade response', async () => {
    const user = userEvent.setup()
    let resolveRefresh!: (response: Response) => void
    const refreshResponse = new Promise<Response>((resolve) => { resolveRefresh = resolve })
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ batch: currentTrial }))
      .mockReturnValueOnce(refreshResponse)
      .mockResolvedValueOnce(jsonResponse({ batch: formalBatch }))
    vi.stubGlobal('fetch', fetchMock)
    renderDashboard()

    await screen.findByText(currentTrial.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: '刷新批次' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2))
    await user.click(screen.getByRole('button', { name: '升级正式版（免费）' }))
    expect(await screen.findByText('正式版')).toBeVisible()

    resolveRefresh(jsonResponse({ batch: currentTrial }))
    await waitFor(() => expect(screen.getByRole('button', { name: '刷新批次' })).toBeEnabled())

    expect(screen.getByText('正式版')).toBeVisible()
    expect(screen.getByText(formalBatch.mailboxes[0].address)).toBeVisible()
  })

  it('ignores an older refresh after a newer capacity response', async () => {
    const user = userEvent.setup()
    let resolveRefresh!: (response: Response) => void
    const refreshResponse = new Promise<Response>((resolve) => { resolveRefresh = resolve })
    const addedMailbox = { id: 'mailbox-added', address: 'added@mail.test', password: 'added-password' }
    const expandedBatch = {
      ...formalBatch,
      kind: 'custom' as const,
      expires_at: '2026-08-02T00:00:00Z',
      mailboxes: [...formalBatch.mailboxes, addedMailbox],
      capacity: { ...formalBatch.capacity, mailbox_units: 2, remaining_days: 2 },
    }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ batch: formalBatch }))
      .mockReturnValueOnce(refreshResponse)
      .mockResolvedValueOnce(jsonResponse({ batch: expandedBatch }))
    vi.stubGlobal('fetch', fetchMock)
    renderDashboard()

    await screen.findByText(formalBatch.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: '刷新批次' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2))
    await user.clear(screen.getByLabelText('剩余天数（1–30）'))
    await user.type(screen.getByLabelText('剩余天数（1–30）'), '2')
    await user.clear(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）'))
    await user.type(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）'), '2')
    await user.type(screen.getByLabelText('兑换码（每行一个）'), 'A\nB\nC\nD')
    await user.click(screen.getByRole('button', { name: '兑换容量' }))
    expect(await screen.findByText(addedMailbox.address)).toBeVisible()
    expect(await screen.findByText('已转换为自定义版，原正式版邮箱与邮件已清理。')).toBeVisible()

    resolveRefresh(jsonResponse({ batch: formalBatch }))
    await waitFor(() => expect(screen.getByRole('button', { name: '刷新批次' })).toBeEnabled())

    expect(screen.getByText('自定义版')).toBeVisible()
    expect(screen.getByText(addedMailbox.address)).toBeVisible()
  })

  it('ignores an older refresh after a newer password reset response', async () => {
    const user = userEvent.setup()
    let resolveRefresh!: (response: Response) => void
    const refreshResponse = new Promise<Response>((resolve) => { resolveRefresh = resolve })
    const reset = { mailbox_id: 'mailbox-1', address: currentTrial.mailboxes[0].address, password: 'newest-password' }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ batch: currentTrial }))
      .mockReturnValueOnce(refreshResponse)
      .mockResolvedValueOnce(jsonResponse({ credential: reset }))
    vi.stubGlobal('fetch', fetchMock)
    renderDashboard()

    await screen.findByText(currentTrial.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: '刷新批次' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2))
    await user.click(screen.getByRole('button', { name: `重置 ${currentTrial.mailboxes[0].address} 的密码` }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3))

    resolveRefresh(jsonResponse({ batch: currentTrial }))
    await waitFor(() => expect(screen.getByRole('button', { name: '刷新批次' })).toBeEnabled())
    await user.click(screen.getByRole('button', { name: `显示 ${currentTrial.mailboxes[0].address} 的密码` }))

    expect(screen.getByText('newest-password')).toBeVisible()
    expect(screen.queryByText(currentTrial.mailboxes[0].password)).not.toBeInTheDocument()
  })
})
