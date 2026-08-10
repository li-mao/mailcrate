<script setup lang="ts">
import { ref, watch } from 'vue'

const props = defineProps<{
  page: number
  pageCount: number
  disabled?: boolean
}>()
const emit = defineEmits<{ change: [page: number] }>()

const jump = ref(props.page)

watch(() => props.page, (page) => {
  jump.value = page
})

function go(target: number) {
  if (target < 1 || target > props.pageCount || target === props.page) return
  emit('change', target)
}

function submitJump() {
  const target = Math.floor(Number(jump.value))
  if (Number.isInteger(target)) go(target)
}
</script>

<template>
  <div class="pagination">
    <button class="button secondary" type="button" :disabled="disabled || page <= 1" @click="go(1)">最前</button>
    <button class="button secondary" type="button" :disabled="disabled || page <= 1" @click="go(page - 1)">上一页</button>
    <span class="page-indicator">第 {{ page }} / {{ pageCount }} 页</span>
    <form class="page-jump" @submit.prevent="submitJump">
      <label>跳至第 <input v-model.number="jump" type="number" min="1" :max="pageCount" :disabled="disabled" aria-label="跳至第几页"> 页</label>
      <button class="button secondary" type="submit" :disabled="disabled">跳转</button>
    </form>
    <button class="button secondary" type="button" :disabled="disabled || page >= pageCount" @click="go(page + 1)">下一页</button>
    <button class="button secondary" type="button" :disabled="disabled || page >= pageCount" @click="go(pageCount)">最后</button>
  </div>
</template>
