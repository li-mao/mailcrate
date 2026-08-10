<script setup lang="ts">
import { CalendarClock, Download, Gauge, Layers, Mail, ShieldCheck } from 'lucide-vue-next'
import { useRouter } from 'vue-router'
import { useSessionStore } from '../stores/session'

const router = useRouter()
const session = useSessionStore()

const features = [
  { icon: Mail, title: '试用邮箱', text: '免费获得 2 个临时邮箱，24 小时有效期，开箱即用。' },
  { icon: CalendarClock, title: '正式版批次', text: '升级为 5 个邮箱、7 天生命周期的正式批次。' },
  { icon: Layers, title: '按天租用扩容', text: '邮箱单元与发件单元按天计价，兑换前实时预览额度变化。' },
  { icon: Download, title: '客户端配置', text: '一键下载 Thunderbird 邮箱配置，包含全部账号与密码。' },
  { icon: Gauge, title: '额度管理', text: '单邮箱每小时、批次每日发信额度清晰可见。' },
  { icon: ShieldCheck, title: '管理控制台', text: '管理员可管理账户、兑换码与审计事件。' },
]

function goConsole() {
  router.push(session.user?.role === 'admin' ? '/admin' : '/dashboard')
}
</script>

<template>
  <main class="landing-page">
    <header class="landing-header">
      <div class="landing-brand"><span class="brand-mark"><Mail :size="22" /></span><span>mailcrate.dev</span></div>
      <button v-if="session.user" class="button primary" type="button" @click="goConsole">进入控制台</button>
      <button v-else class="button primary" type="button" @click="router.push('/login')">登录控制台</button>
    </header>
    <section class="landing-hero">
      <p class="eyebrow">临时邮箱沙箱</p>
      <h1>按需租用的批量邮箱与发信额度</h1>
      <p class="subtitle">试用邮箱开箱即用，正式版按天扩容邮箱与发件量，一键导出客户端配置。</p>
      <button v-if="!session.user" class="button primary" type="button" @click="router.push('/login')">开始使用</button>
    </section>
    <section class="landing-features" aria-label="功能介绍">
      <article v-for="feature in features" :key="feature.title" class="landing-card">
        <component :is="feature.icon" :size="22" aria-hidden="true" />
        <h2>{{ feature.title }}</h2>
        <p>{{ feature.text }}</p>
      </article>
    </section>
  </main>
</template>
