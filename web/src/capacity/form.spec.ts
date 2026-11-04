import { describe, expect, it } from 'vitest'
import { customBatch, formalBatch } from '../test/fixtures'
import { capacityQuote, parseCodes } from './form'

const codes = (count: number) => Array.from({ length: count }, (_, index) => `C${index + 1}`).join('\n')

describe('capacity form helpers', () => {
  it('splits codes on commas, whitespace, and newlines', () => {
    expect(parseCodes(' A\nB, C A ')).toEqual(['A', 'B', 'C', 'A'])
  })

  it('charges the full target U x S x R when a formal batch becomes custom', () => {
    expect(capacityQuote(formalBatch, 2, 2, 1, codes(4), '2026-07-31')).toMatchObject({
      codeCount: 4, priceUSD: 2, addedMailboxes: 10, totalMailboxes: 10, enabled: true,
    })
  })

  it('replaces all formal mailboxes instead of adding to the current count', () => {
    const quote = capacityQuote(formalBatch, 1, 1, 1, codes(1), '2026-07-31')
    expect(quote).toMatchObject({ codeCount: 1, addedMailboxes: 5, totalMailboxes: 5, enabled: true })
  })

  it('derives post-redemption daily limits from the base 15/100 rates', () => {
    const quote = capacityQuote(formalBatch, 2, 2, 1, codes(4), '2026-07-31')
    expect(quote.dailyAfter).toHaveLength(2)
    expect(quote.dailyAfter[0]).toMatchObject({
      date: '2026-07-31', mailbox_units: 2, sending_units: 1, mailbox_hourly_limit: 15, batch_daily_limit: 200,
    })

    const doubled = capacityQuote(formalBatch, 1, 1, 2, codes(2), '2026-07-31')
    expect(doubled.dailyAfter[0]).toMatchObject({
      mailbox_units: 1, sending_units: 2, mailbox_hourly_limit: 30, batch_daily_limit: 200,
    })
  })

  it('previews the expiry as Shanghai today plus the target remaining days', () => {
    const quote = capacityQuote(formalBatch, 2, 1, 1, codes(2), '2026-07-31')
    expect(quote.newExpiresAt).toBe('2026-08-02')
  })

  it('charges only the delta when a custom batch is extended', () => {
    const quote = capacityQuote(customBatch, 4, 3, 2, codes(22), '2026-07-31')
    expect(quote).toMatchObject({
      codeCount: 22, priceUSD: 11, addedMailboxes: 10, totalMailboxes: 15, enabled: true,
      newExpiresAt: '2026-08-04',
    })
    expect(quote.dailyAfter).toHaveLength(4)
    expect(quote.dailyAfter[0]).toMatchObject({
      mailbox_units: 3, sending_units: 2, mailbox_hourly_limit: 30, batch_daily_limit: 600,
    })
  })

  it('matches the documented custom extension example', () => {
    const quote = capacityQuote(customBatch, 4, 81, 2, codes(646), '2026-07-31')
    expect(quote).toMatchObject({ codeCount: 646, enabled: true })
  })

  it('requires the exact code count for a target quote', () => {
    const quote = capacityQuote(formalBatch, 1, 2, 1, codes(1), '2026-07-31')
    expect(quote).toMatchObject({ codeCount: 2, enabled: false, reason: '需要 2 个兑换码，已输入 1 个' })
  })

  it('supports the maximum target capacity', () => {
    const quote = capacityQuote(formalBatch, 30, 99, 2, codes(5940), '2026-07-31')
    expect(quote).toMatchObject({ codeCount: 5940, priceUSD: 2970, enabled: true })
  })

  it('disables an unchanged custom target so no codes are wasted', () => {
    expect(capacityQuote(customBatch, 2, 1, 1, '', '2026-07-31')).toMatchObject({
      enabled: false, codeCount: 0, reason: '目标容量必须大于当前容量',
    })
  })

  it('rejects lowering custom mailbox units, sending units, or remaining days', () => {
    const larger = {
      ...customBatch,
      capacity: { ...customBatch.capacity, mailbox_units: 2, sending_units: 2 },
    }
    expect(capacityQuote(larger, 2, 1, 2, '', '2026-07-31')).toMatchObject({
      enabled: false, reason: '邮箱单元不能低于当前值 2',
    })
    expect(capacityQuote(larger, 2, 2, 1, '', '2026-07-31')).toMatchObject({
      enabled: false, reason: '发件单元不能低于当前值 2',
    })
    expect(capacityQuote(customBatch, 1, 1, 1, '', '2026-07-31')).toMatchObject({
      enabled: false, reason: '剩余天数不能低于当前剩余 2 天',
    })
  })

  it('disables out-of-range target values', () => {
    expect(capacityQuote(formalBatch, 0, 1, 1, 'A', '2026-07-31')).toMatchObject({ enabled: false, reason: '剩余天数必须为 1 到 30' })
    expect(capacityQuote(formalBatch, 31, 1, 1, 'A', '2026-07-31')).toMatchObject({ enabled: false })
    expect(capacityQuote(formalBatch, 1, 0, 1, 'A', '2026-07-31')).toMatchObject({ enabled: false, reason: '邮箱单元必须为 1 到 99' })
    expect(capacityQuote(formalBatch, 1, 100, 1, 'A', '2026-07-31')).toMatchObject({ enabled: false })
    expect(capacityQuote(formalBatch, 1, 1, 0, 'A', '2026-07-31')).toMatchObject({ enabled: false, reason: '发件单元必须为 1 到 2' })
    expect(capacityQuote(formalBatch, 1, 1, 3, 'A B C', '2026-07-31')).toMatchObject({ enabled: false, reason: '发件单元必须为 1 到 2' })
  })

  it('rejects batches without a capacity contract', () => {
    expect(capacityQuote({ ...formalBatch, kind: 'trial', capacity: undefined }, 1, 1, 1, 'A', '2026-07-31')).toMatchObject({
      enabled: false, reason: '当前批次不支持容量兑换',
    })
  })
})
