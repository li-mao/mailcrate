import { describe, expect, it } from 'vitest'
import { formalBatch } from '../test/fixtures'
import { capacityQuote, parseCodes } from './form'

describe('capacity form helpers', () => {
  it('splits codes on commas, whitespace, and newlines', () => {
    expect(parseCodes(' A\nB, C A ')).toEqual(['A', 'B', 'C', 'A'])
  })

  it('quotes unit-day redemption with fixed code count', () => {
    expect(capacityQuote(formalBatch, 2, 1, 1, 'A B C D', '2026-07-31')).toMatchObject({
      codeCount: 4, priceUSD: 2, addedMailboxes: 5, totalMailboxes: 7, enabled: true,
    })
  })

  it('derives post-redemption daily limits', () => {
    const quote = capacityQuote(formalBatch, 2, 1, 1, 'A B C D', '2026-07-31')
    expect(quote.dailyAfter?.[0]).toMatchObject({
      mailbox_units: 2, sending_units: 1, mailbox_hourly_limit: 30, batch_daily_limit: 400,
    })
  })

  it('previews the replacement expiry for a fresh batch', () => {
    const quote = capacityQuote(formalBatch, 2, 1, 1, 'A B C D', '2026-07-31')
    expect(quote.newExpiresAt).toBe('2026-08-02')
  })

  it('disables invalid days and unit ranges', () => {
    expect(capacityQuote(formalBatch, 0, 1, 0, 'A', '2026-07-31')).toMatchObject({ enabled: false })
    expect(capacityQuote(formalBatch, 31, 1, 0, 'A', '2026-07-31')).toMatchObject({ enabled: false })
    expect(capacityQuote(formalBatch, 1, 0, 3, 'A B C', '2026-07-31')).toMatchObject({ enabled: false, reason: '发件单元不能超过 2' })
    expect(capacityQuote(formalBatch, 1, 1, 1, 'A', '2026-07-31')).toMatchObject({ enabled: false })
  })
})
