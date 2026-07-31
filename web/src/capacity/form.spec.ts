import { describe, expect, it } from 'vitest'
import { formalBatch } from '../test/fixtures'
import { mailboxQuote, parseCodes, sendingQuote } from './form'

describe('capacity form helpers', () => {
  it('splits codes on commas, whitespace, and newlines without deduplicating', () => {
    expect(parseCodes(' A\nB, C A ')).toEqual(['A', 'B', 'C', 'A'])
  })

  it('previews mailbox units at five mailboxes and half a dollar per code', () => {
    expect(mailboxQuote(formalBatch, 'A\nB')).toMatchObject({
      codeCount: 2, addedMailboxes: 10, totalMailboxes: 12, priceUSD: 1, enabled: true,
    })
  })

  it('previews sending units as a date by layer and half a dollar per code', () => {
    expect(sendingQuote(formalBatch, '2026-07-31', 3, 2)).toMatchObject({
      codeCount: 6, priceUSD: 3, enabled: true,
    })
  })

  it('disables sending for a trial batch even when it contains daily data', () => {
    const trialWithDaily = { ...formalBatch, kind: 'trial' as const }
    expect(sendingQuote(trialWithDaily, '2026-07-31', 1, 1)).toMatchObject({
      enabled: false, reason: '当前批次不支持容量兑换',
    })
  })

  it('disables malformed dates, ranges outside daily coverage, and 99-unit overflow', () => {
    expect(sendingQuote(formalBatch, '2026-02-30', 1, 1)).toMatchObject({ enabled: false, reason: '开始日期无效' })
    expect(sendingQuote(formalBatch, '2026-08-06', 2, 1)).toMatchObject({ enabled: false, reason: '日期范围不在当前批次内' })
    const nearLimit = { ...formalBatch, capacity: { ...formalBatch.capacity, mailbox_units: 98 } }
    expect(mailboxQuote(nearLimit, 'A\nB')).toMatchObject({ enabled: false, reason: '邮箱加量单位不能超过 99' })
  })

  it('disables sending when an existing date would exceed three added layers', () => {
    const existingLayers = { ...formalBatch, daily: formalBatch.daily!.map((entry, index) => index === 0 ? { ...entry, added_layers: 2 } : entry) }
    expect(sendingQuote(existingLayers, '2026-07-31', 1, 2)).toMatchObject({ enabled: false, reason: '每日加量层数不能超过 3' })
  })

  it('uses the server earliest date and preserves the inclusive formal interval end', () => {
    const formalDayTwo = {
      ...formalBatch,
      capacity: { ...formalBatch.capacity, earliest_redeemable_date: '2026-08-01' },
    }

    expect(sendingQuote(formalDayTwo, '2026-07-31', 1, 1)).toMatchObject({
      enabled: false, reason: '日期早于当前可兑换日期',
    })
    expect(sendingQuote(formalDayTwo, '2026-08-05', 2, 1)).toMatchObject({
      enabled: true, endDate: '2026-08-06',
    })
    expect(sendingQuote(formalDayTwo, '2026-08-06', 2, 1)).toMatchObject({
      enabled: false, reason: '日期范围不在当前批次内',
    })
  })
})
