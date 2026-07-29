import { createPinia, setActivePinia } from 'pinia'
import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { createMemoryHistory } from 'vue-router'
import { expect, it, vi } from 'vitest'
import App from './App.vue'
import { createAppRouter } from './router'
import { useSessionStore } from './stores/session'
import { jsonResponse, trialBatch, trialCredentials, user } from './test/fixtures'

it('warns after a failed server logout while removing the dashboard and one-time credentials', async () => {
  const pinia = createPinia()
  setActivePinia(pinia)
  const session = useSessionStore(pinia)
  session.user = user
  session.initialized = true
  const router = createAppRouter(createMemoryHistory(), pinia)
  await router.push('/dashboard')
  await router.isReady()
  vi.stubGlobal('fetch', vi.fn()
    .mockResolvedValueOnce(jsonResponse({ error: { code: 'batch_not_found', message: 'not found' } }, 404))
    .mockResolvedValueOnce(jsonResponse({ batch: trialBatch, credentials: trialCredentials }))
    .mockResolvedValueOnce(jsonResponse({ error: { code: 'service_unavailable', message: 'logout unavailable' } }, 503)))

  render(App, { global: { plugins: [pinia, router] } })
  expect(await screen.findByText('one-time-1')).toBeVisible()

  await userEvent.click(screen.getByRole('button', { name: '退出登录' }))

  expect(await screen.findByRole('heading', { name: '登录控制台' })).toBeVisible()
  expect(screen.queryByText('one-time-1')).not.toBeInTheDocument()
  const warning = screen.getByRole('alert')
  expect(warning).toHaveTextContent('服务端会话失效未确认')
  expect(warning).not.toHaveTextContent('logout unavailable')
  expect(warning).not.toHaveTextContent(/redis/i)
})
