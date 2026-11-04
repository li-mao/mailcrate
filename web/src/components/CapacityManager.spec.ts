import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import CapacityManager from './CapacityManager.vue'
import { customBatch, formalBatch } from '../test/fixtures'

const codes = (count: number) => Array.from({ length: count }, (_, index) => `C${index + 1}`).join('\n')

describe('CapacityManager', () => {
  it('prefills a formal batch with 1/1/1 and submits target capacity', async () => {
    const user = userEvent.setup()
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: formalBatch, busy: false, redeem } })

    expect(screen.getByText('当前邮箱 2 个')).toBeVisible()
    expect(screen.getByText('邮箱单元 1 / 99')).toBeVisible()
    expect(screen.getByText('发件单元 1 / 2')).toBeVisible()
    expect(screen.getByText('剩余 7 天')).toBeVisible()
    expect(screen.getByLabelText('剩余天数（1–30）')).toHaveValue(1)
    expect(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）')).toHaveValue(1)
    expect(screen.getByLabelText('发件单元（1–2，总发信倍率）')).toHaveValue(1)
    expect(screen.getByText(/兑换后会删除正式版全部邮箱与邮件，剩余时间不抵扣/)).toBeVisible()

    await user.clear(screen.getByLabelText('剩余天数（1–30）'))
    await user.type(screen.getByLabelText('剩余天数（1–30）'), '2')
    await user.clear(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）'))
    await user.type(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）'), '2')
    await user.type(screen.getByLabelText('兑换码（每行一个）'), codes(4))

    expect(screen.getByText('目标容量：邮箱单元 2 · 发件单元 1 · 剩余 2 天')).toBeVisible()
    expect(screen.getByText('需要 4 个兑换码，价格 USD 2.00')).toBeVisible()
    expect(screen.getByText('新增邮箱 10 个，总计 10 个')).toBeVisible()
    expect(screen.getByText(/批次将于 2026-.* 到期（目标剩余 2 天）/)).toBeVisible()
    await user.click(screen.getByRole('button', { name: '兑换容量' }))

    expect(redeem).toHaveBeenCalledWith({ days: 2, mailbox_units: 2, sending_units: 1, codes: ['C1', 'C2', 'C3', 'C4'] })
    expect(screen.getByLabelText('兑换码（每行一个）')).toHaveValue('')
  })

  it('prefills a custom batch with its current capacity and charges only the delta', async () => {
    const user = userEvent.setup()
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: customBatch, busy: false, redeem } })

    expect(screen.getByText('自定义版容量')).toBeVisible()
    expect(screen.getByLabelText('剩余天数（1–30）')).toHaveValue(2)
    expect(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）')).toHaveValue(1)
    expect(screen.getByLabelText('发件单元（1–2，总发信倍率）')).toHaveValue(1)
    expect(screen.getByRole('button', { name: '兑换容量' })).toBeDisabled()
    expect(screen.getByText('目标容量必须大于当前容量')).toBeVisible()
    expect(screen.queryByText(/兑换后会删除正式版全部邮箱与邮件/)).not.toBeInTheDocument()

    await user.clear(screen.getByLabelText('剩余天数（1–30）'))
    await user.type(screen.getByLabelText('剩余天数（1–30）'), '4')
    await user.clear(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）'))
    await user.type(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）'), '3')
    await user.clear(screen.getByLabelText('发件单元（1–2，总发信倍率）'))
    await user.type(screen.getByLabelText('发件单元（1–2，总发信倍率）'), '2')
    await user.type(screen.getByLabelText('兑换码（每行一个）'), codes(22))

    expect(screen.getByText('需要 22 个兑换码，价格 USD 11.00')).toBeVisible()
    expect(screen.getByText('新增邮箱 10 个，总计 15 个')).toBeVisible()
    await user.click(screen.getByRole('button', { name: '兑换容量' }))

    expect(redeem).toHaveBeenCalledWith({ days: 4, mailbox_units: 3, sending_units: 2, codes: Array.from({ length: 22 }, (_, index) => `C${index + 1}`) })
  })

  it('requires the exact code count before enabling the submit button', async () => {
    const user = userEvent.setup()
    const redeem = vi.fn().mockResolvedValue(true)
    render(CapacityManager, { props: { batch: formalBatch, busy: false, redeem } })

    await user.type(screen.getByLabelText('兑换码（每行一个）'), 'A\nB')
    expect(screen.getByRole('button', { name: '兑换容量' })).toBeDisabled()
    expect(screen.getByText('需要 1 个兑换码，已输入 2 个')).toBeVisible()
  })

  it('disables the form while another mutation is active', () => {
    render(CapacityManager, { props: { batch: formalBatch, busy: true, redeem: vi.fn() } })

    expect(screen.getByLabelText('剩余天数（1–30）')).toBeDisabled()
    expect(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）')).toBeDisabled()
    expect(screen.getByLabelText('发件单元（1–2，总发信倍率）')).toBeDisabled()
    expect(screen.getByLabelText('兑换码（每行一个）')).toBeDisabled()
    expect(screen.getByRole('button', { name: '兑换容量' })).toBeDisabled()
  })

  it('constrains targets to the documented capacity limits', () => {
    render(CapacityManager, { props: { batch: customBatch, busy: false, redeem: vi.fn() } })

    expect(screen.getByLabelText('剩余天数（1–30）')).toHaveAttribute('max', '30')
    expect(screen.getByLabelText('剩余天数（1–30）')).toHaveAttribute('min', '2')
    expect(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）')).toHaveAttribute('max', '99')
    expect(screen.getByLabelText('邮箱单元（1–99，每单元 5 个邮箱）')).toHaveAttribute('min', '1')
    expect(screen.getByLabelText('发件单元（1–2，总发信倍率）')).toHaveAttribute('max', '2')
    expect(screen.getByLabelText('发件单元（1–2，总发信倍率）')).toHaveAttribute('min', '1')
  })
})
