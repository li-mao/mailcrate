<script setup lang="ts">
import { ref } from 'vue'
import { Check, Copy, Eye, EyeOff, KeyRound, Mail } from 'lucide-vue-next'
import type { MailboxView, QuotaSummary } from '../domain/batch'

defineProps<{ mailboxes: MailboxView[]; quota: QuotaSummary }>()
const emit = defineEmits<{ reset: [mailbox: MailboxView]; error: [message: string] }>()

const revealed = ref(new Set<string>())
const copied = ref('')

function togglePassword(mailboxID: string) {
  const next = new Set(revealed.value)
  if (next.has(mailboxID)) next.delete(mailboxID)
  else next.add(mailboxID)
  revealed.value = next
}

async function copyPassword(mailbox: MailboxView) {
  if (!mailbox.password) return
  try {
    await navigator.clipboard.writeText(mailbox.password)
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
      <span>单邮箱每小时 <strong>{{ quota.mailbox_hourly_limit }}</strong></span>
      <span v-if="quota.batch_lifetime_limit">批次生命周期 <strong>{{ quota.batch_lifetime_limit }}</strong></span>
      <span v-if="quota.batch_daily_limit">批次每日 <strong>{{ quota.batch_daily_limit }}</strong></span>
    </div>
    <ul class="mailbox-list">
      <li v-for="mailbox in mailboxes" :key="mailbox.id">
        <div class="mailbox-details">
          <span class="breakable">{{ mailbox.address }}</span>
          <small class="mono breakable">{{ mailbox.id }}</small>
          <template v-if="mailbox.password">
            <code v-if="revealed.has(mailbox.id)" class="breakable">{{ mailbox.password }}</code>
            <span v-else class="password-mask" aria-label="密码已隐藏">••••••••</span>
          </template>
          <p v-else class="muted password-reset-note">当前密码不可用，请重置密码。</p>
        </div>
        <div class="mailbox-actions">
          <template v-if="mailbox.password">
            <button
              class="icon-button"
              type="button"
              :aria-label="`${revealed.has(mailbox.id) ? '隐藏' : '显示'} ${mailbox.address} 的密码`"
              :title="revealed.has(mailbox.id) ? '隐藏密码' : '显示密码'"
              @click="togglePassword(mailbox.id)"
            >
              <EyeOff v-if="revealed.has(mailbox.id)" :size="17" />
              <Eye v-else :size="17" />
            </button>
            <button class="icon-button" type="button" :aria-label="`复制 ${mailbox.address} 的密码`" title="复制密码" @click="copyPassword(mailbox)">
              <Check v-if="copied === mailbox.id" :size="17" />
              <Copy v-else :size="17" />
            </button>
          </template>
          <button class="button secondary" type="button" :aria-label="`重置 ${mailbox.address} 的密码`" @click="emit('reset', mailbox)">
            <KeyRound :size="16" />重置密码
          </button>
        </div>
      </li>
    </ul>
  </section>
</template>
