<script setup lang="ts">
import { computed, ref } from 'vue'
import { Gauge, Send } from 'lucide-vue-next'
import { capacityQuote, parseCodes } from '../capacity/form'
import type { CapacityRedemptionRequest } from '../capacity/form'
import type { BatchView } from '../domain/batch'

const props = defineProps<{
  batch: BatchView
  busy: boolean
  redeem: (request: CapacityRedemptionRequest) => Promise<boolean>
}>()

const days = ref(1)
const mailboxUnits = ref(0)
const sendingUnits = ref(0)
const codes = ref('')

const preview = computed(() => capacityQuote(props.batch, days.value, mailboxUnits.value, sendingUnits.value, codes.value))

async function redeemCapacity() {
  if (props.busy || !preview.value.enabled) return
  const succeeded = await props.redeem({
    days: days.value,
    mailbox_units: mailboxUnits.value,
    sending_units: sendingUnits.value,
    codes: parseCodes(codes.value),
  })
  if (succeeded) codes.value = ''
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
      <span>批次到期 {{ batch.expires_at.slice(0, 10) }}</span>
    </div>

    <form class="capacity-form" @submit.prevent="redeemCapacity">
      <div><p class="eyebrow">按天租用</p><h3>增加邮箱与发信容量</h3></div>
      <div class="capacity-fields">
        <label for="capacity-days">天数（1–30）<input id="capacity-days" v-model.number="days" type="number" min="1" max="30" :disabled="busy"></label>
        <label for="capacity-mailbox-units">邮箱单元（每单元 5 个邮箱）<input id="capacity-mailbox-units" v-model.number="mailboxUnits" type="number" min="0" max="99" :disabled="busy"></label>
        <label for="capacity-sending-units">发件单元（最多 2，倍率 +1）<input id="capacity-sending-units" v-model.number="sendingUnits" type="number" min="0" max="2" :disabled="busy"></label>
      </div>
      <label for="capacity-codes">兑换码（每行一个）</label>
      <textarea id="capacity-codes" v-model="codes" rows="3" autocomplete="off" spellcheck="false" placeholder="每行一个兑换码" :disabled="busy" />
      <p class="quote">需要 {{ preview.codeCount }} 个兑换码，价格 USD {{ preview.priceUSD.toFixed(2) }}</p>
      <p class="quote">新增邮箱 {{ preview.addedMailboxes }} 个，总计 {{ preview.totalMailboxes }} 个</p>
      <p v-if="preview.enabled" class="notice warning">批次将于 {{ preview.newExpiresAt }} 到期；开始兑换后免费 7 天窗口将被兑换窗口替换。</p>
      <p v-if="!preview.enabled && preview.codeCount" class="form-error">{{ preview.reason }}</p>
      <button class="button primary" type="submit" :disabled="busy || !preview.enabled">
        <Send :size="17" />兑换容量
      </button>
    </form>

    <div v-if="batch.daily?.length" class="table-wrap">
      <h3>每日额度</h3>
      <table>
        <thead><tr><th>日期</th><th>邮箱单元</th><th>发件单元</th><th>单邮箱每小时（封）</th><th>批次每日（封）</th></tr></thead>
        <tbody>
          <tr v-for="daily in preview.enabled ? preview.dailyAfter : batch.daily" :key="daily.date">
            <td data-label="日期">{{ daily.date }}</td>
            <td data-label="邮箱单元">{{ daily.mailbox_units }}</td>
            <td data-label="发件单元">{{ daily.sending_units }}</td>
            <td data-label="单邮箱每小时（封）">{{ daily.mailbox_hourly_limit }}</td>
            <td data-label="批次每日（封）">{{ daily.batch_daily_limit }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
