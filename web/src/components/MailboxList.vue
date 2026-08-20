<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Check, Copy, Download, Eye, EyeOff, KeyRound, Mail } from 'lucide-vue-next'
import { copyText } from '../clipboard'
import Pagination from './Pagination.vue'
import type { MailboxView, QuotaSummary } from '../domain/batch'

const props = withDefaults(defineProps<{
  mailboxes: MailboxView[]
  quota: QuotaSummary
  disabled?: boolean
  resettingMailboxId?: string
  onExport?: () => void
}>(), {
  disabled: false,
  resettingMailboxId: '',
})
const emit = defineEmits<{ reset: [mailbox: MailboxView]; error: [message: string] }>()

const revealed = ref(new Set<string>())
const copied = ref('')
const pageSize = 20
const offset = ref(0)
const pageMailboxes = computed(() => props.mailboxes.slice(offset.value, offset.value + pageSize))
const currentPage = computed(() => Math.floor(offset.value / pageSize) + 1)
const pageCount = computed(() => Math.max(1, Math.ceil(props.mailboxes.length / pageSize)))

function goToPage(page: number) {
  offset.value = (page - 1) * pageSize
}

watch(
  () => props.mailboxes.length,
  (length) => {
    if (offset.value >= length) {
      offset.value = Math.max(0, Math.ceil(length / pageSize) - 1) * pageSize
    }
  },
)

watch(
  () => props.mailboxes.map(mailbox => [mailbox.id, mailbox.password] as const),
  (current, previous) => {
    const currentPasswords = new Map(current)
    const previousPasswords = new Map(previous)
    const nextRevealed = new Set(revealed.value)
    for (const mailboxID of nextRevealed) {
      if (!currentPasswords.has(mailboxID) || currentPasswords.get(mailboxID) !== previousPasswords.get(mailboxID)) {
        nextRevealed.delete(mailboxID)
      }
    }
    revealed.value = nextRevealed
    if (copied.value && (!currentPasswords.has(copied.value) || currentPasswords.get(copied.value) !== previousPasswords.get(copied.value))) {
      copied.value = ''
    }
  },
)

function togglePassword(mailboxID: string) {
  const next = new Set(revealed.value)
  if (next.has(mailboxID)) next.delete(mailboxID)
  else next.add(mailboxID)
  revealed.value = next
}

async function copyPassword(mailbox: MailboxView) {
  if (!mailbox.password) return
  try {
    await copyText(mailbox.password)
    copied.value = mailbox.id
  } catch {
    emit('error', '复制密码失败，请检查浏览器权限。')
  }
}
</script>

<template>
  <section class="panel" aria-labelledby="mailboxes-title">
    <header class="section-header">
      <div><p class="eyebrow">协议账户</p><h2 id="mailboxes-title">邮箱与额度</h2></div>
      <Mail :size="20" aria-hidden="true" />
    </header>
    <div class="quota-strip">
      <span>单邮箱每小时 <strong>{{ quota.mailbox_hourly_limit }} 封</strong></span>
      <span v-if="quota.batch_lifetime_limit">批次生命周期 <strong>{{ quota.batch_lifetime_limit }} 封</strong></span>
      <span v-if="quota.batch_daily_limit">整批每日 <strong>{{ quota.batch_daily_limit }} 封</strong><small class="muted">（共享）</small></span>
      <small class="muted">群发按收件人数折算：1 封发给 N 人 = N 封</small>
      <button v-if="onExport" class="button secondary" type="button" @click="onExport"><Download :size="14" />下载邮箱配置</button>
    </div>
    <ul class="mailbox-list">
      <li v-for="mailbox in pageMailboxes" :key="mailbox.id">
        <div class="mailbox-line">
          <div class="mailbox-identity">
            <span class="mailbox-address" :title="mailbox.address">{{ mailbox.address }}</span>
            <small v-if="mailbox.nickname" class="breakable">{{ mailbox.nickname }}</small>
          </div>
          <div class="mailbox-password">
            <template v-if="mailbox.password">
              <code v-if="revealed.has(mailbox.id)" class="breakable">{{ mailbox.password }}</code>
              <span v-else class="password-mask" aria-label="密码已隐藏">••••••••</span>
            </template>
            <p v-else class="muted password-reset-note">当前密码不可用，请重置密码。</p>
          </div>
          <span class="password-actions">
            <template v-if="mailbox.password">
              <button
                class="icon-button"
                type="button"
                :aria-label="`${revealed.has(mailbox.id) ? '隐藏' : '显示'} ${mailbox.address} 的密码`"
                :title="revealed.has(mailbox.id) ? '隐藏密码' : '显示密码'"
                :disabled="disabled"
                @click="togglePassword(mailbox.id)"
              >
                <EyeOff v-if="revealed.has(mailbox.id)" :size="17" />
                <Eye v-else :size="17" />
              </button>
              <button class="icon-button" type="button" :aria-label="`复制 ${mailbox.address} 的密码`" title="复制密码" :disabled="disabled" @click="copyPassword(mailbox)">
                <Check v-if="copied === mailbox.id" :size="17" />
                <Copy v-else :size="17" />
              </button>
            </template>
            <button
              class="button secondary"
              type="button"
              :aria-label="`重置 ${mailbox.address} 的密码`"
              :aria-busy="resettingMailboxId === mailbox.id"
              :disabled="disabled"
              @click="emit('reset', mailbox)"
            >
              <KeyRound :size="16" />重置密码
            </button>
          </span>
        </div>
      </li>
    </ul>
    <Pagination v-if="mailboxes.length > pageSize" :page="currentPage" :page-count="pageCount" @change="goToPage" />
  </section>
</template>
