<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { AlertCircle, Download, Mail, RefreshCw, ShieldCheck } from 'lucide-vue-next'
import { ApiError, apiRequest } from '../api/client'
import CapacityManager from '../components/CapacityManager.vue'
import MailboxList from '../components/MailboxList.vue'
import ThunderbirdConfig from '../components/ThunderbirdConfig.vue'
import type { BatchView, MailboxView } from '../domain/batch'
import { downloadMailboxExport } from '../export/mailbox-config'

interface CurrentMailboxCredential { mailbox_id: string; password: string }

const batch = ref<BatchView | null>(null)
const loading = ref(true)
const refreshing = ref(false)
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

function showError(message: string) {
  success.value = ''
  error.value = message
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
    else showError(errorText(caught))
  }
}

async function createTrialBatch() {
  try {
    const response = await apiRequest<{ batch: BatchView }>('/api/v1/batch', { method: 'POST' })
    batch.value = response.batch
  } catch (caught) {
    showError(errorText(caught))
  }
}

async function refresh() {
  refreshing.value = true
  success.value = ''
  await load(false)
  refreshing.value = false
}

async function resetPassword(mailbox: MailboxView) {
  error.value = ''
  try {
    const response = await apiRequest<{ credential: CurrentMailboxCredential }>(`/api/v1/mailboxes/${encodeURIComponent(mailbox.id)}/password-reset`, { method: 'POST' })
    if (batch.value) {
      batch.value = {
        ...batch.value,
        mailboxes: batch.value.mailboxes.map(item =>
          item.id === response.credential.mailbox_id ? { ...item, password: response.credential.password } : item,
        ),
      }
    }
  } catch (caught) {
    showError(errorText(caught))
  }
}

async function activate() {
  activating.value = true
  error.value = ''
  success.value = ''
  try {
    const response = await apiRequest<{ batch: BatchView }>('/api/v1/formal-activation', {
      method: 'POST', body: JSON.stringify({ code: activationCode.value }),
    })
    batch.value = response.batch
    activationCode.value = ''
    success.value = '正式版批次已开通。'
  } catch (caught) {
    showError(errorText(caught))
  } finally {
    activating.value = false
  }
}

function exportConfiguration() {
  if (!batch.value) return
  error.value = ''
  try {
    downloadMailboxExport(batch.value)
    success.value = '邮箱配置已下载。'
  } catch (caught) {
    showError(errorText(caught))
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
      <div><p class="eyebrow">邮箱批次</p><h1>用户控制台</h1><p class="subtitle">管理当前邮箱密码、容量与客户端配置</p></div>
      <div class="header-actions">
        <button class="button secondary" type="button" :disabled="!batch" aria-label="导出邮箱配置" @click="exportConfiguration"><Download :size="17" />导出配置</button>
        <button class="button secondary" type="button" :disabled="loading || refreshing" aria-label="刷新批次" @click="refresh">
          <RefreshCw :size="17" :class="{ spinning: refreshing }" />刷新
        </button>
      </div>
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
        </dl>
      </section>

      <div class="content-grid">
        <MailboxList :mailboxes="batch.mailboxes" :quota="batch.quota" @reset="resetPassword" @error="showError" />
        <ThunderbirdConfig :config="batch.thunderbird" />
      </div>

      <CapacityManager v-if="batch.kind === 'formal'" :batch="batch" @updated="batch = $event" @error="showError" />

      <section v-if="batch.kind === 'trial'" class="panel activation" aria-labelledby="activation-title">
        <div><p class="eyebrow">批次升级</p><h2 id="activation-title">开通正式版</h2><p class="muted">兑换后当前试用批次将被正式版批次替换。</p></div>
        <form @submit.prevent="activate">
          <label for="activation-code">正式版开通码</label>
          <input id="activation-code" v-model="activationCode" required autocomplete="off" spellcheck="false">
          <button class="button primary" type="submit" :disabled="activating"><ShieldCheck :size="17" />开通正式版</button>
        </form>
      </section>
    </template>
  </main>
</template>
