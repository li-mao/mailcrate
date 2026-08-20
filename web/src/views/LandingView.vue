<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { AlertCircle, CalendarClock, Download, Gauge, Github, Info, Layers, Lock, Mail } from 'lucide-vue-next'
import { useRouter } from 'vue-router'
import { apiRequest } from '../api/client'
import { useSessionStore } from '../stores/session'

const router = useRouter()
const session = useSessionStore()
const githubEnabled = ref(false)

const features = [
  { icon: Mail, title: '开发测试专用', text: '临时邮箱专供开发与测试使用，开箱即用，用完即弃。' },
  { icon: Lock, title: '仅限内部收发', text: '邮箱只能与同批次邮箱互发互收，不连接任何外部邮件系统。' },
  { icon: CalendarClock, title: '正式版批次', text: '免费试用 2 个邮箱 24 小时，随时升级为 5 个邮箱、7 天生命周期。' },
  { icon: Layers, title: '按天租用扩容', text: '邮箱单元与发件单元按天计价，兑换前实时预览额度变化。' },
  { icon: Download, title: '客户端配置', text: '一键导出邮箱账号与 SMTP/IMAP 配置，Python、JavaScript 直接可用。' },
  { icon: Gauge, title: '额度管理', text: '单邮箱每小时、批次每日发信额度清晰可见，性能参数可调。' },
]

function goConsole() {
  router.push(session.user?.role === 'admin' ? '/admin' : '/dashboard')
}

function startTrial() {
  if (githubEnabled.value) {
    window.location.assign('/api/v1/auth/github/login')
    return
  }
  router.push('/login')
}

onMounted(async () => {
  try {
    const providers = await apiRequest<{ github: boolean }>('/api/v1/auth/providers')
    githubEnabled.value = providers.github
  } catch {
    githubEnabled.value = false
  }
})
</script>

<template>
  <main class="landing-page">
    <header class="landing-header">
      <div class="landing-brand"><span class="brand-mark"><Mail :size="22" /></span><span>mailcrate.dev</span></div>
      <div class="header-actions">
        <button class="button secondary" type="button" @click="router.push('/help')">使用帮助</button>
        <button v-if="session.user" class="button primary" type="button" @click="goConsole">进入控制台</button>
      </div>
    </header>
    <section class="landing-hero">
      <div v-if="session.logoutWarning" class="notice warning landing-notice" role="alert"><AlertCircle :size="17" />{{ session.logoutWarning }}</div>
      <p class="eyebrow">开发与测试专用</p>
      <h1>临时邮箱与内部收发沙箱</h1>
      <p class="subtitle">邮箱仅供同批次内部互发互收，不连接外部邮件系统；按天租用容量，一键导出客户端配置。</p>
      <button v-if="!session.user" class="button primary landing-login" type="button" @click="startTrial">
        <Github :size="18" />{{ githubEnabled ? '使用 GitHub 登录' : '登录控制台' }}
      </button>
    </section>
    <div class="notice info landing-note" role="note">
      <Info :size="17" /><span>网页端仅用于账号与配置管理，不提供邮件阅读；请使用 <a href="https://www.thunderbird.net/" target="_blank" rel="noopener noreferrer">Thunderbird</a> 等邮件客户端收发测试邮件。支持任意邮件格式（含附件），单封原始邮件不超过 16 KiB。</span>
    </div>
    <section class="landing-features" aria-label="功能介绍">
      <article v-for="feature in features" :key="feature.title" class="landing-card">
        <component :is="feature.icon" :size="22" aria-hidden="true" />
        <h2>{{ feature.title }}</h2>
        <p>{{ feature.text }}</p>
      </article>
    </section>
    <footer class="app-footer">
      <span>问题或建议，请联系 <a href="mailto:me@devbug.site">me@devbug.site</a></span>
    </footer>
  </main>
</template>
