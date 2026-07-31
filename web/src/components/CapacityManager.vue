<script setup lang="ts">
import { computed, ref } from 'vue'
import { Gauge, MailPlus, Send } from 'lucide-vue-next'
import { mailboxQuote, parseCodes, sendingQuote } from '../capacity/form'
import type { CapacityRedemptionRequest } from '../capacity/form'
import type { BatchView } from '../domain/batch'

const props = defineProps<{
  batch: BatchView
  busy: boolean
  redeem: (request: CapacityRedemptionRequest) => Promise<boolean>
}>()

const mailboxCodes = ref('')
const sendingCodes = ref('')
const startDate = ref(props.batch.capacity?.earliest_redeemable_date ?? props.batch.daily?.[0]?.date ?? '')
const dayCount = ref(1)
const layerCount = ref(1)

const mailboxPreview = computed(() => mailboxQuote(props.batch, mailboxCodes.value))
const sendingPreview = computed(() => sendingQuote(props.batch, startDate.value, dayCount.value, layerCount.value))
const sendingCodesMatch = computed(() => parseCodes(sendingCodes.value).length === sendingPreview.value.codeCount)

async function redeemMailbox() {
  if (props.busy || !mailboxPreview.value.enabled) return
  const succeeded = await props.redeem({ purpose: 'mailbox', codes: parseCodes(mailboxCodes.value) })
  if (succeeded) mailboxCodes.value = ''
}

async function redeemSending() {
  if (props.busy || !sendingPreview.value.enabled || !sendingCodesMatch.value) return
  const succeeded = await props.redeem({
    purpose: 'sending', codes: parseCodes(sendingCodes.value), start_date: startDate.value,
    day_count: dayCount.value, layer_count: layerCount.value,
  })
  if (succeeded) sendingCodes.value = ''
}
</script>

<template>
  <section class="panel capacity-manager" aria-labelledby="capacity-title">
    <header class="section-header">
      <div><p class="eyebrow">正式版容量</p><h2 id="capacity-title">容量管理</h2></div>
      <Gauge :size="20" aria-hidden="true" />
    </header>
    <div v-if="batch.capacity" class="quota-strip">
      <span>当前邮箱 {{ batch.mailboxes.length }} 个</span>
      <span>邮箱加量单位 {{ batch.capacity.mailbox_units }} / {{ batch.capacity.max_mailbox_units }}</span>
    </div>

    <div class="capacity-forms">
      <form class="capacity-form" @submit.prevent="redeemMailbox">
        <div><p class="eyebrow">邮箱容量</p><h3>增加邮箱账户</h3></div>
        <label for="mailbox-codes">邮箱兑换码</label>
        <textarea id="mailbox-codes" v-model="mailboxCodes" rows="3" autocomplete="off" spellcheck="false" placeholder="每行一个兑换码" :disabled="busy" />
        <p class="quote">需要 {{ mailboxPreview.codeCount }} 个兑换码，价格 USD {{ mailboxPreview.priceUSD.toFixed(2) }}</p>
        <p class="quote">新增邮箱 {{ mailboxPreview.addedMailboxes ?? 0 }} 个，总计 {{ mailboxPreview.totalMailboxes ?? batch.mailboxes.length }} 个</p>
        <p v-if="!mailboxPreview.enabled && mailboxPreview.codeCount" class="form-error">{{ mailboxPreview.reason }}</p>
        <button class="button primary" type="submit" :disabled="busy || !mailboxPreview.enabled">
          <MailPlus :size="17" />兑换邮箱容量
        </button>
      </form>

      <form class="capacity-form" @submit.prevent="redeemSending">
        <div><p class="eyebrow">发信容量</p><h3>增加每日发信额度</h3></div>
        <label for="sending-codes">发信兑换码</label>
        <textarea id="sending-codes" v-model="sendingCodes" rows="3" autocomplete="off" spellcheck="false" placeholder="兑换码数量应与预览一致" :disabled="busy" />
        <div class="capacity-fields">
          <label>开始日期<input v-model="startDate" type="date" :min="batch.capacity?.earliest_redeemable_date" :max="batch.daily?.at(-1)?.date" :disabled="busy"></label>
          <label>连续天数<input v-model.number="dayCount" type="number" min="1" max="7" :disabled="busy"></label>
          <label>增加层数<input v-model.number="layerCount" type="number" min="1" max="3" :disabled="busy"></label>
        </div>
        <p class="quote">需要 {{ sendingPreview.codeCount }} 个兑换码，价格 USD {{ sendingPreview.priceUSD.toFixed(2) }}</p>
        <p v-if="!sendingPreview.enabled" class="form-error">{{ sendingPreview.reason }}</p>
        <p v-else-if="!sendingCodesMatch" class="form-error">请输入与预览数量一致的兑换码。</p>
        <button class="button primary" type="submit" :disabled="busy || !sendingPreview.enabled || !sendingCodesMatch">
          <Send :size="17" />兑换发信容量
        </button>
      </form>
    </div>

    <div v-if="batch.daily?.length" class="table-wrap">
      <h3>每日额度</h3>
      <table>
        <thead><tr><th>日期</th><th>加量层数</th><th>邮箱倍率</th><th>单邮箱每小时</th><th>批次每日</th></tr></thead>
        <tbody>
          <tr v-for="daily in batch.daily" :key="daily.date">
            <td data-label="日期">{{ daily.date }}</td>
            <td data-label="加量层数">{{ daily.added_layers }}</td>
            <td data-label="邮箱倍率">{{ daily.mail_multiplier }}</td>
            <td data-label="单邮箱每小时">{{ daily.mailbox_hourly_limit }}</td>
            <td data-label="批次每日">{{ daily.batch_daily_limit }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
