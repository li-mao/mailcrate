import { describe, expect, it } from 'vitest'
import type { BatchView, CapacitySummary, DailyQuotaView, MailboxView, ThunderbirdView } from './batch'
import { formalBatch, trialBatch } from '../test/fixtures'

describe('current batch view contracts', () => {
  it('accepts the current trial and formal JSON contracts', () => {
    const trial: BatchView = trialBatch
    const formal: BatchView = formalBatch
    const mailbox: MailboxView = formal.mailboxes[0]
    const capacity: CapacitySummary = formal.capacity!
    const daily: DailyQuotaView = formal.daily![0]
    const thunderbird: ThunderbirdView = formal.thunderbird

    expect(trial.kind).toBe('trial')
    expect(formal.kind).toBe('formal')
    expect(mailbox.password).toBe('password-z')
    expect(capacity.max_mailbox_units).toBe(99)
    expect(capacity.earliest_redeemable_date).toBe('2026-07-31')
    expect(daily.mail_multiplier).toBe(1)
    expect(thunderbird.imap_encryption).toBe('tls')
  })
})
