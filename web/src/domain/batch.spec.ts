import { describe, expect, it } from 'vitest'
import type { BatchView, CapacitySummary, DailyQuotaView, MailboxView, ThunderbirdView } from './batch'
import { customBatch, formalBatch, trialBatch } from '../test/fixtures'

describe('current batch view contracts', () => {
  it('accepts the current trial, formal, and custom JSON contracts', () => {
    const trial: BatchView = trialBatch
    const formal: BatchView = formalBatch
    const custom: BatchView = customBatch
    const mailbox: MailboxView = formal.mailboxes[0]
    const capacity: CapacitySummary = formal.capacity!
    const customCapacity: CapacitySummary = custom.capacity!
    const daily: DailyQuotaView = formal.daily![0]
    const thunderbird: ThunderbirdView = formal.thunderbird

    expect(trial.kind).toBe('trial')
    expect(formal.kind).toBe('formal')
    expect(custom.kind).toBe('custom')
    expect(mailbox.password).toBe('password-z')
    expect(capacity.mailbox_units).toBe(1)
    expect(capacity.max_mailbox_units).toBe(99)
    expect(capacity.sending_units).toBe(1)
    expect(capacity.max_sending_units).toBe(2)
    expect(capacity.remaining_days).toBe(7)
    expect(capacity.max_remaining_days).toBe(30)
    expect(customCapacity.remaining_days).toBe(2)
    expect(daily.sending_units).toBe(1)
    expect(daily.mailbox_hourly_limit).toBe(15)
    expect(thunderbird.imap_encryption).toBe('tls')
  })
})
