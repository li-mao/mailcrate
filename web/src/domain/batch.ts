export interface MailboxView {
  id: string
  address: string
  nickname?: string
  password?: string
}

export interface QuotaSummary {
  mailbox_hourly_limit: number
  batch_lifetime_limit: number
  batch_daily_limit: number
}

export interface CapacitySummary {
  mailbox_units: number
  max_mailbox_units: number
  sending_units: number
  max_sending_units: number
  remaining_days: number
  max_remaining_days: number
}

export interface DailyQuotaView {
  date: string
  mailbox_units: number
  sending_units: number
  mailbox_hourly_limit: number
  batch_daily_limit: number
}

export interface ThunderbirdView {
  smtp_hostname: string
  smtp_port: number
  smtp_encryption: string
  imap_hostname: string
  imap_port: number
  imap_encryption: string
}

export interface BatchView {
  id: string
  kind: 'trial' | 'formal' | 'custom'
  created_at: string
  expires_at: string
  mailboxes: MailboxView[]
  quota: QuotaSummary
  capacity?: CapacitySummary
  daily?: DailyQuotaView[]
  thunderbird: ThunderbirdView
}
