<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { AlertCircle, CalendarClock, Download, Gauge, Github, Info, Layers, Lock, Mail } from 'lucide-vue-next'
import { useRouter } from 'vue-router'
import { apiRequest } from '../api/client'
import { useSessionStore } from '../stores/session'
import { IMAP_HOSTNAME, IMAP_PORT, SMTP_HOSTNAME, SMTP_PORT } from '../domain/client-config'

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
      <Info :size="17" /><span>网页端仅用于账号与配置管理，不提供邮件阅读；请使用 <a href="https://www.thunderbird.net/" target="_blank" rel="noopener noreferrer">Thunderbird</a> 等邮件客户端收发测试邮件。目前仅支持无附件的纯文本邮件。</span>
    </div>
    <section class="landing-features" aria-label="功能介绍">
      <article v-for="feature in features" :key="feature.title" class="landing-card">
        <component :is="feature.icon" :size="22" aria-hidden="true" />
        <h2>{{ feature.title }}</h2>
        <p>{{ feature.text }}</p>
      </article>
    </section>
    <section class="landing-code" aria-labelledby="code-title">
      <p class="eyebrow">代码示例</p>
      <h2 id="code-title">在 Python 与 JavaScript 中收发</h2>
      <p class="subtitle">使用标准 SMTP 发送、IMAP 收取；服务器地址与端口以导出的客户端配置为准。</p>
      <div class="code-grid">
        <div class="code-card">
          <h3>Python（标准库 smtplib / imaplib）</h3>
          <pre><code>import smtplib, imaplib

# SMTP 发送（STARTTLS）
smtp = smtplib.SMTP('{{ SMTP_HOSTNAME }}', {{ SMTP_PORT }})
smtp.starttls()
smtp.login('邮箱地址', '邮箱密码')
smtp.sendmail('发件地址', ['收件地址'],
              'Subject: 主题\r\n\r\n正文')

# IMAP 收取（TLS）
imap = imaplib.IMAP4_SSL('{{ IMAP_HOSTNAME }}', {{ IMAP_PORT }})
imap.login('邮箱地址', '邮箱密码')
imap.select('INBOX')
imap.search(None, 'ALL')</code></pre>
        </div>
        <div class="code-card">
          <h3>JavaScript（nodemailer / imapflow）</h3>
          <pre><code>const nodemailer = require('nodemailer')

// SMTP 发送（STARTTLS），在 async 函数中使用
const smtp = nodemailer.createTransport({
  host: '{{ SMTP_HOSTNAME }}', port: {{ SMTP_PORT }}, secure: false,
  auth: { user: '邮箱地址', pass: '邮箱密码' },
})
await smtp.sendMail({
  from: '发件地址', to: '收件地址',
  subject: '主题', text: '正文',
})

// IMAP 收取（TLS）：可配合 imapflow 包使用
// const client = new ImapFlow({ host: '{{ IMAP_HOSTNAME }}', port: {{ IMAP_PORT }}, secure: true, auth: { user, pass } })</code></pre>
        </div>
      </div>
    </section>
    <footer class="app-footer">
      <span>问题或建议，请联系 <a href="mailto:me@devbug.site">me@devbug.site</a></span>
    </footer>
  </main>
</template>
