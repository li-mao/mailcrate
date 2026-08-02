<script setup lang="ts">
import { computed } from 'vue'
import { RouterView, useRoute, useRouter } from 'vue-router'
import { LogOut, MailCheck, Settings } from 'lucide-vue-next'
import { useSessionStore } from './stores/session'

const session = useSessionStore()
const route = useRoute()
const router = useRouter()
const authenticated = computed(() => route.name !== 'login' && session.user)

async function logout() {
  try {
    await session.logout()
  } catch {
    // The store records a user-facing warning and clears local authorization.
  } finally {
    await router.replace('/login')
  }
}
</script>

<template>
  <div class="app-shell">
    <header v-if="authenticated" class="app-header">
      <a class="brand" href="/" aria-label="mailcrate.dev 控制台首页">
        <span class="brand-mark"><MailCheck :size="20" /></span>
        <span><strong>mailcrate.dev</strong><small>控制台</small></span>
      </a>
      <div class="account-nav">
        <span class="account"><Settings :size="16" /><span class="breakable">{{ session.user?.username }}</span><small>{{ session.user?.role === 'admin' ? '管理员' : '普通用户' }}</small></span>
        <button class="icon-button" type="button" aria-label="退出登录" title="退出登录" @click="logout"><LogOut :size="18" /></button>
      </div>
    </header>
    <RouterView />
  </div>
</template>
