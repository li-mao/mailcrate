<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { AlertCircle, Github, KeyRound, LockKeyhole } from 'lucide-vue-next'
import { ApiError, apiRequest } from '../api/client'
import { useSessionStore } from '../stores/session'

const session = useSessionStore()
const router = useRouter()
const route = useRoute()
const username = ref('')
const password = ref('')
const code = ref('')
const twoFactorRequired = ref(false)
const loading = ref(false)
const error = ref('')
const githubEnabled = ref(false)

onMounted(async () => {
  if (route.query.error === 'oauth_expired') error.value = 'GitHub 登录已过期，请重新发起登录。'
  if (route.query.error === 'oauth_failed') error.value = 'GitHub 登录失败，请稍后重试。'
  try {
    const providers = await apiRequest<{ github: boolean }>('/api/v1/auth/providers')
    githubEnabled.value = providers.github
  } catch {
    githubEnabled.value = false
  }
})

function githubLogin() {
  window.location.assign('/api/v1/auth/github/login')
}

async function submit() {
  loading.value = true
  error.value = ''
  try {
    await session.login(username.value, password.value, code.value)
    const fallback = session.user?.role === 'admin' ? '/admin' : '/dashboard'
    const redirect = typeof route.query.redirect === 'string' ? route.query.redirect : fallback
    await router.replace(redirect)
  } catch (caught) {
    if (caught instanceof ApiError && caught.code === 'two_factor_required') {
      twoFactorRequired.value = true
      error.value = '该账户启用了两步验证，请输入验证码。'
    } else if (caught instanceof ApiError && caught.status === 401) {
      error.value = '用户名或密码不正确。'
    } else {
      error.value = '登录失败，请稍后重试。'
    }
  } finally {
    password.value = ''
    code.value = ''
    loading.value = false
  }
}
</script>

<template>
  <main class="login-page">
    <section class="login-panel" aria-labelledby="login-title">
      <header class="login-brand"><span class="brand-mark"><LockKeyhole :size="22" /></span><div><p>mailcrate.dev</p><span>控制台</span></div></header>
      <div><p class="eyebrow">安全访问</p><h1 id="login-title">登录控制台</h1><p class="subtitle">使用分配给你的控制面账户登录</p></div>
      <div v-if="session.logoutWarning" class="notice warning" role="alert"><AlertCircle :size="17" />{{ session.logoutWarning }}</div>
      <div v-if="error" class="notice error" role="alert"><AlertCircle :size="17" />{{ error }}</div>
      <button v-if="githubEnabled" class="button github-button" type="button" @click="githubLogin">
        <Github :size="18" />使用 GitHub 登录
      </button>
      <div v-if="githubEnabled" class="login-divider"><span>或使用固定账号密码</span></div>
      <form class="login-form" @submit.prevent="submit">
        <label for="username">用户名</label>
        <input id="username" v-model.trim="username" required autocomplete="username" :autofocus="!githubEnabled">
        <label for="password">密码</label>
        <input id="password" v-model="password" required type="password" autocomplete="current-password">
        <label v-if="twoFactorRequired" for="code">两步验证码</label>
        <input v-if="twoFactorRequired" id="code" v-model="code" required inputmode="numeric" autocomplete="one-time-code" placeholder="认证器中的 6 位数字">
        <button class="button secondary" type="submit" :disabled="loading"><KeyRound :size="16" />{{ loading ? '正在登录...' : '密码登录' }}</button>
      </form>
      <p class="login-hint">访客请使用 GitHub 登录，密码登录仅限已分配的固定账号。</p>
    </section>
  </main>
</template>
