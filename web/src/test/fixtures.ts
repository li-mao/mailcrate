export const user = { id: 'user-1', username: 'operator', role: 'user' as const, home_node_id: 'node-01' }
export const admin = { id: 'admin-1', username: 'admin', role: 'admin' as const, home_node_id: '' }

export const trialBatch = {
  id: 'batch-1', kind: 'trial' as const,
  created_at: '2026-07-28T00:00:00Z', expires_at: '2026-07-29T00:00:00Z', extension_count: 0,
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

export const jsonResponse = (body: unknown, status = 200) => new Response(JSON.stringify(body), {
  status,
  headers: { 'Content-Type': 'application/json' },
})
