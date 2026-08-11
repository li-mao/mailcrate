import { createPinia } from 'pinia'
import { render, screen } from '@testing-library/vue'
import { describe, expect, it } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import HelpView from './HelpView.vue'

const router = createRouter({
  history: createMemoryHistory(),
  routes: [
    { path: '/', component: { template: '<div>home</div>' } },
    { path: '/help', component: HelpView },
  ],
})

describe('HelpView', () => {
  it('documents Thunderbird settings and code examples', () => {
    render(HelpView, { global: { plugins: [createPinia(), router] } })

    expect(screen.getByRole('heading', { name: 'Thunderbird 配置' })).toBeVisible()
    expect(screen.getByRole('link', { name: 'Thunderbird' })).toHaveAttribute('href', 'https://www.thunderbird.net/')
    expect(screen.getByText('收件（IMAP）')).toBeVisible()
    expect(screen.getByText('发件（SMTP）')).toBeVisible()
    expect(screen.getByText('2525')).toBeVisible()
    expect(screen.getByText('1143')).toBeVisible()
    expect(screen.getByText('STARTTLS')).toBeVisible()
    expect(screen.getByText('SSL/TLS')).toBeVisible()

    expect(screen.getByRole('heading', { name: 'Python（标准库 smtplib / imaplib）' })).toBeVisible()
    expect(screen.getByRole('heading', { name: 'JavaScript（nodemailer / imapflow）' })).toBeVisible()
    expect(screen.getByText(/smtplib\.SMTP\('smtp\.mailcrate\.dev', 2525\)/)).toBeVisible()
    expect(screen.getByText(/IMAP4_SSL\('imap\.mailcrate\.dev', 1143\)/)).toBeVisible()
  })
})
