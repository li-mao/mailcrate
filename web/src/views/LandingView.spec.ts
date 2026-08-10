import { createPinia } from 'pinia'
import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import LandingView from './LandingView.vue'
import LoginView from './LoginView.vue'

const router = createRouter({
  history: createMemoryHistory(),
  routes: [
    { path: '/', component: LandingView },
    { path: '/login', component: LoginView },
  ],
})

describe('LandingView', () => {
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
    await user.click(screen.getByRole('button', { name: '开始试用' }))
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/login'))
  })
})
