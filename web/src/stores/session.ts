import { defineStore } from 'pinia'
import { ApiError, apiRequest } from '../api/client'

export type UserRole = 'admin' | 'user'

export interface SessionUser {
  id: string
  username: string
  role: UserRole
}

export const useSessionStore = defineStore('session', {
  state: () => ({
    user: null as SessionUser | null,
    initialized: false,
    logoutWarning: '',
  }),
  actions: {
    clear() {
      this.user = null
      this.initialized = true
    },
    async initialize() {
      if (this.initialized) return
      try {
        this.user = await apiRequest<SessionUser>('/api/v1/me')
      } catch (error) {
        if (!(error instanceof ApiError) || error.status !== 401) throw error
        this.user = null
      } finally {
        this.initialized = true
      }
    },
    async login(username: string, password: string, code = '') {
      const body: Record<string, string> = { username, password }
      if (code) body.code = code
      await apiRequest('/api/v1/session', {
        method: 'POST',
        body: JSON.stringify(body),
      })
      this.initialized = false
      await this.initialize()
      this.logoutWarning = ''
    },
    async logout() {
      this.logoutWarning = ''
      try {
        await apiRequest('/api/v1/session', { method: 'DELETE' })
      } catch (error) {
        this.logoutWarning = '本地登录信息已清除，但服务端会话失效未确认。请稍后重新登录。'
        throw error
      } finally {
        this.clear()
      }
    },
  },
})
