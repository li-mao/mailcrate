import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import ThunderbirdConfig from './ThunderbirdConfig.vue'

const config = {
  smtp_hostname: 'smtp.mail.test', smtp_port: 587, smtp_encryption: 'starttls',
  imap_hostname: 'imap.mail.test', imap_port: 993, imap_encryption: 'tls',
}

describe('ThunderbirdConfig', () => {
  it('renders connection settings without an export action by default', () => {
    render(ThunderbirdConfig, { props: { config } })

    expect(screen.getByText('smtp.mail.test')).toBeVisible()
    expect(screen.getByText('imap.mail.test')).toBeVisible()
    expect(screen.queryByRole('button', { name: '下载邮箱配置' })).not.toBeInTheDocument()
  })

  it('fires onExport from the download button when provided', async () => {
    const user = userEvent.setup()
    const onExport = vi.fn()
    render(ThunderbirdConfig, { props: { config, onExport } })

    await user.click(screen.getByRole('button', { name: '下载邮箱配置' }))
    expect(onExport).toHaveBeenCalledTimes(1)
  })
})
