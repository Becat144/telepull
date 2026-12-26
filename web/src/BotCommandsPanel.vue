<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  Bookmark, Bot, Eye, FileText, Lock, RefreshCw, Send, ShieldCheck, TriangleAlert,
} from 'lucide-vue-next'
import { api, post, profileId, profiles, put, run, when } from './api'
import type {
  BotRemoteStatus, ReportScheduleConfig, SavedCommandReceipt, SavedCommandsConfig,
} from './models'

const loading = ref(true)
const busy = ref<Record<string, boolean>>({})

const saved = ref<SavedCommandsConfig>({
  enabled: false, allow_pause: true, allow_resume: true, allow_status: true, min_msg_id: 0, recent_receipts: [],
})

const bot = ref<BotRemoteStatus>({
  enabled: false, has_token: false, allowed_user_ids: [], allow_write: false,
  profile_binding: profileId, running: false, webhook_conflict: false, last_error: '', bot_username: '', recent_receipts: [],
})
const botToken = ref('')
const keepToken = ref(true)
const userIdsText = ref('')

const report = ref<ReportScheduleConfig>({
  enabled: false, daily_enabled: true, weekly_enabled: false,
  send_hour: 9, send_minute: 0, timezone: 'Asia/Shanghai', channels: [],
  send_empty: false, include_source_names: true,
})
const sendHourText = ref('09:00')
const previewPeriod = ref<'daily' | 'weekly'>('daily')
const reportPreview = ref<{ title: string; content: string; period_start: number; period_end: number }>()

const reportChannels = [
  { id: 'telegram', label: 'Telegram 通知' },
  { id: 'feishu', label: '飞书机器人' },
  { id: 'wecom', label: '企业微信' },
  { id: 'bark', label: 'Bark' },
  { id: 'generic', label: '通用 Webhook' },
]

const profileOptions = computed(() => {
  const list = profiles.value.map(p => ({ id: p.id, label: `${p.name || '账号'} (${p.id})` }))
  if (!list.some(p => p.id === profileId)) list.unshift({ id: profileId, label: `当前账号 (${profileId})` })
  return list
})

const readonlyCommands = [
  { cmd: '/status', desc: '查看运行状态与暂停原因' },
  { cmd: '/queue', desc: '查看队列待办与下载进度' },
  { cmd: '/disk', desc: '查看 NAS 剩余空间与存储池状态' },
  { cmd: '/today', desc: '查看今日入库文件数与下载量' },
  { cmd: '/proxy', desc: '查看当前代理模式与节点状态' },
]
const writeCommands = [
  { cmd: '/download', desc: '发送链接立即入队下载' },
  { cmd: '/pause', desc: '暂停领取新任务（正在下载的批次收尾）' },
  { cmd: '/resume', desc: '恢复领取任务' },
  { cmd: '/retry', desc: '重试失败任务（批量重试需确认按钮）' },
]

function receiptText(r: SavedCommandReceipt) {
  return r.command || r.text || r.message || `指令 #${r.msg_id || r.id || ''}`
}
function receiptState(r: SavedCommandReceipt) {
  if (r.ok === true || r.state === 'ok' || r.state === 'success' || r.status === 'ok') return { label: r.status || '已执行', cls: 'completed' }
  if (r.ok === false || r.state === 'error' || r.status === 'error') return { label: '失败', cls: 'failed' }
  return { label: r.state || r.status || '已接收', cls: 'warn' }
}
function receiptTime(r: SavedCommandReceipt) {
  return when(r.created_at || r.at)
}

async function loadAll(silent = false) {
  const work = async () => {
    const [sc, bs, rs] = await Promise.all([
      api<SavedCommandsConfig>('commands/saved'),
      api<BotRemoteStatus>('commands/bot/status'),
      api<ReportScheduleConfig>('reports/schedule'),
    ])
    saved.value = { ...sc, recent_receipts: sc.recent_receipts || [] }
    bot.value = { ...bs, allowed_user_ids: bs.allowed_user_ids || [], recent_receipts: bs.recent_receipts || [] }
    userIdsText.value = bot.value.allowed_user_ids.join(', ')
    botToken.value = ''
    report.value = { ...rs, channels: rs.channels || [] }
    sendHourText.value = `${String(report.value.send_hour || 0).padStart(2, '0')}:${String(report.value.send_minute || 0).padStart(2, '0')}`
  }
  if (silent) {
    try { await work() } catch { /* 静默 */ }
  } else {
    loading.value = true
    await run(work)
    loading.value = false
  }
}

async function saveSavedCommands() {
  if (busy.value.saved) return
  busy.value.saved = true
  await run(async () => {
    saved.value = await put<SavedCommandsConfig>('commands/saved', {
      enabled: saved.value.enabled,
      allow_pause: saved.value.allow_pause,
      allow_resume: saved.value.allow_resume,
      allow_status: saved.value.allow_status,
      min_msg_id: saved.value.min_msg_id,
    })
    saved.value.recent_receipts = saved.value.recent_receipts || []
  }, '收藏夹指令设置已保存')
  busy.value.saved = false
}

function parseUserIds(): number[] {
  if (!userIdsText.value.trim()) return []
  const parts = userIdsText.value.split(/[\s,，;；]+/).filter(Boolean)
  return parts.map(p => {
    const n = Number(p)
    if (!/^\d{4,20}$/.test(p) || !Number.isSafeInteger(n)) throw new Error(`Telegram 用户 ID「${p}」无效，请输入纯数字 ID`)
    return n
  })
}

async function saveBot() {
  if (busy.value.bot) return
  busy.value.bot = true
  await run(async () => {
    const ids = parseUserIds()
    if (bot.value.enabled && !bot.value.has_token && !botToken.value.trim()) {
      throw new Error('首次启用 Bot 遥控请填写 Bot Token')
    }
    if (bot.value.enabled && !ids.length) {
      throw new Error('请至少填写一个允许遥控的私聊用户数字 ID，避免 Bot 对所有人开放')
    }
    const body: Record<string, unknown> = {
      enabled: bot.value.enabled,
      allowed_user_ids: ids,
      allow_write: bot.value.allow_write,
      profile_binding: bot.value.profile_binding,
      keep_token: keepToken.value || !botToken.value.trim(),
    }
    if (botToken.value.trim()) body.bot_token = botToken.value.trim()
    bot.value = await put<BotRemoteStatus>('commands/bot', body)
    bot.value.allowed_user_ids = bot.value.allowed_user_ids || []
    bot.value.recent_receipts = bot.value.recent_receipts || []
    userIdsText.value = bot.value.allowed_user_ids.join(', ')
    botToken.value = ''
    keepToken.value = true
  }, 'Telegram Bot 遥控配置已保存')
  busy.value.bot = false
}

function toggleChannel(id: string, checked: boolean) {
  const set = new Set(report.value.channels || [])
  if (checked) set.add(id)
  else set.delete(id)
  report.value.channels = [...set]
}

function parseSendTime() {
  const m = /^(\d{1,2}):(\d{2})$/.exec(sendHourText.value.trim())
  if (!m) throw new Error('发送时间格式无效，请使用 HH:MM')
  const hour = Number(m[1])
  const minute = Number(m[2])
  if (hour < 0 || hour > 23 || minute < 0 || minute > 59) throw new Error('发送时间超出有效范围（00:00–23:59）')
  return { send_hour: hour, send_minute: minute }
}

async function saveReportSchedule() {
  if (busy.value.report) return
  busy.value.report = true
  await run(async () => {
    const t = parseSendTime()
    report.value = await put<ReportScheduleConfig>('reports/schedule', { ...report.value, ...t })
    sendHourText.value = `${String(report.value.send_hour).padStart(2, '0')}:${String(report.value.send_minute).padStart(2, '0')}`
  }, '日报与周报发送计划已保存')
  busy.value.report = false
}

async function previewReport() {
  if (busy.value.preview) return
  busy.value.preview = true
  await run(async () => {
    reportPreview.value = await post<typeof reportPreview.value>('reports/preview', {
      period_kind: previewPeriod.value,
      include_source_names: report.value.include_source_names,
    })
  })
  busy.value.preview = false
}

async function sendReportNow() {
  if (busy.value.sendNow) return
  busy.value.sendNow = true
  await run(async () => {
    const res = await post<{ ok: boolean; sent: number }>('reports/send-now', { period_kind: previewPeriod.value })
    if (!res.sent) throw new Error('本次发送成功数为 0，请检查上方是否已启用通知推送通道或报告通道勾选')
  }, '测试报表已发送至已配置的推送通道')
  busy.value.sendNow = false
}

onMounted(() => { void loadAll() })
</script>

<template>
  <div class="stack bot-panel">
    <div class="row end">
      <button type="button" class="plain" :disabled="loading" @click="loadAll()">
        <RefreshCw :class="{ spinning: loading }" />刷新指令与报表状态
      </button>
    </div>

    <!-- #17 收藏夹指令增强 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Bookmark />收藏夹指令增强</h2>
        <label class="check">
          <input v-model="saved.enabled" type="checkbox">
          <strong>启用收藏夹指令</strong>
        </label>
      </div>
      <div class="notice">
        <ShieldCheck />
        <span>
          安全规则：仅识别<strong>本人新发、独占一行且为纯文本</strong>的指令，忽略历史补扫、转发、编辑和带媒体的视频。识别出的保留指令不会再被当作普通分类标签继承。
        </span>
      </div>
      <div class="row wrap gap-16">
        <label class="check"><input v-model="saved.allow_pause" type="checkbox">允许 <code>#暂停</code></label>
        <label class="check"><input v-model="saved.allow_resume" type="checkbox">允许 <code>#继续</code></label>
        <label class="check"><input v-model="saved.allow_status" type="checkbox">允许 <code>#状态</code></label>
      </div>
      <small>指令状态会写回管理台，并通过已配置的私人通知渠道回执结果。手动暂停不能被收藏夹指令外的计划自动绕过（仍受 Telegram 限流冷却约束）。</small>

      <div v-if="saved.recent_receipts?.length" class="inset stack tight">
        <small>最近指令回执</small>
        <div v-for="(r, i) in saved.recent_receipts?.slice(0, 6) || []" :key="r.id || i" class="row split receipt-row">
          <span class="mono">{{ receiptText(r) }}</span>
          <div class="row gap-8">
            <span class="pill" :class="receiptState(r).cls">{{ receiptState(r).label }}</span>
            <small class="muted">{{ receiptTime(r) }}</small>
          </div>
        </div>
      </div>

      <div class="row end">
        <button type="button" class="primary" :disabled="busy.saved" @click="saveSavedCommands">
          {{ busy.saved ? '保存中…' : '保存收藏夹指令设置' }}
        </button>
      </div>
    </section>

    <!-- #18 Telegram Bot 遥控 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Bot />Telegram Bot 遥控</h2>
        <div class="row gap-8">
          <span class="pill" :class="bot.running ? 'completed' : bot.enabled ? 'warn' : ''">
            {{ bot.running ? `运行中${bot.bot_username ? ' · @' + bot.bot_username : ''}` : bot.enabled ? '已启用 · 未连接' : '已停用' }}
          </span>
          <label class="check"><input v-model="bot.enabled" type="checkbox"><strong>启用遥控</strong></label>
        </div>
      </div>

      <div v-if="bot.webhook_conflict" class="notice warn">
        <TriangleAlert />
        <span>检测到该 Bot 已设置 Webhook，与 <code>getUpdates</code> 长轮询冲突。为保护现有推送服务，本功能不会删除 Webhook，请先前往 @BotFather 更换独立 Bot 或解除 Webhook。</span>
      </div>
      <div v-if="bot.last_error" class="notice err">
        <TriangleAlert />
        <span>Bot 运行错误：{{ bot.last_error }}</span>
      </div>

      <div class="grid2">
        <label>Bot Token（加密保存）
          <input
            v-model.trim="botToken"
            type="password"
            autocomplete="off"
            :placeholder="bot.has_token ? '已保存 Bot Token（留空保持不变）' : '123456789:AAH...'"
          >
        </label>
        <label>绑定目标账号
          <select v-model="bot.profile_binding">
            <option v-for="p in profileOptions" :key="p.id" :value="p.id">{{ p.label }}</option>
          </select>
        </label>
      </div>
      <label v-if="bot.has_token" class="check">
        <input v-model="keepToken" type="checkbox">保持使用已保存的 Bot Token（{{ keepToken && !botToken ? 'keep_token=true' : '若输入新 Token 将替换' }}）
      </label>

      <div class="stack tight">
        <label>允许的私聊用户数字 ID（多个用逗号或换行分隔）
          <textarea v-model="userIdsText" rows="2" placeholder="例如 123456789, 987654321" />
        </label>
        <small>仅响应上述白名单用户在 Telegram「私聊」中发送的指令；群聊、频道、非白名单与过期回调一律忽略。</small>
      </div>

      <div class="inset row split wrap">
        <div>
          <strong>允许执行写入命令（下载 / 暂停 / 恢复 / 重试）</strong>
          <div><small>关闭时为只读模式，仅开放查询类命令，适合给家人或运维机器人使用。</small></div>
        </div>
        <label class="check">
          <input v-model="bot.allow_write" type="checkbox">
          {{ bot.allow_write ? '已允许写入' : '只读模式' }}
        </label>
      </div>

      <div class="cheatsheet-grid">
        <div class="inset stack tight">
          <div class="row gap-6"><Eye /><strong>只读查询命令（始终可用）</strong></div>
          <div v-for="c in readonlyCommands" :key="c.cmd" class="cmd-line">
            <code class="mono">{{ c.cmd }}</code><small>{{ c.desc }}</small>
          </div>
        </div>
        <div class="inset stack tight">
          <div class="row gap-6"><Lock /><strong>写入控制命令（需开启写入权限）</strong></div>
          <div v-for="c in writeCommands" :key="c.cmd" class="cmd-line">
            <code class="mono">{{ c.cmd }}</code>
            <small>
              {{ c.desc }}
              <span v-if="!bot.allow_write" class="pill warn cmd-lock">当前已锁定</span>
            </small>
          </div>
        </div>
      </div>

      <div v-if="bot.recent_receipts?.length" class="inset stack tight">
        <small>最近 Bot 指令记录</small>
        <div v-for="(r, i) in bot.recent_receipts?.slice(0, 5) || []" :key="r.id || i" class="row split receipt-row">
          <span class="mono">{{ receiptText(r) }}</span>
          <div class="row gap-8">
            <span class="pill" :class="receiptState(r).cls">{{ receiptState(r).label }}</span>
            <small class="muted">{{ receiptTime(r) }}</small>
          </div>
        </div>
      </div>

      <div class="row end">
        <button type="button" class="primary" :disabled="busy.bot" @click="saveBot">
          {{ busy.bot ? '保存中…' : '保存 Bot 遥控设置' }}
        </button>
      </div>
    </section>

    <!-- #48 下载日报与周报 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><FileText />下载日报与周报</h2>
        <label class="check">
          <input v-model="report.enabled" type="checkbox">
          <strong>启用定期发送</strong>
        </label>
      </div>
      <small>默认汇总上一个已结束的自然日（00:00–24:00）或自然周（周一至周日），逐通道独立记录回执，单通道失败不影响其他通道。</small>

      <div class="row wrap gap-16">
        <label class="check"><input v-model="report.daily_enabled" type="checkbox">发送日报</label>
        <label class="check"><input v-model="report.weekly_enabled" type="checkbox">发送周报（周一发送上周数据）</label>
      </div>

      <div class="grid2">
        <label>发送时间
          <input v-model="sendHourText" type="time">
        </label>
        <label>时区（IANA）
          <input v-model.trim="report.timezone" placeholder="Asia/Shanghai">
        </label>
      </div>

      <div class="stack tight">
        <small>复用上方「消息推送」已启用的通知通道发送：</small>
        <div class="row wrap gap-12">
          <label v-for="ch in reportChannels" :key="ch.id" class="check">
            <input
              type="checkbox"
              :checked="report.channels.includes(ch.id)"
              @change="toggleChannel(ch.id, ($event.target as HTMLInputElement).checked)"
            >
            {{ ch.label }}
          </label>
        </div>
      </div>

      <div class="row wrap gap-16">
        <label class="check"><input v-model="report.send_empty" type="checkbox">无下载活动的空周期也发送</label>
        <label class="check"><input v-model="report.include_source_names" type="checkbox">报表中包含频道/订阅名称（默认隐藏路径与消息原文）</label>
      </div>

      <div class="row end">
        <button type="button" class="primary" :disabled="busy.report" @click="saveReportSchedule">
          {{ busy.report ? '保存中…' : '保存报表发送计划' }}
        </button>
      </div>

      <div class="inset stack tight">
        <div class="row split wrap">
          <div class="row gap-10 wrap">
            <strong>报表预览与试发</strong>
            <select v-model="previewPeriod" class="period-select">
              <option value="daily">上个自然日 · 日报</option>
              <option value="weekly">上个自然周 · 周报</option>
            </select>
          </div>
          <div class="row gap-8">
            <button type="button" :disabled="busy.preview" @click="previewReport">
              <Eye />{{ busy.preview ? '生成中…' : '预览报表样例' }}
            </button>
            <button type="button" class="primary" :disabled="busy.sendNow" @click="sendReportNow">
              <Send />{{ busy.sendNow ? '发送中…' : '立即发送一次' }}
            </button>
          </div>
        </div>
        <div v-if="reportPreview" class="preview-card surface-raised stack tight">
          <div class="row split">
            <strong>{{ reportPreview.title }}</strong>
            <small class="muted">{{ when(reportPreview.period_start) }} ~ {{ when(reportPreview.period_end) }}</small>
          </div>
          <pre class="preview-pre">{{ reportPreview.content }}</pre>
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.cheatsheet-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.cmd-line { display: grid; grid-template-columns: 92px 1fr; align-items: baseline; gap: 8px; }
.cmd-line code { font-weight: 600; color: var(--blue); }
.cmd-lock { margin-left: 4px; font-size: 11px; padding: 0 6px; }
.receipt-row { padding: 4px 0; border-bottom: 0.5px solid var(--edge); }
.receipt-row:last-child { border-bottom: none; }
.period-select { width: auto; min-width: 160px; }
.preview-card { padding: 12px 14px; border-radius: var(--radius-md); border: 0.5px solid var(--edge); }
.preview-pre {
  margin: 0; white-space: pre-wrap; word-break: break-word;
  font-family: var(--mono); font-size: 12px; line-height: 1.6; color: var(--fg-2);
}
.spinning { animation: bot-spin 1s linear infinite; }
@keyframes bot-spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
@media (max-width: 720px) {
  .cheatsheet-grid { grid-template-columns: minmax(0, 1fr); }
}
</style>
