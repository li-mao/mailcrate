import type { BatchView, DailyQuotaView } from '../domain/batch'

const mailboxesPerUnit = 5
const maxMailboxes = 500
const unitPriceUSD = 0.5
const maxDailyAddedLayers = 3

export interface CapacityQuote {
  codeCount: number
  priceUSD: number
  enabled: boolean
  reason: string
  addedMailboxes?: number
  totalMailboxes?: number
  mailboxUnits?: number
  maxMailboxUnits?: number
  startDate?: string
  endDate?: string
  dayCount?: number
  layerCount?: number
  dates?: DailyQuotaView[]
}

export type CapacityRedemptionRequest =
  | { purpose: 'mailbox'; codes: string[] }
  | { purpose: 'sending'; codes: string[]; start_date: string; day_count: number; layer_count: number }

export function parseCodes(text: string): string[] {
  return text.trim().split(/[\s,]+/).filter(Boolean)
}

export function mailboxQuote(batch: BatchView, codeText: string): CapacityQuote {
  const codeCount = parseCodes(codeText).length
  const addedMailboxes = codeCount * mailboxesPerUnit
  const totalMailboxes = batch.mailboxes.length + addedMailboxes
  const base = {
    codeCount,
    priceUSD: codeCount * unitPriceUSD,
    addedMailboxes,
    totalMailboxes,
  }

  if (!batch.capacity) return { ...base, enabled: false, reason: '当前批次不支持容量兑换' }
  const mailboxUnits = batch.capacity.mailbox_units + codeCount
  const maxMailboxUnits = batch.capacity.max_mailbox_units
  const preview = { ...base, mailboxUnits, maxMailboxUnits }
  if (codeCount === 0) return { ...preview, enabled: false, reason: '请输入兑换码' }
  if (mailboxUnits > maxMailboxUnits) {
    return { ...preview, enabled: false, reason: `邮箱加量单位不能超过 ${maxMailboxUnits}` }
  }
  if (totalMailboxes > maxMailboxes) return { ...preview, enabled: false, reason: `邮箱总数不能超过 ${maxMailboxes}` }
  return { ...preview, enabled: true, reason: '' }
}

export function sendingQuote(batch: BatchView, startDate: string, dayCount: number, layerCount: number): CapacityQuote {
  const validDayCount = Number.isInteger(dayCount) && dayCount >= 1 && dayCount <= 7
  const validLayerCount = Number.isInteger(layerCount) && layerCount >= 1 && layerCount <= maxDailyAddedLayers
  const codeCount = validDayCount && validLayerCount ? dayCount * layerCount : 0
  const base = { codeCount, priceUSD: codeCount * unitPriceUSD, startDate, dayCount, layerCount }

  if (!isCalendarDate(startDate)) return { ...base, enabled: false, reason: '开始日期无效' }
  if (!validDayCount) return { ...base, enabled: false, reason: '连续天数必须为 1 到 7' }
  if (!validLayerCount) return { ...base, enabled: false, reason: '增加层数必须为 1 到 3' }
  if (batch.kind !== 'formal' || !batch.capacity || !batch.daily) return { ...base, enabled: false, reason: '当前批次不支持容量兑换' }
  if (startDate < batch.capacity.earliest_redeemable_date) {
    return { ...base, enabled: false, reason: '日期早于当前可兑换日期' }
  }

  const requestedDates = continuousDates(startDate, dayCount)
  const datesByValue = new Map(batch.daily.map(daily => [daily.date, daily]))
  const dates = requestedDates.map(date => datesByValue.get(date))
  if (dates.some((date): date is undefined => date === undefined)) {
    return { ...base, enabled: false, reason: '日期范围不在当前批次内' }
  }
  const coveredDates = dates as DailyQuotaView[]
  const overflowingDate = coveredDates.find(date => date.added_layers + layerCount > maxDailyAddedLayers)
  if (overflowingDate) return { ...base, dates: coveredDates, enabled: false, reason: '每日加量层数不能超过 3' }

  return {
    ...base,
    dates: coveredDates,
    endDate: requestedDates.at(-1),
    enabled: true,
    reason: '',
  }
}

function isCalendarDate(value: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false
  const date = new Date(`${value}T00:00:00.000Z`)
  return !Number.isNaN(date.valueOf()) && date.toISOString().slice(0, 10) === value
}

function continuousDates(startDate: string, dayCount: number): string[] {
  const start = new Date(`${startDate}T00:00:00.000Z`)
  return Array.from({ length: dayCount }, (_, index) => {
    const date = new Date(start)
    date.setUTCDate(start.getUTCDate() + index)
    return date.toISOString().slice(0, 10)
  })
}
