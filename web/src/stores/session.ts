import { defineStore } from 'pinia'
import { ApiError, apiRequest } from '../api/client'

export type UserRole = 'admin' | 'user'

export interface SessionUser {
  id: string
  username: string
  role: UserRole
  home_node_id: string
}

export const useSessionStore = defineStore('session', {
  state: () => ({
    user: null as SessionUser | null,
    initialized: false,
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
    async login(username: string, password: string) {
      await apiRequest('/api/v1/session', {
        method: 'POST',
        body: JSON.stringify({ username, password }),
      })
      this.initialized = false
      await this.initialize()
    },
    async logout() {
      try { await apiRequest('/api/v1/session', { method: 'DELETE' }) } finally { this.clear() }
    },
  },
})
