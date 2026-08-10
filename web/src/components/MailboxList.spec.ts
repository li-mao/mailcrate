import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import MailboxList from './MailboxList.vue'
import type { MailboxView } from '../domain/batch'

const mailboxes: MailboxView[] = [
  { id: 'mailbox-1', address: 'first@mail.test', password: 'mailbox-secret' },
  { id: 'mailbox-2', address: 'second@mail.test', password: 'other-secret' },
]
const quota = { mailbox_hourly_limit: 5, batch_lifetime_limit: 20, batch_daily_limit: 0 }

describe('MailboxList', () => {
  beforeEach(() => Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: vi.fn().mockResolvedValue(undefined) },
  }))

  it('keeps each current password masked until its own reveal button is pressed', async () => {
    const user = userEvent.setup()
    render(MailboxList, { props: { mailboxes, quota } })

    expect(screen.queryByText('mailbox-secret')).not.toBeInTheDocument()
    expect(screen.queryByText('other-secret')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /显示 first@mail\.test 的密码/ }))
    expect(screen.getByText('mailbox-secret')).toBeVisible()
    expect(screen.queryByText('other-secret')).not.toBeInTheDocument()
  })

  it('copies a revealed current password', async () => {
    const user = userEvent.setup()
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    render(MailboxList, { props: { mailboxes, quota } })

    await user.click(screen.getByRole('button', { name: /显示 first@mail\.test 的密码/ }))
    await user.click(screen.getByRole('button', { name: /复制 first@mail\.test 的密码/ }))

    expect(writeText).toHaveBeenCalledWith('mailbox-secret')
  })

  it('masks a mailbox and clears copied state when its password changes', async () => {
    const user = userEvent.setup()
    const { container, rerender } = render(MailboxList, { props: { mailboxes, quota } })

    await user.click(screen.getByRole('button', { name: /显示 first@mail\.test 的密码/ }))
    await user.click(screen.getByRole('button', { name: /复制 first@mail\.test 的密码/ }))
    expect(screen.getByText('mailbox-secret')).toBeVisible()
    expect(container.querySelector('.lucide-check')).toBeInTheDocument()

    const replacement = mailboxes.map(mailbox => mailbox.id === 'mailbox-1'
      ? { ...mailbox, password: 'replacement-password' }
      : mailbox)
    await rerender({ mailboxes: replacement, quota })

    expect(screen.queryByText('replacement-password')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /显示 first@mail\.test 的密码/ })).toBeVisible()
    expect(container.querySelector('.lucide-check')).not.toBeInTheDocument()
  })

  it('asks the user to reset a mailbox without a current password and emits that mailbox', async () => {
    const user = userEvent.setup()
    const onReset = vi.fn()
    const missingPassword = { id: 'mailbox-3', address: 'missing@mail.test' }
    render(MailboxList, { props: { mailboxes: [missingPassword], quota, onReset } })

    expect(screen.getByText('当前密码不可用，请重置密码。')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '重置 missing@mail.test 的密码' }))

    expect(onReset).toHaveBeenCalledWith(missingPassword)
  })

  it('paginates mailboxes after the first twenty', async () => {
    const user = userEvent.setup()
    const many = Array.from({ length: 25 }, (_, index) => ({
      id: `mailbox-${index}`, address: `box-${index}@mail.test`,
    }))
    render(MailboxList, { props: { mailboxes: many, quota } })

    expect(screen.getByText('box-0@mail.test')).toBeVisible()
    expect(screen.queryByText('box-20@mail.test')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '下一页' }))
    expect(screen.getByText('box-20@mail.test')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '上一页' }))
    expect(screen.getByText('box-0@mail.test')).toBeVisible()
  })

  it('jumps to the first, last, and a specific page', async () => {
    const user = userEvent.setup()
    const many = Array.from({ length: 45 }, (_, index) => ({
      id: `mailbox-${index}`, address: `box-${index}@mail.test`,
    }))
    render(MailboxList, { props: { mailboxes: many, quota } })

    expect(screen.getByText('第 1 / 3 页')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '下一页' }))
    expect(screen.getByText('box-20@mail.test')).toBeVisible()
    await user.clear(screen.getByLabelText('跳至第几页'))
    await user.type(screen.getByLabelText('跳至第几页'), '3')
    await user.click(screen.getByRole('button', { name: '跳转' }))
    expect(screen.getByText('box-40@mail.test')).toBeVisible()
    expect(screen.getByText('第 3 / 3 页')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '最前' }))
    expect(screen.getByText('box-0@mail.test')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '最后' }))
    expect(screen.getByText('box-40@mail.test')).toBeVisible()
  })

  it('shows the export button in the quota strip and fires onExport', async () => {
    const user = userEvent.setup()
    const onExport = vi.fn()
    render(MailboxList, { props: { mailboxes, quota, onExport } })

    await user.click(screen.getByRole('button', { name: '下载邮箱配置' }))
    expect(onExport).toHaveBeenCalledTimes(1)
  })
})
