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
  earliest_redeemable_date: string
}

export interface DailyQuotaView {
  date: string
  added_layers: number
  mail_multiplier: number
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
  kind: 'trial' | 'formal'
  created_at: string
  expires_at: string
  mailboxes: MailboxView[]
  quota: QuotaSummary
  capacity?: CapacitySummary
  daily?: DailyQuotaView[]
  thunderbird: ThunderbirdView
}
