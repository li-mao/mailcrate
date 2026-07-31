export const user = { id: 'user-1', username: 'operator', role: 'user' as const }
export const admin = { id: 'admin-1', username: 'admin', role: 'admin' as const }

export const trialBatch = {
  id: 'batch-1', kind: 'trial' as const,
  created_at: '2026-07-28T00:00:00Z', expires_at: '2026-07-29T00:00:00Z',
  mailboxes: [
    { id: 'mailbox-1', address: 'first-very-long-identifier@mail.test' },
    { id: 'mailbox-2', address: 'second@mail.test' },
  ],
  quota: { mailbox_hourly_limit: 5, batch_lifetime_limit: 20, batch_daily_limit: 0 },
  thunderbird: {
    smtp_hostname: 'smtp.node-01.mail.test', smtp_port: 587, smtp_encryption: 'starttls',
    imap_hostname: 'imap.node-01.mail.test', imap_port: 993, imap_encryption: 'tls',
  },
}

export const trialCredentials = trialBatch.mailboxes.map((mailbox, index) => ({
  mailbox_id: mailbox.id, address: mailbox.address, password: `one-time-${index + 1}`,
}))

export const formalBatch = {
  id: 'batch-formal', kind: 'formal' as const,
  created_at: '2026-07-31T00:00:00Z', expires_at: '2026-08-07T00:00:00Z',
  mailboxes: [
    { id: 'mailbox-z', address: 'zeta@mail.test', password: 'password-z' },
    { id: 'mailbox-a', address: 'alpha@mail.test', password: 'password-a' },
  ],
  quota: { mailbox_hourly_limit: 15, batch_lifetime_limit: 0, batch_daily_limit: 100 },
  capacity: { mailbox_units: 0, max_mailbox_units: 99 },
  daily: Array.from({ length: 7 }, (_, index) => {
    const date = new Date(Date.UTC(2026, 6, 31 + index)).toISOString().slice(0, 10)
    return { date, added_layers: 0, mail_multiplier: 1, mailbox_hourly_limit: 15, batch_daily_limit: 100 }
  }),
  thunderbird: {
    smtp_hostname: 'smtp.mail.test', smtp_port: 587, smtp_encryption: 'starttls',
    imap_hostname: 'imap.mail.test', imap_port: 993, imap_encryption: 'tls',
  },
}

export const jsonResponse = (body: unknown, status = 200) => new Response(JSON.stringify(body), {
  status,
  headers: { 'Content-Type': 'application/json' },
})
