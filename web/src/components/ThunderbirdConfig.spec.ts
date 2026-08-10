import { render, screen } from '@testing-library/vue'
import { describe, expect, it } from 'vitest'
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
    expect(screen.getByText(/网页不提供邮件查看/)).toBeVisible()
    expect(screen.getByRole('link', { name: 'Thunderbird' })).toHaveAttribute('href', 'https://www.thunderbird.net/')
  })

})
