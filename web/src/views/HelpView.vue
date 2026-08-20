<script setup lang="ts">
import { AlertCircle, BookOpen, Code2, Download, Server } from 'lucide-vue-next'
import { useRouter } from 'vue-router'
import { useSessionStore } from '../stores/session'
import {
  IMAP_ENCRYPTION,
  IMAP_HOSTNAME,
  IMAP_PORT,
  MAIL_DOMAIN,
  SMTP_ENCRYPTION,
  SMTP_HOSTNAME,
  SMTP_PORT,
  THUNDERBIRD_URL,
} from '../domain/client-config'

const router = useRouter()
const session = useSessionStore()

const settings = [
  { role: '收件（IMAP）', host: IMAP_HOSTNAME, port: String(IMAP_PORT), encryption: IMAP_ENCRYPTION, auth: '普通密码' },
  { role: '发件（SMTP）', host: SMTP_HOSTNAME, port: String(SMTP_PORT), encryption: SMTP_ENCRYPTION, auth: '普通密码' },
]

function goConsole() {
  router.push(session.user?.role === 'admin' ? '/admin' : '/dashboard')
}
</script>

<template>
  <main class="help-page">
    <header class="help-header">
      <a class="brand" href="/" aria-label="mailcrate.dev 首页"><span class="brand-mark"><BookOpen :size="20" /></span><span><strong>mailcrate.dev</strong><small>使用帮助</small></span></a>
      <button v-if="session.user" class="button primary" type="button" @click="goConsole">进入控制台</button>
    </header>

    <section class="panel help-intro">
      <p class="eyebrow">说明</p>
      <p>网页端只负责账号、邮箱与额度管理，<strong>不提供邮件阅读</strong>。收发测试邮件请使用邮件客户端，并通过 SMTP/IMAP 完成；支持同批次邮箱之间互发互收与任意邮件格式（含附件），单封原始邮件不超过 16 KiB。</p>
    </section>

    <section class="panel" aria-labelledby="thunderbird-title">
      <header class="section-header"><div><p class="eyebrow">客户端</p><h2 id="thunderbird-title">Thunderbird 配置</h2></div><Download :size="20" aria-hidden="true" /></header>
      <ol class="help-steps">
        <li>下载并安装 <a :href="THUNDERBIRD_URL" target="_blank" rel="noopener noreferrer">Thunderbird</a>（官方客户端）。</li>
        <li>打开「账户设置 → 添加邮件账户 → 手动配置」，使用完整邮箱地址（<code>{{ MAIL_DOMAIN }}</code> 结尾）作为用户名，密码填写控制台「邮箱与额度」中对应邮箱显示的密码。</li>
        <li>按下表填写服务器、端口、连接安全性与验证方式，然后测试并完成。</li>
      </ol>
      <table class="help-table">
        <thead>
          <tr><th>用途</th><th>服务器</th><th>端口</th><th>连接安全性</th><th>验证方式</th></tr>
        </thead>
        <tbody>
          <tr v-for="item in settings" :key="item.role">
            <td data-label="用途">{{ item.role }}</td>
            <td data-label="服务器"><code>{{ item.host }}</code></td>
            <td data-label="端口">{{ item.port }}</td>
            <td data-label="连接安全性">{{ item.encryption }}</td>
            <td data-label="验证方式">{{ item.auth }}</td>
          </tr>
        </tbody>
      </table>
      <div class="notice warning help-issues" role="note">
        <AlertCircle :size="17" />
        <span>提示「无法找到服务器」：先检查本机 DNS/代理（fake-ip）是否把域名解析到非真实 IP，再确认云安全组已放行 2525/1143 端口。提示认证失败：用户名必须填完整邮箱地址，密码是该邮箱的密码，可在控制台「重置密码」后更新。</span>
      </div>
    </section>

    <section class="panel" aria-labelledby="python-title">
      <header class="section-header"><div><p class="eyebrow">代码示例</p><h2 id="python-title">Python（标准库 smtplib / imaplib）</h2></div><Code2 :size="20" aria-hidden="true" /></header>
      <pre><code>import smtplib, imaplib

# SMTP 发送（STARTTLS）
smtp = smtplib.SMTP('{{ SMTP_HOSTNAME }}', {{ SMTP_PORT }})
smtp.starttls()
smtp.login('发件邮箱地址', '邮箱密码')
smtp.sendmail('发件邮箱地址', ['收件邮箱地址'],
              'Subject: 主题\r\n\r\n正文')
smtp.quit()

# IMAP 收取（隐式 TLS）
imap = imaplib.IMAP4_SSL('{{ IMAP_HOSTNAME }}', {{ IMAP_PORT }})
imap.login('收件邮箱地址', '邮箱密码')
imap.select('INBOX')
_, data = imap.search(None, 'ALL')
for num in data[0].split():
    _, message = imap.fetch(num, '(RFC822)')
    print(message[0][1])
imap.logout()</code></pre>
    </section>

    <section class="panel" aria-labelledby="javascript-title">
      <header class="section-header"><div><p class="eyebrow">代码示例</p><h2 id="javascript-title">JavaScript（nodemailer / imapflow）</h2></div><Code2 :size="20" aria-hidden="true" /></header>
      <pre><code>const nodemailer = require('nodemailer')

// SMTP 发送（STARTTLS），在 async 函数中使用
const smtp = nodemailer.createTransport({
  host: '{{ SMTP_HOSTNAME }}', port: {{ SMTP_PORT }}, secure: false,
  auth: { user: '发件邮箱地址', pass: '邮箱密码' },
})
await smtp.sendMail({
  from: '发件邮箱地址', to: '收件邮箱地址',
  subject: '主题', text: '正文',
})

// IMAP 收取（隐式 TLS）：使用 imapflow 包
const { ImapFlow } = require('imapflow')
const client = new ImapFlow({
  host: '{{ IMAP_HOSTNAME }}', port: {{ IMAP_PORT }}, secure: true,
  auth: { user: '收件邮箱地址', pass: '邮箱密码' },
})
await client.connect()
const lock = await client.getMailboxLock('INBOX')
for await (const message of client.fetch('1:*', { envelope: true, source: true })) {
  console.log(message.envelope.subject, message.source.toString())
}
lock.release()
await client.logout()</code></pre>
      <p class="muted help-note">收发双方必须是同一批次内的邮箱；不同批次之间不能互发。</p>
    </section>

    <footer class="app-footer">
      <span><a href="/">返回首页</a> · 问题或建议，请联系 <a href="mailto:me@devbug.site">me@devbug.site</a></span>
    </footer>
  </main>
</template>
