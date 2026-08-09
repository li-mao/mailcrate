import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import CapacityManager from './CapacityManager.vue'
import { formalBatch } from '../test/fixtures'

describe('CapacityManager', () => {
  it('previews and redeems unit-day capacity with parsed codes', async () => {
    const user = userEvent.setup()
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: formalBatch, busy: false, redeem } })

    expect(screen.getByText('当前邮箱 2 个')).toBeVisible()
    expect(screen.getByText('邮箱加量单位 0 / 99')).toBeVisible()
    await user.clear(screen.getByLabelText('天数（1–30）'))
    await user.type(screen.getByLabelText('天数（1–30）'), '2')
    await user.type(screen.getByLabelText('邮箱单元（每单元 5 个邮箱）'), '1')
    await user.type(screen.getByLabelText('发件单元（最多 2，倍率 +1）'), '1')
    await user.type(screen.getByLabelText('兑换码（每行一个）'), 'A\nB\nC\nD')

    expect(screen.getByText('需要 4 个兑换码，价格 USD 2.00')).toBeVisible()
    expect(screen.getByText('新增邮箱 5 个，总计 7 个')).toBeVisible()
    expect(screen.getByText(/批次将于 .* 到期；开始兑换后免费 7 天窗口将被兑换窗口替换/)).toBeVisible()
    await user.click(screen.getByRole('button', { name: '兑换容量' }))

    expect(redeem).toHaveBeenCalledWith({ days: 2, mailbox_units: 1, sending_units: 1, codes: ['A', 'B', 'C', 'D'] })
    expect(screen.getByLabelText('兑换码（每行一个）')).toHaveValue('')
  })

  it('requires the exact code count before enabling the submit button', async () => {
    const user = userEvent.setup()
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: formalBatch, busy: false, redeem } })

    await user.type(screen.getByLabelText('邮箱单元（每单元 5 个邮箱）'), '1')
    await user.type(screen.getByLabelText('兑换码（每行一个）'), 'A\nB')
    expect(screen.getByRole('button', { name: '兑换容量' })).toBeDisabled()
    expect(screen.getByText('需要 1 个兑换码，已输入 2 个')).toBeVisible()
  })

  it('disables the form while another mutation is active', () => {
    render(CapacityManager, { props: { batch: formalBatch, busy: true, redeem: vi.fn() } })

    expect(screen.getByLabelText('天数（1–30）')).toBeDisabled()
    expect(screen.getByLabelText('邮箱单元（每单元 5 个邮箱）')).toBeDisabled()
    expect(screen.getByLabelText('发件单元（最多 2，倍率 +1）')).toBeDisabled()
    expect(screen.getByLabelText('兑换码（每行一个）')).toBeDisabled()
    expect(screen.getByRole('button', { name: '兑换容量' })).toBeDisabled()
  })

  it('constrains days to the 30-day rental cap', () => {
    render(CapacityManager, { props: { batch: formalBatch, busy: false, redeem: vi.fn() } })

    expect(screen.getByLabelText('天数（1–30）')).toHaveAttribute('max', '30')
    expect(screen.getByLabelText('发件单元（最多 2，倍率 +1）')).toHaveAttribute('max', '2')
  })
})
