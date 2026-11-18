<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { AlertCircle, Ban, Check, Copy, History, KeyRound, RefreshCw, Users, X } from 'lucide-vue-next'
import { ApiError, apiRequest } from '../api/client'
import { copyText } from '../clipboard'
import Pagination from '../components/Pagination.vue'

interface QuotaSummary { mailbox_hourly_limit: number; batch_lifetime_limit: number; batch_daily_limit: number }
type BatchKind = 'trial' | 'formal' | 'custom'
interface CapacitySummary {
  mailbox_units: number; max_mailbox_units: number; sending_units: number;
  max_sending_units?: number; remaining_days?: number; max_remaining_days?: number
}
interface AdminBatch {
  kind: BatchKind; created_at: string; expires_at: string; mailbox_count: number; quota: QuotaSummary; capacity?: CapacitySummary
}
interface AdminUser {
  id: string; username: string; role: 'admin' | 'user'; created_at: string; batch: AdminBatch | null
}
interface PlainCode { id: string; code: string; created_at: string; disabled?: boolean }
interface AuditEvent {
  id: string; actor_username?: string; action: string;
  subject_type: string; subject_id: string; created_at: string
}
interface AdminStats {
  generated_at: string
  interval_seconds: number
  redis: { used_memory_bytes: number; connected_clients: number; keys: number }
  database: {
    size_bytes: number; users: number; admins: number; batches: number;
    formal_batches: number; trial_batches: number; mailboxes: number; messages: number;
    activation_codes: number; redeemed_codes: number; audit_events: number;
    max_open_connections?: number; open_connections?: number;
    in_use_connections?: number; idle_connections?: number;
    wait_count?: number; wait_duration_ms?: number
  }
  runtime: { cpu_percent: number; cores: number; memory_bytes: number }
  disk: { total_bytes: number; used_bytes: number; available_bytes: number }
}

const users = ref<AdminUser[]>([])
const stats = ref<AdminStats | null>(null)
const statsLoading = ref(false)
const statsError = ref('')
const userTotal = ref(0)
const userOffset = ref(0)
const userQuery = ref('')
const userPageSize = 20
const userBusy = ref(false)
const userPage = computed(() => Math.floor(userOffset.value / userPageSize) + 1)
const userPageCount = computed(() => Math.max(1, Math.ceil(userTotal.value / userPageSize)))
const codes = ref<PlainCode[]>([])
const codesExpanded = ref(false)
const codeCollapseLimit = 20
const visibleCodes = computed(() => codesExpanded.value ? codes.value : codes.value.slice(0, codeCollapseLimit))
const codeCount = ref(1)
const loading = ref(true)
const refreshing = ref(false)
const generating = ref(false)
const copiedCode = ref('')
const error = ref('')
const totpOpen = ref(false)
const totpEnabled = ref(false)
const totpSecret = ref('')
const totpURI = ref('')
const totpCode = ref('')
const totpError = ref('')
const totpBusy = ref(false)
const auditOpen = ref(false)
const auditEvents = ref<AuditEvent[]>([])
const auditTotal = ref(0)
const auditOffset = ref(0)
const auditError = ref('')
const auditBusy = ref(false)
const auditPageSize = 20
const auditPage = computed(() => Math.floor(auditOffset.value / auditPageSize) + 1)
const auditPageCount = computed(() => Math.max(1, Math.ceil(auditTotal.value / auditPageSize)))

function batchKindLabel(kind: BatchKind) {
  if (kind === 'formal') return '正式版'
  if (kind === 'custom') return '自定义版'
  return '试用版'
}
function batchKindStatus(kind: BatchKind) {
  return kind === 'trial' ? 'warning' : 'success'
}
function localTime(value: string) {
  return new Intl.DateTimeFormat('zh-CN', {
    dateStyle: 'short', timeStyle: 'short', timeZone: 'Asia/Shanghai',
  }).format(new Date(value))
}
function errorText(caught: unknown) {
  if (caught instanceof ApiError && caught.status === 403) return '当前账户没有管理员权限。'
  return caught instanceof Error ? caught.message : '请求失败，请稍后重试。'
}
async function load() {
  error.value = ''
  await loadUsers()
  await loadStats()
}
async function loadStats() {
  statsLoading.value = true
  statsError.value = ''
  try {
    const response = await apiRequest<{ stats: AdminStats }>('/api/v1/admin/stats')
    stats.value = response.stats
  } catch (caught) {
    statsError.value = errorText(caught)
  } finally {
    statsLoading.value = false
  }
}
function formatBytes(value: number): string {
  if (value >= 1 << 30) return `${(value / (1 << 30)).toFixed(1)} GB`
  if (value >= 1 << 20) return `${(value / (1 << 20)).toFixed(1)} MB`
  if (value >= 1 << 10) return `${(value / (1 << 10)).toFixed(1)} KB`
  return `${value} B`
}
async function loadUsers() {
  userBusy.value = true
  const params = new URLSearchParams({ limit: String(userPageSize), offset: String(userOffset.value), q: userQuery.value })
  try {
    const userResponse = await apiRequest<{ users: AdminUser[]; total: number }>(`/api/v1/admin/users?${params}`)
    users.value = userResponse.users
    userTotal.value = userResponse.total
  } catch (caught) {
    error.value = errorText(caught)
  } finally {
    userBusy.value = false
  }
}
async function userSearch() {
  userOffset.value = 0
  await loadUsers()
}
async function userGoToPage(page: number) {
  if (userBusy.value) return
  userOffset.value = (page - 1) * userPageSize
  await loadUsers()
}
async function refresh() {
  refreshing.value = true
  await load()
  refreshing.value = false
}
async function generateCodes() {
  const submittedCount = codeCount.value
  generating.value = true
  error.value = ''
  try {
    const response = await apiRequest<{ codes: PlainCode[] }>('/api/v1/admin/activation-codes', {
      method: 'POST', body: JSON.stringify({ count: submittedCount }),
    })
    codes.value = response.codes
    codesExpanded.value = false
  } catch (caught) {
    error.value = errorText(caught)
  } finally {
    generating.value = false
  }
}
async function disableCode(code: PlainCode) {
  try {
    await apiRequest(`/api/v1/admin/activation-codes/${encodeURIComponent(code.id)}`, { method: 'DELETE' })
    code.disabled = true
  } catch (caught) {
    error.value = errorText(caught)
  }
}
async function copyCode(code: PlainCode) {
  try {
    await copyText(code.code)
    copiedCode.value = code.id
  } catch {
    error.value = '复制兑换码失败，请检查浏览器权限。'
  }
}
function closeCodes() {
  copiedCode.value = ''
  codesExpanded.value = false
  codes.value = []
}

function exportCodes() {
  const text = codes.value.map((code) => code.code).join('\n') + '\n'
  const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = 'activation-codes-unit.txt'
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  URL.revokeObjectURL(url)
}

async function toggleTOTP() {
  totpOpen.value = !totpOpen.value
  if (!totpOpen.value) {
    totpSecret.value = ''
    totpURI.value = ''
    totpCode.value = ''
    return
  }
  totpError.value = ''
  try {
    const response = await apiRequest<{ enabled: boolean }>('/api/v1/admin/totp')
    totpEnabled.value = response.enabled
  } catch (caught) {
    totpError.value = errorText(caught)
  }
}
async function enrollTOTP() {
  totpBusy.value = true
  totpError.value = ''
  try {
    const response = await apiRequest<{ secret: string; uri: string }>('/api/v1/admin/totp', { method: 'POST' })
    totpSecret.value = response.secret
    totpURI.value = response.uri
  } catch (caught) {
    totpError.value = errorText(caught)
  } finally {
    totpBusy.value = false
  }
}
async function confirmTOTP() {
  totpBusy.value = true
  totpError.value = ''
  try {
    await apiRequest('/api/v1/admin/totp/confirm', { method: 'POST', body: JSON.stringify({ code: totpCode.value }) })
    totpEnabled.value = true
    totpSecret.value = ''
    totpURI.value = ''
    totpCode.value = ''
  } catch (caught) {
    totpError.value = errorText(caught)
  } finally {
    totpBusy.value = false
  }
}
async function disableTOTP() {
  totpBusy.value = true
  totpError.value = ''
  try {
    await apiRequest('/api/v1/admin/totp', { method: 'DELETE' })
    totpEnabled.value = false
  } catch (caught) {
    totpError.value = errorText(caught)
  } finally {
    totpBusy.value = false
  }
}
async function toggleAudit() {
  auditOpen.value = !auditOpen.value
  if (auditOpen.value) await loadAudit()
}
async function loadAudit() {
  auditBusy.value = true
  auditError.value = ''
  try {
    const response = await apiRequest<{ events: AuditEvent[]; total: number }>(
      `/api/v1/admin/audit-events?limit=${auditPageSize}&offset=${auditOffset.value}`,
    )
    auditEvents.value = response.events
    auditTotal.value = response.total
  } catch (caught) {
    auditError.value = errorText(caught)
  } finally {
    auditBusy.value = false
  }
}
async function auditGoToPage(page: number) {
  auditOffset.value = (page - 1) * auditPageSize
  await loadAudit()
}
function auditActionLabel(action: string) {
  const labels: Record<string, string> = {
    login: '登录', login_failed: '登录失败', logout: '退出登录',
    totp_enrolled: '启用两步验证', totp_confirmed: '确认两步验证', totp_disabled: '关闭两步验证',
    activation_code_generated: '生成兑换码', activation_code_disabled: '禁用兑换码',
    formal_activated: '正式版开通', unit_redeemed: '加量兑换', custom_capacity_redeemed: '自定义版容量兑换',
    mailbox_password_reset: '重置邮箱密码',
  }
  return labels[action] ?? action
}
function selectSecret(event: Event) {
  const input = event.target
  if (input instanceof HTMLInputElement) input.select()
}

onMounted(async () => {
  await load()
  loading.value = false
})
</script>

<template>
  <main class="workspace">
    <header class="page-header">
      <div><p class="eyebrow">账户管理</p><h1>管理员控制台</h1><p class="subtitle">查看账户与当前批次元数据</p></div>
      <div class="header-actions">
        <button class="button secondary" type="button" :disabled="loading || refreshing" aria-label="刷新管理员数据" @click="refresh"><RefreshCw :size="17" :class="{ spinning: refreshing }" />刷新</button>
      </div>
    </header>
    <div v-if="error" class="notice error" role="alert"><AlertCircle :size="17" />{{ error }}</div>
    <div v-if="loading" class="loading" role="status">正在读取运行数据...</div>
    <template v-else>
      <section class="panel" aria-labelledby="stats-title">
        <header class="section-header">
          <div><p class="eyebrow">运行数据</p><h2 id="stats-title">系统资源与统计</h2></div>
          <button class="button secondary" type="button" :disabled="statsLoading" @click="loadStats">刷新</button>
        </header>
        <template v-if="stats">
          <div class="stats-grid">
            <div class="stats-card"><span>CPU</span><strong>{{ stats.runtime.cpu_percent.toFixed(1) }}%</strong><small>{{ stats.runtime.cores }} 核 / 进程内存 {{ formatBytes(stats.runtime.memory_bytes) }}</small></div>
            <div class="stats-card"><span>Redis</span><strong>{{ formatBytes(stats.redis.used_memory_bytes) }}</strong><small>{{ stats.redis.keys }} 键 / {{ stats.redis.connected_clients }} 连接</small></div>
            <div class="stats-card"><span>磁盘</span><strong>{{ formatBytes(stats.disk.used_bytes) }} 已用</strong><small>可用 {{ formatBytes(stats.disk.available_bytes) }} / 共 {{ formatBytes(stats.disk.total_bytes) }}</small></div>
            <div class="stats-card"><span>数据库</span><strong>{{ formatBytes(stats.database.size_bytes) }}</strong><small>{{ stats.database.batches }} 批次 / {{ stats.database.mailboxes }} 邮箱</small><small>连接 {{ stats.database.open_connections ?? 0 }} / {{ stats.database.max_open_connections ?? 0 }}，空闲 {{ stats.database.idle_connections ?? 0 }}，等待 {{ stats.database.wait_count ?? 0 }}</small></div>
          </div>
          <div class="stats-counts">
            <span>用户 {{ stats.database.users }}</span>
            <span>批次 {{ stats.database.batches }}（试用 {{ stats.database.trial_batches }} / 正式 {{ stats.database.formal_batches }}）</span>
            <span>邮箱 {{ stats.database.mailboxes }}</span>
            <span>消息 {{ stats.database.messages }}</span>
            <span>兑换码 {{ stats.database.activation_codes }}（已用 {{ stats.database.redeemed_codes }}）</span>
            <span>审计 {{ stats.database.audit_events }}</span>
          </div>
          <p class="muted stats-updated">更新于 {{ localTime(stats.generated_at) }}（每 {{ Math.max(1, Math.round(stats.interval_seconds / 60)) }} 分钟自动更新）</p>
        </template>
        <p v-if="statsError" class="notice error" role="alert">{{ statsError }}</p>
      </section>
      <section class="panel activation-code-panel" aria-labelledby="activation-code-title">
        <header class="section-header"><div><p class="eyebrow">一次性凭证</p><h2 id="activation-code-title">生成兑换码</h2></div><KeyRound :size="20" /></header>
        <form class="activation-code-form" @submit.prevent="generateCodes">
          <label>生成数量
            <input v-model.number="codeCount" type="number" min="1" max="100" step="1" required>
          </label>
          <button class="button primary" type="submit" :disabled="generating"><KeyRound :size="17" />生成兑换码</button>
        </form>
      </section>
      <section class="panel" aria-labelledby="users-title">
        <header class="section-header"><div><p class="eyebrow">账户与批次</p><h2 id="users-title">用户元数据</h2></div><Users :size="20" /></header>
        <form class="user-search" @submit.prevent="userSearch">
          <label for="user-query">用户名</label>
          <input id="user-query" v-model="userQuery" type="search" placeholder="按用户名搜索" :disabled="userBusy">
          <button class="button secondary" type="submit" :disabled="userBusy">查询</button>
        </form>
        <p v-if="users.length === 0" class="empty">暂无用户</p>
        <div v-else class="table-wrap">
          <table>
            <thead><tr><th>用户</th><th>角色</th><th>批次</th><th>时间</th><th>容量状态</th><th>额度上限</th></tr></thead>
            <tbody>
              <tr v-for="account in users" :key="account.id">
                <td data-label="用户"><strong>{{ account.username }}</strong><small class="mono breakable">{{ account.id }}</small></td>
                <td data-label="角色"><span class="status neutral">{{ account.role === 'admin' ? '管理员' : '普通用户' }}</span></td>
                <td data-label="批次"><template v-if="account.batch"><span :class="['status', batchKindStatus(account.batch.kind)]">{{ batchKindLabel(account.batch.kind) }}</span></template><span v-else class="muted">无批次</span></td>
                <td data-label="时间"><template v-if="account.batch">{{ localTime(account.batch.created_at) }}<small>至 {{ localTime(account.batch.expires_at) }}</small></template><span v-else>{{ localTime(account.created_at) }}</span></td>
                <td data-label="容量状态"><template v-if="account.batch"><span>邮箱 {{ account.batch.mailbox_count }} 个</span><small v-if="account.batch.capacity">邮箱单元 {{ account.batch.capacity.mailbox_units }} / {{ account.batch.capacity.max_mailbox_units }}</small><small v-if="account.batch.capacity">发件单元 {{ account.batch.capacity.sending_units }}<template v-if="account.batch.capacity.max_sending_units !== undefined"> / {{ account.batch.capacity.max_sending_units }}</template></small><small v-if="account.batch.capacity?.remaining_days !== undefined">剩余 {{ account.batch.capacity.remaining_days }} 天</small></template><span v-else class="muted">不适用</span></td>
                <td data-label="额度上限"><template v-if="account.batch"><span>邮箱/小时 {{ account.batch.quota.mailbox_hourly_limit }} 封</span><small v-if="account.batch.quota.batch_lifetime_limit">生命周期 {{ account.batch.quota.batch_lifetime_limit }} 封</small><small v-if="account.batch.quota.batch_daily_limit">批次/日 {{ account.batch.quota.batch_daily_limit }} 封</small></template><span v-else class="muted">不适用</span></td>
              </tr>
            </tbody>
          </table>
          <Pagination v-if="userPageCount > 1" :page="userPage" :page-count="userPageCount" :disabled="userBusy" @change="userGoToPage" />
        </div>
      </section>
      <section class="panel" aria-labelledby="totp-title">
        <header class="section-header"><div><p class="eyebrow">安全设置</p><h2 id="totp-title">两步验证</h2></div><KeyRound :size="20" /></header>
        <div v-if="totpError" class="notice error" role="alert"><AlertCircle :size="17" />{{ totpError }}</div>
        <template v-if="!totpOpen">
          <p class="muted">为管理员登录启用基于时间的动态验证码。</p>
          <button class="button secondary" type="button" @click="toggleTOTP">管理两步验证</button>
        </template>
        <template v-else>
          <template v-if="!totpEnabled && !totpSecret">
            <p class="muted">当前未启用。</p>
            <button class="button primary" type="button" :disabled="totpBusy" @click="enrollTOTP">启用两步验证</button>
          </template>
          <template v-else-if="!totpEnabled">
            <p class="notice warning">请在认证器中添加以下账户，然后输入当前验证码完成启用。密钥仅本次显示。</p>
            <label>账户密钥<input readonly :value="totpSecret" @focus="selectSecret"></label>
            <label>otpauth URI<textarea readonly rows="2" :value="totpURI"></textarea></label>
            <label for="totp-code">验证码<input id="totp-code" v-model="totpCode" inputmode="numeric" placeholder="6 位数字"></label>
            <button class="button primary" type="button" :disabled="totpBusy || totpCode.length !== 6" @click="confirmTOTP">确认启用</button>
          </template>
          <template v-else>
            <p class="muted">已启用。登录时需要输入认证器中的 6 位验证码。</p>
            <button class="button secondary" type="button" :disabled="totpBusy" @click="disableTOTP">关闭两步验证</button>
          </template>
          <button class="button secondary" type="button" @click="totpOpen = false; totpSecret = ''; totpURI = ''; totpCode = ''">收起</button>
        </template>
      </section>
      <section class="panel" aria-labelledby="audit-title">
        <header class="section-header"><div><p class="eyebrow">安全审计</p><h2 id="audit-title">审计事件</h2></div><History :size="20" /></header>
        <div v-if="auditError" class="notice error" role="alert"><AlertCircle :size="17" />{{ auditError }}</div>
        <template v-if="!auditOpen">
          <p class="muted">查看登录、两步验证、兑换码与密码操作记录。</p>
          <button class="button secondary" type="button" @click="toggleAudit">查看审计事件</button>
        </template>
        <template v-else>
          <div class="table-wrap" v-if="auditEvents.length">
            <table>
              <thead><tr><th>时间</th><th>操作者</th><th>动作</th><th>对象</th></tr></thead>
              <tbody>
                <tr v-for="event in auditEvents" :key="event.id">
                  <td data-label="时间">{{ localTime(event.created_at) }}</td>
                  <td data-label="操作者"><template v-if="event.actor_username">{{ event.actor_username }}</template><span v-else class="muted">系统</span></td>
                  <td data-label="动作">{{ auditActionLabel(event.action) }}</td>
                  <td data-label="对象"><small class="mono breakable">{{ event.subject_id }}</small></td>
                </tr>
              </tbody>
            </table>
          </div>
          <p v-else class="empty">暂无审计事件</p>
          <div class="pagination">
            <button class="button secondary" type="button" :disabled="auditBusy" @click="loadAudit">刷新</button>
          </div>
          <Pagination v-if="auditPageCount > 1" :page="auditPage" :page-count="auditPageCount" :disabled="auditBusy" @change="auditGoToPage" />
        </template>
      </section>
    </template>

    <div v-if="codes.length" class="modal-backdrop" role="presentation">
      <section class="modal" role="dialog" aria-modal="true" aria-labelledby="codes-title">
        <header class="modal-header"><div><p class="eyebrow">一次性结果</p><h2 id="codes-title">单元兑换码</h2></div><button class="button secondary" type="button" @click="exportCodes">导出全部</button><button class="icon-button" type="button" aria-label="关闭兑换码" title="关闭" @click="closeCodes"><X :size="18" /></button></header>
        <p class="notice warning">兑换码仅在本窗口显示。关闭后将从页面内存清除，无法恢复。</p>
        <ul class="code-list">
          <li v-for="code in visibleCodes" :key="code.id">
            <div><code class="breakable">{{ code.code }}</code></div>
            <span v-if="code.disabled" class="status danger">已禁用</span>
            <template v-else>
              <button class="icon-button" type="button" :aria-label="`复制兑换码 ${code.id}`" title="复制" @click="copyCode(code)"><Check v-if="copiedCode === code.id" :size="17" /><Copy v-else :size="17" /></button>
              <button class="icon-button danger-button" type="button" :aria-label="`禁用兑换码 ${code.id}`" title="禁用" @click="disableCode(code)"><Ban :size="17" /></button>
            </template>
          </li>
        </ul>
        <button v-if="codes.length > codeCollapseLimit" class="button secondary" type="button" @click="codesExpanded = !codesExpanded">{{ codesExpanded ? '收起' : `展开全部（${codes.length} 个）` }}</button>
      </section>
    </div>
    <footer class="app-footer">
      <span>问题或建议，请联系 <a href="mailto:me@devbug.site">me@devbug.site</a></span>
    </footer>
  </main>
</template>
