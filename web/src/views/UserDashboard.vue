<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { AlertCircle, Info, Mail, RefreshCw, ShieldCheck } from 'lucide-vue-next'
import { ApiError, apiRequest } from '../api/client'
import type { CapacityRedemptionRequest } from '../capacity/form'
import CapacityManager from '../components/CapacityManager.vue'
import MailboxList from '../components/MailboxList.vue'
import ThunderbirdConfig from '../components/ThunderbirdConfig.vue'
import type { BatchView, MailboxView } from '../domain/batch'
import { downloadMailboxExport } from '../export/mailbox-config'

interface CurrentMailboxCredential { mailbox_id: string; password: string }

const router = useRouter()

const batch = ref<BatchView | null>(null)
const loading = ref(true)
const refreshing = ref(false)
const error = ref('')
const success = ref('')
type MutationKind = 'activation' | 'capacity' | 'password'
interface ActiveMutation { version: number; kind: MutationKind; mailboxID?: string }

let stateRequestVersion = 0
const activeMutation = ref<ActiveMutation | null>(null)
const mutationBusy = computed(() => activeMutation.value !== null)
const resettingMailboxID = computed(() => activeMutation.value?.kind === 'password' ? activeMutation.value.mailboxID ?? '' : '')

function nextStateRequestVersion() {
  stateRequestVersion += 1
  return stateRequestVersion
}

function isCurrent(version: number) {
  return version === stateRequestVersion
}

function beginMutation(kind: MutationKind, mailboxID?: string): ActiveMutation | null {
  if (activeMutation.value) return null
  const mutation = { version: nextStateRequestVersion(), kind, mailboxID }
  activeMutation.value = mutation
  return mutation
}

function finishMutation(mutation: ActiveMutation) {
  if (activeMutation.value?.version === mutation.version) activeMutation.value = null
}

function kindLabel(kind: BatchView['kind']) {
  if (kind === 'formal') return '正式版'
  if (kind === 'custom') return '自定义版'
  return '试用版'
}

function kindStatus(kind: BatchView['kind']) {
  return kind === 'trial' ? 'warning' : 'success'
}

function localTime(value: string) {
  const formatted = new Intl.DateTimeFormat('zh-CN', {
    timeZone: 'Asia/Shanghai', year: 'numeric', month: 'long', day: 'numeric',
    hour: '2-digit', minute: '2-digit', hour12: false,
  }).format(new Date(value))
  return `${formatted}（Asia/Shanghai）`
}

function errorText(caught: unknown) {
  if (caught instanceof ApiError && caught.status === 403) return '当前账户没有执行此操作的权限。'
  return caught instanceof Error ? caught.message : '请求失败，请稍后重试。'
}

function showError(message: string) {
  success.value = ''
  error.value = message
}

async function load(createWhenMissing: boolean, version = nextStateRequestVersion()) {
  if (isCurrent(version)) error.value = ''
  try {
    const response = await apiRequest<{ batch: BatchView }>('/api/v1/batch')
    if (isCurrent(version)) batch.value = response.batch
  } catch (caught) {
    if (!isCurrent(version)) return
    if (createWhenMissing && caught instanceof ApiError && caught.status === 404) {
      await createTrialBatch(version)
      return
    }
    if (caught instanceof ApiError && caught.status === 404) batch.value = null
    else showError(errorText(caught))
  }
}

async function createTrialBatch(version: number) {
  try {
    const response = await apiRequest<{ batch: BatchView }>('/api/v1/batch', { method: 'POST' })
    if (isCurrent(version)) batch.value = response.batch
  } catch (caught) {
    if (isCurrent(version)) showError(errorText(caught))
  }
}

async function refresh() {
  if (mutationBusy.value) return
  const version = nextStateRequestVersion()
  refreshing.value = true
  success.value = ''
  try {
    await load(false, version)
  } finally {
    refreshing.value = false
  }
}

async function resetPassword(mailbox: MailboxView) {
  const mutation = beginMutation('password', mailbox.id)
  if (!mutation) return
  error.value = ''
  try {
    const response = await apiRequest<{ credential: CurrentMailboxCredential }>(`/api/v1/mailboxes/${encodeURIComponent(mailbox.id)}/password-reset`, { method: 'POST' })
    if (isCurrent(mutation.version) && batch.value) {
      batch.value = {
        ...batch.value,
        mailboxes: batch.value.mailboxes.map(item =>
          item.id === response.credential.mailbox_id ? { ...item, password: response.credential.password } : item,
        ),
      }
    }
  } catch (caught) {
    if (isCurrent(mutation.version)) showError(errorText(caught))
  } finally {
    finishMutation(mutation)
  }
}

async function upgradeFormal() {
  const mutation = beginMutation('activation')
  if (!mutation) return
  error.value = ''
  success.value = ''
  try {
    const response = await apiRequest<{ batch: BatchView }>('/api/v1/formal-upgrade', { method: 'POST' })
    if (isCurrent(mutation.version)) {
      batch.value = response.batch
      success.value = '已升级为正式版批次。'
    }
  } catch (caught) {
    if (isCurrent(mutation.version)) showError(errorText(caught))
  } finally {
    finishMutation(mutation)
  }
}

async function redeemCapacity(request: CapacityRedemptionRequest): Promise<boolean> {
  const mutation = beginMutation('capacity')
  if (!mutation) return false
  const wasFormal = batch.value?.kind === 'formal'
  error.value = ''
  success.value = ''
  try {
    const response = await apiRequest<{ batch: BatchView }>('/api/v1/capacity-redemptions', {
      method: 'POST', body: JSON.stringify(request),
    })
    if (!isCurrent(mutation.version)) return false
    batch.value = response.batch
    success.value = wasFormal ? '已转换为自定义版，原正式版邮箱与邮件已清理。' : '自定义版容量已更新。'
    return true
  } catch (caught) {
    if (isCurrent(mutation.version)) showError(errorText(caught))
    return false
  } finally {
    finishMutation(mutation)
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
  const version = nextStateRequestVersion()
  try {
    await load(true, version)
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
        <button class="button secondary" type="button" @click="router.push('/help')">使用帮助</button>
        <button class="button secondary" type="button" :disabled="loading || refreshing || mutationBusy" aria-label="刷新批次" @click="refresh">
          <RefreshCw :size="17" :class="{ spinning: refreshing }" />刷新
        </button>
      </div>
    </header>
    <div v-if="error" class="notice error" role="alert"><AlertCircle :size="17" />{{ error }}</div>
    <div v-if="success" class="notice success" role="status"><ShieldCheck :size="17" />{{ success }}</div>
    <div v-if="loading" class="loading" role="status">正在读取批次...</div>
    <div v-else-if="!batch" class="empty-state"><Mail :size="28" /><h2>暂无有效批次</h2><p>当前账户没有可读取的邮箱批次。</p></div>
    <template v-else>
      <div class="notice info" role="note">
        <Info :size="17" /><span>网页端不提供邮件阅读，请使用 <a href="https://www.thunderbird.net/" target="_blank" rel="noopener noreferrer">Thunderbird</a> 等邮件客户端连接 SMTP/IMAP 收发测试邮件；支持任意邮件格式（含附件），单封原始邮件不超过 16 KiB。</span>
      </div>
      <div class="content-grid">
        <section class="overview panel" aria-labelledby="batch-title">
          <header class="section-header">
            <div><p class="eyebrow">当前批次</p><h2 id="batch-title" class="breakable">{{ batch.id }}</h2></div>
            <span :class="['status', kindStatus(batch.kind)]">{{ kindLabel(batch.kind) }}</span>
          </header>
          <dl class="metric-grid">
            <div class="metric-span"><dt>生命周期</dt><dd>有效</dd></div>
            <div><dt>创建时间</dt><dd>{{ localTime(batch.created_at) }}</dd></div>
            <div><dt>到期时间</dt><dd>{{ localTime(batch.expires_at) }}</dd></div>
          </dl>
        </section>
        <ThunderbirdConfig :config="batch.thunderbird" :on-export="exportConfiguration" />
      </div>

      <MailboxList
        :mailboxes="batch.mailboxes"
        :quota="batch.quota"
        :disabled="mutationBusy"
        :resetting-mailbox-id="resettingMailboxID"
        :on-export="exportConfiguration"
        @reset="resetPassword"
        @error="showError"
      />

      <CapacityManager v-if="batch.kind === 'formal' || batch.kind === 'custom'" :batch="batch" :busy="mutationBusy" :redeem="redeemCapacity" />

      <section v-if="batch.kind === 'trial'" class="panel activation" aria-labelledby="activation-title">
        <div><p class="eyebrow">批次升级</p><h2 id="activation-title">升级正式版</h2><p class="muted">升级后当前试用批次立即失效，正式版有效期固定为 7 个自然日，到期后回到试用流程。</p></div>
        <button class="button primary" type="button" :disabled="mutationBusy" @click="upgradeFormal"><ShieldCheck :size="17" />升级正式版（免费）</button>
      </section>
      <footer class="app-footer">
        <span>问题或建议，请联系 <a href="mailto:me@devbug.site">me@devbug.site</a></span>
      </footer>
    </template>
  </main>
</template>
