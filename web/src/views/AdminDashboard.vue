<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { AlertCircle, Ban, Check, Copy, KeyRound, RefreshCw, Users, X } from 'lucide-vue-next'
import { ApiError, apiRequest } from '../api/client'
import NodeManager, { type NodeView } from '../components/NodeManager.vue'

interface QuotaSummary { mailbox_hourly_limit: number; batch_lifetime_limit: number; batch_daily_limit: number }
interface AdminBatch {
  kind: 'trial' | 'formal'; created_at: string; expires_at: string; extension_count: number; quota: QuotaSummary
}
interface AdminUser {
  id: string; username: string; role: 'admin' | 'user'; home_node_id: string; created_at: string; batch: AdminBatch | null
}
interface PlainCode { id: string; code: string; created_at: string; disabled?: boolean }

const users = ref<AdminUser[]>([])
const nodes = ref<NodeView[]>([])
const codes = ref<PlainCode[]>([])
const loading = ref(true)
const refreshing = ref(false)
const generating = ref(false)
const copiedCode = ref('')
const error = ref('')

function localTime(value: string) {
  return new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' }).format(new Date(value))
}
function errorText(caught: unknown) {
  if (caught instanceof ApiError && caught.status === 403) return '当前账户没有管理员权限。'
  return caught instanceof Error ? caught.message : '请求失败，请稍后重试。'
}
async function load() {
  error.value = ''
  try {
    const [userResponse, nodeResponse] = await Promise.all([
      apiRequest<{ users: AdminUser[] }>('/api/v1/admin/users'),
      apiRequest<{ nodes: NodeView[] }>('/api/v1/admin/nodes'),
    ])
    users.value = userResponse.users
    nodes.value = nodeResponse.nodes
  } catch (caught) {
    error.value = errorText(caught)
  }
}
async function refresh() {
  refreshing.value = true
  await load()
  refreshing.value = false
}
async function generateCodes() {
  generating.value = true
  error.value = ''
  try {
    const response = await apiRequest<{ codes: PlainCode[] }>('/api/v1/admin/activation-codes', {
      method: 'POST', body: JSON.stringify({ count: 1 }),
    })
    codes.value = response.codes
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
  await navigator.clipboard.writeText(code.code)
  copiedCode.value = code.id
}
function closeCodes() {
  copiedCode.value = ''
  codes.value = []
}
function updateNode(updated: NodeView) {
  nodes.value = nodes.value.map((node) => node.id === updated.id ? updated : node)
}

onMounted(async () => {
  await load()
  loading.value = false
})
</script>

<template>
  <main class="workspace">
    <header class="page-header">
      <div><p class="eyebrow">运行管理</p><h1>管理员控制台</h1><p class="subtitle">查看账户、批次和节点运行元数据</p></div>
      <div class="header-actions">
        <button class="button secondary" type="button" :disabled="loading || refreshing" aria-label="刷新管理员数据" @click="refresh"><RefreshCw :size="17" :class="{ spinning: refreshing }" />刷新</button>
        <button class="button primary" type="button" :disabled="generating" aria-label="生成开通码" @click="generateCodes"><KeyRound :size="17" />生成开通码</button>
      </div>
    </header>
    <div v-if="error" class="notice error" role="alert"><AlertCircle :size="17" />{{ error }}</div>
    <div v-if="loading" class="loading" role="status">正在读取运行数据...</div>
    <template v-else>
      <section class="panel" aria-labelledby="users-title">
        <header class="section-header"><div><p class="eyebrow">账户与批次</p><h2 id="users-title">用户元数据</h2></div><Users :size="20" /></header>
        <p v-if="users.length === 0" class="empty">暂无用户</p>
        <div v-else class="table-wrap">
          <table>
            <thead><tr><th>用户</th><th>角色</th><th>所属节点</th><th>批次</th><th>时间</th><th>额度上限</th></tr></thead>
            <tbody>
              <tr v-for="account in users" :key="account.id">
                <td data-label="用户"><strong>{{ account.username }}</strong><small class="mono breakable">{{ account.id }}</small></td>
                <td data-label="角色"><span class="status neutral">{{ account.role === 'admin' ? '管理员' : '普通用户' }}</span></td>
                <td class="mono breakable" data-label="所属节点">{{ account.home_node_id || '未分配' }}</td>
                <td data-label="批次"><template v-if="account.batch"><span :class="['status', account.batch.kind === 'formal' ? 'success' : 'warning']">{{ account.batch.kind === 'formal' ? '正式版' : '试用版' }}</span><small>延期 {{ account.batch.extension_count }} / 2</small></template><span v-else class="muted">无批次</span></td>
                <td data-label="时间"><template v-if="account.batch">{{ localTime(account.batch.created_at) }}<small>至 {{ localTime(account.batch.expires_at) }}</small></template><span v-else>{{ localTime(account.created_at) }}</span></td>
                <td data-label="额度上限"><template v-if="account.batch"><span>邮箱/小时 {{ account.batch.quota.mailbox_hourly_limit }}</span><small v-if="account.batch.quota.batch_lifetime_limit">生命周期 {{ account.batch.quota.batch_lifetime_limit }}</small><small v-if="account.batch.quota.batch_daily_limit">批次/日 {{ account.batch.quota.batch_daily_limit }}</small></template><span v-else class="muted">不适用</span></td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
      <NodeManager :nodes="nodes" @updated="updateNode" @error="error = $event" />
    </template>

    <div v-if="codes.length" class="modal-backdrop" role="presentation">
      <section class="modal" role="dialog" aria-modal="true" aria-labelledby="codes-title">
        <header class="modal-header"><div><p class="eyebrow">一次性结果</p><h2 id="codes-title">新开通码</h2></div><button class="icon-button" type="button" aria-label="关闭开通码" title="关闭" @click="closeCodes"><X :size="18" /></button></header>
        <p class="notice warning">开通码仅在本窗口显示。关闭后将从页面内存清除，无法恢复。</p>
        <ul class="code-list">
          <li v-for="code in codes" :key="code.id">
            <div><code class="breakable">{{ code.code }}</code><small class="mono breakable">{{ code.id }}</small></div>
            <span v-if="code.disabled" class="status danger">已禁用</span>
            <template v-else>
              <button class="icon-button" type="button" :aria-label="`复制开通码 ${code.id}`" title="复制" @click="copyCode(code)"><Check v-if="copiedCode === code.id" :size="17" /><Copy v-else :size="17" /></button>
              <button class="icon-button danger-button" type="button" :aria-label="`禁用开通码 ${code.id}`" title="禁用" @click="disableCode(code)"><Ban :size="17" /></button>
            </template>
          </li>
        </ul>
      </section>
    </div>
  </main>
</template>
