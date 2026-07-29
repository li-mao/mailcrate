<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { AlertCircle, KeyRound, Mail, RefreshCw, ShieldCheck } from 'lucide-vue-next'
import { ApiError, apiRequest } from '../api/client'
import OneTimeCredentials, { type OneTimeCredential } from '../components/OneTimeCredentials.vue'
import ThunderbirdConfig from '../components/ThunderbirdConfig.vue'

interface MailboxView { id: string; address: string }
interface QuotaSummary { mailbox_hourly_limit: number; batch_lifetime_limit: number; batch_daily_limit: number }
interface ThunderbirdView {
  smtp_hostname: string; smtp_port: number; smtp_encryption: string
  imap_hostname: string; imap_port: number; imap_encryption: string
}
interface BatchView {
  id: string; kind: 'trial' | 'formal'; created_at: string; expires_at: string; extension_count: number
  mailboxes: MailboxView[]; quota: QuotaSummary; thunderbird: ThunderbirdView
}

const batch = ref<BatchView | null>(null)
const credentials = ref<OneTimeCredential[]>([])
const loading = ref(true)
const refreshing = ref(false)
const busyMailbox = ref('')
const activating = ref(false)
const activationCode = ref('')
const error = ref('')
const success = ref('')

function localTime(value: string) {
  return new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(value))
}

function errorText(caught: unknown) {
  if (caught instanceof ApiError && caught.status === 403) return '当前账户没有执行此操作的权限。'
  return caught instanceof Error ? caught.message : '请求失败，请稍后重试。'
}

async function load(createWhenMissing: boolean) {
  error.value = ''
  try {
    const response = await apiRequest<{ batch: BatchView }>('/api/v1/batch')
    batch.value = response.batch
  } catch (caught) {
    if (createWhenMissing && caught instanceof ApiError && caught.status === 404) {
      await createTrialBatch()
      return
    }
    if (caught instanceof ApiError && caught.status === 404) batch.value = null
    else error.value = errorText(caught)
  }
}

async function createTrialBatch() {
  try {
    const response = await apiRequest<{ batch: BatchView; credentials: OneTimeCredential[] }>('/api/v1/batch', { method: 'POST' })
    batch.value = response.batch
    credentials.value = response.credentials
  } catch (caught) {
    error.value = errorText(caught)
  }
}

async function refresh() {
  refreshing.value = true
  success.value = ''
  await load(false)
  refreshing.value = false
}

async function resetPassword(mailbox: MailboxView) {
  busyMailbox.value = mailbox.id
  error.value = ''
  try {
    const response = await apiRequest<{ credential: OneTimeCredential }>(`/api/v1/mailboxes/${encodeURIComponent(mailbox.id)}/password-reset`, { method: 'POST' })
    credentials.value = [response.credential]
  } catch (caught) {
    error.value = errorText(caught)
  } finally {
    busyMailbox.value = ''
  }
}

async function activate() {
  activating.value = true
  error.value = ''
  success.value = ''
  try {
    const response = await apiRequest<{ batch: BatchView; credentials: OneTimeCredential[] }>('/api/v1/formal-activation', {
      method: 'POST', body: JSON.stringify({ code: activationCode.value }),
    })
    batch.value = response.batch
    credentials.value = response.credentials
    activationCode.value = ''
    success.value = '正式版批次已开通。'
  } catch (caught) {
    error.value = errorText(caught)
  } finally {
    activating.value = false
  }
}

onMounted(async () => {
  try {
    await load(true)
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <main class="workspace">
    <header class="page-header">
      <div><p class="eyebrow">邮箱批次</p><h1>用户控制台</h1><p class="subtitle">管理临时邮箱凭据与协议连接设置</p></div>
      <button class="button secondary" type="button" :disabled="loading || refreshing" aria-label="刷新批次" @click="refresh">
        <RefreshCw :size="17" :class="{ spinning: refreshing }" />刷新
      </button>
    </header>
    <div v-if="error" class="notice error" role="alert"><AlertCircle :size="17" />{{ error }}</div>
    <div v-if="success" class="notice success" role="status"><ShieldCheck :size="17" />{{ success }}</div>
    <div v-if="loading" class="loading" role="status">正在读取批次...</div>
    <div v-else-if="!batch" class="empty-state"><Mail :size="28" /><h2>暂无有效批次</h2><p>当前账户没有可读取的邮箱批次。</p></div>
    <template v-else>
      <section class="overview panel" aria-labelledby="batch-title">
        <header class="section-header">
          <div><p class="eyebrow">当前批次</p><h2 id="batch-title" class="breakable">{{ batch.id }}</h2></div>
          <span :class="['status', batch.kind === 'formal' ? 'success' : 'warning']">{{ batch.kind === 'formal' ? '正式版' : '试用版' }}</span>
        </header>
        <dl class="metric-grid">
          <div><dt>生命周期</dt><dd>有效</dd></div>
          <div><dt>创建时间</dt><dd>{{ localTime(batch.created_at) }}</dd></div>
          <div><dt>到期时间</dt><dd>{{ localTime(batch.expires_at) }}</dd></div>
          <div><dt>延期次数</dt><dd>{{ batch.extension_count }} / 2</dd></div>
        </dl>
      </section>

      <div class="content-grid">
        <section class="panel" aria-labelledby="mailboxes-title">
          <header class="section-header"><div><p class="eyebrow">协议账户</p><h2 id="mailboxes-title">邮箱与额度</h2></div><Mail :size="20" /></header>
          <div class="quota-strip">
            <span>单邮箱每小时 <strong>{{ batch.quota.mailbox_hourly_limit }}</strong></span>
            <span v-if="batch.quota.batch_lifetime_limit">批次生命周期 <strong>{{ batch.quota.batch_lifetime_limit }}</strong></span>
            <span v-if="batch.quota.batch_daily_limit">批次每日 <strong>{{ batch.quota.batch_daily_limit }}</strong></span>
          </div>
          <ul class="mailbox-list">
            <li v-for="mailbox in batch.mailboxes" :key="mailbox.id">
              <div><span class="breakable">{{ mailbox.address }}</span><small class="mono breakable">{{ mailbox.id }}</small></div>
              <button class="button secondary" type="button" :disabled="busyMailbox === mailbox.id" aria-label="重置密码" @click="resetPassword(mailbox)"><KeyRound :size="16" />重置密码</button>
            </li>
          </ul>
        </section>
        <ThunderbirdConfig :config="batch.thunderbird" />
      </div>

      <section v-if="batch.kind === 'trial'" class="panel activation" aria-labelledby="activation-title">
        <div><p class="eyebrow">批次升级</p><h2 id="activation-title">开通正式版</h2><p class="muted">兑换后当前试用批次将被正式版批次替换。</p></div>
        <form @submit.prevent="activate">
          <label for="activation-code">正式版开通码</label>
          <input id="activation-code" v-model="activationCode" required autocomplete="off" spellcheck="false">
          <button class="button primary" type="submit" :disabled="activating"><ShieldCheck :size="17" />开通正式版</button>
        </form>
      </section>
    </template>
    <OneTimeCredentials v-if="credentials.length" :credentials="credentials" @close="credentials = []" />
  </main>
</template>
