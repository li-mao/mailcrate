<script setup lang="ts">
import { ref } from 'vue'
import { Server, Wifi, WifiOff } from 'lucide-vue-next'
import { apiRequest } from '../api/client'

export interface NodeView {
  id: string
  smtp_hostname: string
  imap_hostname: string
  user_capacity: number
  accepting_assignments: boolean
  healthy: boolean
  assigned_users: number
  created_at: string
}

defineProps<{ nodes: NodeView[] }>()
const emit = defineEmits<{ updated: [node: NodeView]; error: [text: string] }>()
const saving = ref('')

async function toggle(node: NodeView) {
  saving.value = node.id
  try {
    const updated = await apiRequest<NodeView>(`/api/v1/admin/nodes/${encodeURIComponent(node.id)}`, {
      method: 'PATCH', body: JSON.stringify({ accepting_assignments: !node.accepting_assignments }),
    })
    emit('updated', updated)
  } catch (error) {
    emit('error', error instanceof Error ? error.message : '节点更新失败')
  } finally {
    saving.value = ''
  }
}
</script>

<template>
  <section class="panel" aria-labelledby="nodes-title">
    <header class="section-header">
      <div><p class="eyebrow">基础设施</p><h2 id="nodes-title">节点容量</h2></div>
      <Server :size="20" aria-hidden="true" />
    </header>
    <p v-if="nodes.length === 0" class="empty">暂无节点</p>
    <div v-else class="table-wrap">
      <table>
        <thead><tr><th>节点</th><th>状态</th><th>主机</th><th>用户容量</th><th>新分配</th></tr></thead>
        <tbody>
          <tr v-for="node in nodes" :key="node.id">
            <td class="mono breakable" data-label="节点">{{ node.id }}</td>
            <td data-label="状态"><span :class="['status', node.healthy ? 'success' : 'danger']"><Wifi v-if="node.healthy" :size="14" /><WifiOff v-else :size="14" />{{ node.healthy ? '健康' : '异常' }}</span></td>
            <td class="breakable" data-label="主机">{{ node.smtp_hostname }}<br><span class="muted">{{ node.imap_hostname }}</span></td>
            <td data-label="用户容量">{{ node.assigned_users }} / {{ node.user_capacity }}</td>
            <td data-label="新分配">
              <label class="switch">
                <input type="checkbox" :checked="node.accepting_assignments" :disabled="saving === node.id" :aria-label="`允许 ${node.id} 接收新分配`" @change="toggle(node)">
                <span aria-hidden="true"></span>
              </label>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
