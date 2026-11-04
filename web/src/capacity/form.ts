import type { BatchView, DailyQuotaView } from '../domain/batch'

const mailboxesPerUnit = 5
const unitPriceUSD = 0.5
const maxRemainingDays = 30
const maxMailboxUnits = 99
const maxMailboxes = 500
const maxSendingUnits = 2
const mailboxHourlyBase = 15
const mailboxDailyUnitBase = 100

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

/**
 * 计算“目标容量”报价。天数、邮箱单元与发件单元都是兑换后的目标值：
 * - 正式版转自定义版：码数 = U × S × R，旧邮箱全部清理且不抵扣。
 * - 自定义版扩容：码数 = U_new × S_new × R_new - U_old × S_old × R_old，
 *   其中 R_old 是当前剩余上海自然日数。
 */
export function capacityQuote(
  batch: BatchView,
  days: number,
  mailboxUnits: number,
  sendingUnits: number,
  codeText: string,
  today = shanghaiToday(),
): CapacityQuote {
  const codes = parseCodes(codeText)
  const capacity = batch.capacity
  const isCustom = batch.kind === 'custom'
  const targetDays = positive(days)
  const targetMailboxUnits = positive(mailboxUnits)
  const targetSendingUnits = positive(sendingUnits)
  const currentMailboxUnits = capacity?.mailbox_units ?? 0
  const currentSendingUnits = capacity?.sending_units ?? 0
  const currentDays = capacity?.remaining_days ?? 0
  const targetVolume = targetDays * targetMailboxUnits * targetSendingUnits
  const currentVolume = isCustom ? currentDays * currentMailboxUnits * currentSendingUnits : 0
  const codeCount = isCustom ? Math.max(0, targetVolume - currentVolume) : targetVolume
  const totalMailboxes = targetMailboxUnits * mailboxesPerUnit
  const addedMailboxes = isCustom
    ? Math.max(0, (targetMailboxUnits - currentMailboxUnits) * mailboxesPerUnit)
    : totalMailboxes
  const newExpiresAt = addDays(today, targetDays)
  const base: CapacityQuote = {
    codeCount,
    priceUSD: codeCount * unitPriceUSD,
    enabled: false,
    reason: '',
    addedMailboxes,
    totalMailboxes,
    newExpiresAt,
    dailyAfter: [],
  }
  const fail = (reason: string): CapacityQuote => ({ ...base, enabled: false, reason })

  if (!capacity) return fail('当前批次不支持容量兑换')
  if (batch.kind !== 'formal' && !isCustom) return fail('当前批次类型不支持容量兑换')
  if (!Number.isInteger(days) || days < 1 || days > maxRemainingDays) {
    return fail(`剩余天数必须为 1 到 ${maxRemainingDays}`)
  }
  if (!Number.isInteger(mailboxUnits) || mailboxUnits < 1 || mailboxUnits > maxMailboxUnits) {
    return fail(`邮箱单元必须为 1 到 ${maxMailboxUnits}`)
  }
  if (mailboxUnits * mailboxesPerUnit > maxMailboxes) return fail(`邮箱总数不能超过 ${maxMailboxes}`)
  if (!Number.isInteger(sendingUnits) || sendingUnits < 1 || sendingUnits > maxSendingUnits) {
    return fail(`发件单元必须为 1 到 ${maxSendingUnits}`)
  }
  if (isCustom) {
    if (mailboxUnits < currentMailboxUnits) return fail(`邮箱单元不能低于当前值 ${currentMailboxUnits}`)
    if (sendingUnits < currentSendingUnits) return fail(`发件单元不能低于当前值 ${currentSendingUnits}`)
    if (days < currentDays) return fail(`剩余天数不能低于当前剩余 ${currentDays} 天`)
    if (codeCount <= 0) return fail('目标容量必须大于当前容量')
  }
  if (codes.length !== codeCount) return fail(`需要 ${codeCount} 个兑换码，已输入 ${codes.length} 个`)

  const dailyAfter = Array.from({ length: days }, (_, index) => {
    const date = addDays(today, index)
    return {
      date,
      mailbox_units: mailboxUnits,
      sending_units: sendingUnits,
      mailbox_hourly_limit: mailboxHourlyBase * sendingUnits,
      batch_daily_limit: mailboxDailyUnitBase * mailboxUnits * sendingUnits,
    }
  })
  return { ...base, enabled: true, reason: '', dailyAfter }
}

function positive(value: number): number {
  return Number.isInteger(value) && value > 0 ? value : 0
}

function shanghaiToday(): string {
  return new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date())
}

function addDays(date: string, days: number): string {
  const [year, month, day] = date.split('-').map(Number)
  return new Date(Date.UTC(year, month - 1, day + days)).toISOString().slice(0, 10)
}
