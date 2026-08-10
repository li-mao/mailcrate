<script setup lang="ts">
import { Server } from 'lucide-vue-next'

defineProps<{ config: {
  smtp_hostname: string
  smtp_port: number
  smtp_encryption: string
  imap_hostname: string
  imap_port: number
  imap_encryption: string
} }>()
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
    <p class="muted client-hint">网页不提供邮件查看，仅支持简单纯文本邮件（无附件）。请使用 <a href="https://www.thunderbird.net/" target="_blank" rel="noopener noreferrer">Thunderbird</a> 等客户端收发。</p>
  </section>
</template>
