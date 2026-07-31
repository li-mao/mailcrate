import { createPinia } from 'pinia'
import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserDashboard from './UserDashboard.vue'
import { formalBatch, jsonResponse, trialBatch } from '../test/fixtures'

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
    expect(screen.queryByText('trial-password-1')).not.toBeInTheDocument()
    expect(screen.queryByText('trial-password-2')).not.toBeInTheDocument()
  })

  it('replaces only the reset mailbox password in the current batch', async () => {
    const user = userEvent.setup()
    const reset = { mailbox_id: 'mailbox-1', address: currentTrial.mailboxes[0].address, password: 'replacement-password' }
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce(jsonResponse({ batch: currentTrial }))
      .mockResolvedValueOnce(jsonResponse({ credential: reset })))
    renderDashboard()

    await screen.findByText(currentTrial.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: `重置 ${currentTrial.mailboxes[0].address} 的密码` }))
    await user.click(screen.getByRole('button', { name: `显示 ${currentTrial.mailboxes[0].address} 的密码` }))

    expect(screen.getByText('replacement-password')).toBeVisible()
    expect(screen.queryByText(currentTrial.mailboxes[1].password)).not.toBeInTheDocument()
  })

  it('shows a recoverable error instead of exporting a batch with missing passwords', async () => {
    const user = userEvent.setup()
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: trialBatch })))
    renderDashboard()

    await screen.findByText(trialBatch.mailboxes[0].address)
    await user.click(screen.getByRole('button', { name: '导出邮箱配置' }))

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
    await user.click(screen.getByRole('button', { name: '导出邮箱配置' }))

    expect(createObjectURL).toHaveBeenCalledOnce()
    expect(click).toHaveBeenCalledOnce()
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mailbox-export')
  })

  it('renders capacity controls only for formal batches', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: currentTrial })))
    const { unmount } = renderDashboard()
    await screen.findByText(currentTrial.mailboxes[0].address)
    expect(screen.queryByRole('heading', { name: '容量管理' })).not.toBeInTheDocument()
    unmount()

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ batch: formalBatch })))
    renderDashboard()
    expect(await screen.findByRole('heading', { name: '容量管理' })).toBeVisible()
  })
})
