import { createPinia } from 'pinia'
import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import LandingView from './LandingView.vue'
import LoginView from './LoginView.vue'

const router = createRouter({
  history: createMemoryHistory(),
  routes: [
    { path: '/', component: LandingView },
    { path: '/login', component: LoginView },
    { path: '/help', component: { template: '<div>help</div>' } },
  ],
})

function stubProviders(github: boolean) {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ github }), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  })))
}

describe('LandingView', () => {
  beforeEach(() => stubProviders(false))

  it('introduces the product features with a login entry', async () => {
    const user = userEvent.setup()
    render(LandingView, { global: { plugins: [createPinia(), router] } })

    expect(screen.getByRole('heading', { name: '临时邮箱与内部收发沙箱' })).toBeVisible()
    for (const title of ['开发测试专用', '仅限内部收发', '正式版批次', '按天租用扩容', '客户端配置', '额度管理']) {
      expect(screen.getByRole('heading', { name: title })).toBeVisible()
    }
    expect(screen.getByRole('heading', { name: '在 Python 与 JavaScript 中收发' })).toBeVisible()
    expect(screen.getByRole('heading', { name: 'Python（标准库 smtplib / imaplib）' })).toBeVisible()
    expect(screen.getByRole('heading', { name: 'JavaScript（nodemailer / imapflow）' })).toBeVisible()
    expect(screen.getByRole('link', { name: 'me@devbug.site' })).toHaveAttribute('href', 'mailto:me@devbug.site')
    expect(screen.getByRole('note')).toHaveTextContent('不提供邮件阅读')
    expect(screen.getByRole('link', { name: 'Thunderbird' })).toHaveAttribute('href', 'https://www.thunderbird.net/')
    await user.click(screen.getByRole('button', { name: '登录控制台' }))
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/login'))
  })

  it('sends visitors to GitHub when the provider is enabled', async () => {
    stubProviders(true)
    const user = userEvent.setup()
    const assign = vi.fn()
    Object.defineProperty(window, 'location', { value: { assign }, writable: true })
    render(LandingView, { global: { plugins: [createPinia(), router] } })

    const githubButton = await screen.findByRole('button', { name: '使用 GitHub 登录' })
    await user.click(githubButton)
    expect(assign).toHaveBeenCalledWith('/api/v1/auth/github/login')
  })

  it('opens the help page from the header', async () => {
    const user = userEvent.setup()
    render(LandingView, { global: { plugins: [createPinia(), router] } })

    await user.click(screen.getByRole('button', { name: '使用帮助' }))
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/help'))
  })
})
