<script setup lang="ts">
import { Download, Server } from 'lucide-vue-next'

defineProps<{ config: {
  smtp_hostname: string
  smtp_port: number
  smtp_encryption: string
  imap_hostname: string
  imap_port: number
  imap_encryption: string
}; onExport?: () => void }>()
</script>

<template>
  <section class="panel" aria-labelledby="client-config-title">
    <header class="section-header">
      <div><p class="eyebrow">客户端配置</p><h2 id="client-config-title">Thunderbird</h2></div>
      <Server :size="20" aria-hidden="true" />
    </header>
    <dl class="config-grid">
      <div><dt>SMTP 服务器</dt><dd class="breakable">{{ config.smtp_hostname }}</dd></div>
      <div><dt>SMTP 端口</dt><dd>{{ config.smtp_port }} / {{ config.smtp_encryption.toUpperCase() }}</dd></div>
      <div><dt>IMAP 服务器</dt><dd class="breakable">{{ config.imap_hostname }}</dd></div>
      <div><dt>IMAP 端口</dt><dd>{{ config.imap_port }} / {{ config.imap_encryption.toUpperCase() }}</dd></div>
    </dl>
    <div v-if="onExport" class="config-actions">
      <button class="button secondary" type="button" @click="onExport"><Download :size="17" />下载邮箱配置</button>
    </div>
  </section>
</template>
