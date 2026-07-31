import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import CapacityManager from './CapacityManager.vue'
import { formalBatch } from '../test/fixtures'

describe('CapacityManager', () => {
  it('previews and redeems mailbox capacity with parsed codes', async () => {
    const user = userEvent.setup()
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: formalBatch, busy: false, redeem } })

    expect(screen.getByText('当前邮箱 2 个')).toBeVisible()
    expect(screen.getByText('邮箱加量单位 0 / 99')).toBeVisible()
    await user.type(screen.getByLabelText('邮箱兑换码'), 'A\nB')
    expect(screen.getByText('需要 2 个兑换码，价格 USD 1.00')).toBeVisible()
    expect(screen.getByText('新增邮箱 10 个，总计 12 个')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '兑换邮箱容量' }))

    expect(redeem).toHaveBeenCalledWith({ purpose: 'mailbox', codes: ['A', 'B'] })
    expect(screen.getByLabelText('邮箱兑换码')).toHaveValue('')
  })

  it('previews and redeems sending capacity for the requested dates and layers', async () => {
    const user = userEvent.setup()
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: formalBatch, busy: false, redeem } })

    await user.type(screen.getByLabelText('发信兑换码'), 'A\nB')
    await user.clear(screen.getByLabelText('连续天数'))
    await user.type(screen.getByLabelText('连续天数'), '2')
    expect(screen.getByText('需要 2 个兑换码，价格 USD 1.00')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '兑换发信容量' }))

    expect(redeem).toHaveBeenCalledWith({
      purpose: 'sending', codes: ['A', 'B'], start_date: '2026-07-31', day_count: 2, layer_count: 1,
    })
    expect(screen.getByLabelText('发信兑换码')).toHaveValue('')
  })

  it('disables both capacity mutations while another mutation is active', async () => {
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: formalBatch, busy: true, redeem } })

    expect(screen.getByLabelText('邮箱兑换码')).toBeDisabled()
    expect(screen.getByLabelText('发信兑换码')).toBeDisabled()
    expect(screen.getByRole('button', { name: '兑换邮箱容量' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '兑换发信容量' })).toBeDisabled()
    expect(redeem).not.toHaveBeenCalled()
  })

  it('defaults and constrains sending dates from the server capacity window', () => {
    const formalDayTwo = {
      ...formalBatch,
      capacity: { ...formalBatch.capacity, earliest_redeemable_date: '2026-08-01' },
    }
    render(CapacityManager, { props: { batch: formalDayTwo, busy: false, redeem: vi.fn().mockResolvedValue(true) } })

    expect(screen.getByLabelText('开始日期')).toHaveValue('2026-08-01')
    expect(screen.getByLabelText('开始日期')).toHaveAttribute('min', '2026-08-01')
    expect(screen.getByLabelText('开始日期')).toHaveAttribute('max', '2026-08-06')
  })
})
