import { describe, expect, it, vi } from 'vitest'
import { buildMailboxExport, downloadMailboxExport } from './mailbox-config'
import { formalBatch } from '../test/fixtures'

describe('mailbox JSON export', () => {
  it('exports sorted version 1 account configuration with protocol defaults', () => {
    const now = new Date('2026-07-31T10:00:00Z')
    expect(buildMailboxExport(formalBatch, now)).toEqual({
      version: 1,
      batch_id: formalBatch.id,
      exported_at: now.toISOString(),
      expires_at: formalBatch.expires_at,
      accounts: [
        {
          email: 'alpha@mail.test', password: 'password-a',
          imap: { host: 'imap.mail.test', port: 993, security: 'tls' },
          smtp: { host: 'smtp.mail.test', port: 587, security: 'starttls' },
        },
        {
          email: 'zeta@mail.test', password: 'password-z',
          imap: { host: 'imap.mail.test', port: 993, security: 'tls' },
          smtp: { host: 'smtp.mail.test', port: 587, security: 'starttls' },
        },
      ],
    })
  })

  it('rejects the whole export when passwords are missing', () => {
    const missing = { ...formalBatch, mailboxes: formalBatch.mailboxes.map((mailbox, index) => index === 0 ? { ...mailbox, password: undefined } : mailbox) }
    expect(() => buildMailboxExport(missing, new Date())).toThrow('1')
  })

  it('downloads a browser-generated JSON file and revokes its object URL', () => {
    const createObjectURL = vi.fn(() => 'blob:mailbox-export')
    const revokeObjectURL = vi.fn()
    vi.stubGlobal('URL', { ...URL, createObjectURL, revokeObjectURL })
    const click = vi.fn()
    vi.spyOn(document, 'createElement').mockReturnValueOnce(Object.assign(document.createElement('a'), { click }))

    downloadMailboxExport(formalBatch, new Date('2026-07-31T10:00:00Z'))

    expect(createObjectURL).toHaveBeenCalledOnce()
    expect(click).toHaveBeenCalledOnce()
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mailbox-export')
  })
})
