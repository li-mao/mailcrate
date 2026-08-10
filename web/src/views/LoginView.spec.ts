import { createPinia } from 'pinia'
import { render, screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import LoginView from './LoginView.vue'

const router = createRouter({
  history: createMemoryHistory(),
  routes: [
    { path: '/login', component: LoginView },
    { path: '/dashboard', component: { template: '<div>dashboard</div>' } },
  ],
})

type Handler = (init?: RequestInit) => { status: number; body?: unknown }

function stubAPI(routes: Record<string, Handler>) {
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const handler = routes[String(input)]
    if (!handler) return new Response('not found', { status: 404 })
    const { status, body } = handler(init)
    return new Response(body === undefined ? null : JSON.stringify(body), {
      status,
      headers: { 'Content-Type': 'application/json' },
    })
  }))
}

describe('LoginView', () => {
  it('offers GitHub login first when the provider is enabled', async () => {
    stubAPI({
      '/api/v1/auth/providers': () => ({ status: 200, body: { github: true } }),
    })
    const assign = vi.fn()
    Object.defineProperty(window, 'location', { value: { assign }, writable: true })
    const user = userEvent.setup()
    render(LoginView, { global: { plugins: [createPinia(), router] } })

    const githubButton = await screen.findByRole('button', { name: '使用 GitHub 登录' })
    await user.click(githubButton)
    expect(assign).toHaveBeenCalledWith('/api/v1/auth/github/login')
    expect(screen.getByLabelText('用户名')).toBeVisible()
    expect(screen.getByRole('button', { name: '密码登录' })).toBeVisible()
  })

  it('keeps fixed-account password login when GitHub is unavailable', async () => {
    stubAPI({
      '/api/v1/auth/providers': () => ({ status: 200, body: { github: false } }),
      '/api/v1/session': () => ({ status: 204 }),
      '/api/v1/me': () => ({ status: 200, body: { id: 'u-1', username: 'operator', role: 'user' } }),
    })
    document.cookie = 'mailcrate_csrf=test-token; Path=/'
    const user = userEvent.setup()
    render(LoginView, { global: { plugins: [createPinia(), router] } })

    await waitFor(() => expect(screen.queryByRole('button', { name: '使用 GitHub 登录' })).not.toBeInTheDocument())
    await user.type(await screen.findByLabelText('用户名'), 'operator')
    await user.type(screen.getByLabelText('密码'), 'correct-password')
    await user.click(screen.getByRole('button', { name: '密码登录' }))

    await waitFor(() => expect(router.currentRoute.value.path).toBe('/dashboard'))
  })
})
