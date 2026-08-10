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

    expect(screen.getByRole('heading', { name: '按需租用的批量邮箱与发信额度' })).toBeVisible()
    for (const title of ['试用邮箱', '正式版批次', '按天租用扩容', '客户端配置', '额度管理', '管理控制台']) {
      expect(screen.getByRole('heading', { name: title })).toBeVisible()
    }
    await user.click(screen.getByRole('button', { name: '登录控制台' }))
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/login'))
  })
})
