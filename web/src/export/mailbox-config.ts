import type { BatchView } from '../domain/batch'

export interface MailboxExportAccount {
  email: string
  password: string
  imap: { host: string; port: 993; security: 'tls' }
  smtp: { host: string; port: 587; security: 'starttls' }
}

export interface MailboxExport {
  version: 1
  batch_id: string
  exported_at: string
  expires_at: string
  accounts: MailboxExportAccount[]
}

export function buildMailboxExport(batch: BatchView, exportedAt: Date): MailboxExport {
  const missingPasswords = batch.mailboxes.filter(({ password }) => !password).length
  if (missingPasswords > 0) {
    throw new Error(`有 ${missingPasswords} 个邮箱缺少当前密码，无法导出`)
  }

  return {
    version: 1,
    batch_id: batch.id,
    exported_at: exportedAt.toISOString(),
    expires_at: batch.expires_at,
    accounts: [...batch.mailboxes]
      .sort((left, right) => left.address.localeCompare(right.address))
      .map(mailbox => ({
        email: mailbox.address,
        password: mailbox.password!,
        imap: { host: batch.thunderbird.imap_hostname, port: 993, security: 'tls' },
        smtp: { host: batch.thunderbird.smtp_hostname, port: 587, security: 'starttls' },
      })),
  }
}

export function downloadMailboxExport(batch: BatchView, exportedAt = new Date()): void {
  const data = buildMailboxExport(batch, exportedAt)
  const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = `mailsendbox-${batch.id}.json`
  anchor.style.display = 'none'

  document.body.append(anchor)
  try {
    anchor.click()
  } finally {
    anchor.remove()
    URL.revokeObjectURL(url)
  }
}
