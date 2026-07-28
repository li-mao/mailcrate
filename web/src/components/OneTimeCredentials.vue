<script setup lang="ts">
import { ref } from 'vue'
import { Check, Copy, X } from 'lucide-vue-next'

export interface OneTimeCredential {
  mailbox_id: string
  address: string
  password: string
}

defineProps<{ credentials: OneTimeCredential[] }>()
const emit = defineEmits<{ close: [] }>()
const copied = ref('')

async function copy(value: string, id: string) {
  await navigator.clipboard.writeText(value)
  copied.value = id
}

function close() {
  copied.value = ''
  emit('close')
}
</script>

<template>
  <div class="modal-backdrop" role="presentation">
    <section class="modal" role="dialog" aria-modal="true" aria-labelledby="credential-title">
      <header class="modal-header">
        <div>
          <p class="eyebrow">一次性凭据</p>
          <h2 id="credential-title">密码只显示一次</h2>
        </div>
        <button class="icon-button" type="button" aria-label="关闭一次性凭据" title="关闭" @click="close">
          <X :size="18" />
        </button>
      </header>
      <p class="notice warning">关闭窗口后密码会立即从当前页面清除，无法再次读取。</p>
      <ul class="credential-list">
        <li v-for="credential in credentials" :key="credential.mailbox_id">
          <span class="muted breakable">{{ credential.address }}</span>
          <code class="breakable">{{ credential.password }}</code>
          <button class="icon-button" type="button" :aria-label="`复制 ${credential.address} 的密码`" title="复制密码" @click="copy(credential.password, credential.mailbox_id)">
            <Check v-if="copied === credential.mailbox_id" :size="17" />
            <Copy v-else :size="17" />
          </button>
          <span class="copy-status" aria-live="polite">{{ copied === credential.mailbox_id ? '已复制' : '' }}</span>
        </li>
      </ul>
    </section>
  </div>
</template>
