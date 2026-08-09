import type { BatchView, DailyQuotaView } from '../domain/batch'

const mailboxesPerUnit = 5
const unitPriceUSD = 0.5
const maxRentalDays = 30
const maxMailboxUnits = 99
const maxMailboxes = 500
const maxSendingUnits = 2

export interface CapacityQuote {
  codeCount: number
  priceUSD: number
  enabled: boolean
  reason: string
  addedMailboxes: number
  totalMailboxes: number
  newExpiresAt: string
  dailyAfter: DailyQuotaView[]
}

export type CapacityRedemptionRequest = {
  days: number
  mailbox_units: number
  sending_units: number
  codes: string[]
}

export function parseCodes(text: string): string[] {
  return text.trim().split(/[\s,]+/).filter(Boolean)
}

export function capacityQuote(
  batch: BatchView,
  days: number,
  mailboxUnits: number,
  sendingUnits: number,
  codeText: string,
  today = shanghaiToday(),
): CapacityQuote {
  const codes = parseCodes(codeText)
  const codeCount = (mailboxUnits + sendingUnits) * days
  const addedMailboxes = mailboxUnits * mailboxesPerUnit
  const totalMailboxes = batch.mailboxes.length + addedMailboxes
  const base = { codeCount, priceUSD: codeCount * unitPriceUSD, addedMailboxes, totalMailboxes, newExpiresAt: '', dailyAfter: [] as DailyQuotaView[] }
  const fail = (reason: string): CapacityQuote => ({ ...base, enabled: false, reason })

  if (!batch.capacity) return fail('当前批次不支持容量兑换')
  if (!Number.isInteger(days) || days < 1 || days > maxRentalDays) return fail(`天数必须为 1 到 ${maxRentalDays}`)
  if (!Number.isInteger(mailboxUnits) || mailboxUnits < 0 || !Number.isInteger(sendingUnits) || sendingUnits < 0 || mailboxUnits + sendingUnits === 0) {
    return fail('邮箱单元与发件单元至少一个大于 0')
  }
  if (sendingUnits > maxSendingUnits) return fail('发件单元不能超过 2')
  if (batch.capacity.mailbox_units + mailboxUnits > maxMailboxUnits) return fail(`邮箱加量单位不能超过 ${maxMailboxUnits}`)
  if (totalMailboxes > maxMailboxes) return fail(`邮箱总数不能超过 ${maxMailboxes}`)
  if (codes.length !== codeCount) return fail(`需要 ${codeCount} 个兑换码，已输入 ${codes.length} 个`)

  const first = batch.daily?.[0]
  const hourlyBase = first ? first.mailbox_hourly_limit / (1 + first.sending_units) : 15
  const unitBase = first ? first.batch_daily_limit / Math.max(1, first.mailbox_units * (1 + first.sending_units)) : 100
  const windowEnd = addDays(today, days)
  const hasRedemptions = (batch.daily ?? []).some((row) => row.sending_units > 0 || row.mailbox_units > 1)
  const newExpiresAt = hasRedemptions
    ? maxDate(batch.expires_at.slice(0, 10), windowEnd)
    : windowEnd
  const dailyAfter = (batch.daily ?? []).map((row) => {
    const inWindow = row.date >= today && row.date < windowEnd
    const mailboxUnitsAfter = row.mailbox_units + (inWindow ? mailboxUnits : 0)
    const sendingUnitsAfter = row.sending_units + (inWindow ? sendingUnits : 0)
    const multiplier = Math.min(1 + sendingUnitsAfter, 1 + maxSendingUnits)
    return {
      ...row,
      mailbox_units: mailboxUnitsAfter,
      sending_units: sendingUnitsAfter,
      mailbox_hourly_limit: hourlyBase * multiplier,
      batch_daily_limit: unitBase * mailboxUnitsAfter * multiplier,
    }
  })
  return { ...base, enabled: true, reason: '', newExpiresAt, dailyAfter }
}

function shanghaiToday(): string {
  return new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date())
}

function addDays(date: string, days: number): string {
  const [year, month, day] = date.split('-').map(Number)
  return new Date(Date.UTC(year, month - 1, day + days)).toISOString().slice(0, 10)
}

function maxDate(first: string, second: string): string {
  return first > second ? first : second
}
