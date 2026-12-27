<script setup lang="ts">
import { ask } from './confirm'
import { computed, ref, watch } from 'vue'
import {
  Bell, ChevronDown, Copy, Crown, FileText, Filter, Gauge, Link2,
  LockKeyhole, Monitor, RefreshCw, ShieldCheck, SlidersHorizontal, Trash2,
} from 'lucide-vue-next'
import {
  api, appUrl, auth, desktopSetCloseAction, desktopState, notify, post, refresh, run, signOut, transportSecure,
} from './api'
import { defaultRoutingConfig, type DesktopCloseAction, type DesktopState, type QuickTokenStatus, type Settings } from './models'
import { isDesktop, isFnos } from './platform'
import PageTabs, { type PageTabItem } from './PageTabs.vue'
import Directory from './Directory.vue'
import Layout from './Layout.vue'
import Rules from './Rules.vue'
import Notifications from './Notifications.vue'
import Logs from './Logs.vue'
import ScheduleQuotaPanel from './ScheduleQuotaPanel.vue'
import ConfigBackupPanel from './ConfigBackupPanel.vue'

type Section = 'download' | 'notifications' | 'security' | 'logs'
const props = withDefaults(defineProps<{ section?: Section }>(), { section: 'download' })

const tabs: PageTabItem[] = [
  { to: '/settings/download', label: '下载与归档', icon: SlidersHorizontal },
  { to: '/settings/notifications', label: '通知与联动', icon: Bell },
  { to: '/settings/security', label: '安全与快捷指令', icon: ShieldCheck },
  { to: '/settings/logs', label: '运行日志', icon: FileText },
]

const speedPresets = [
  { id: 'steady', label: '稳健档', limit: 2, threads: 4, hint: '2 并发 × 4 线程 · 普通账号推荐，防限流', vip: false },
  { id: 'balanced', label: '均衡档', limit: 2, threads: 8, hint: '2 并发 × 8 线程 · 兼顾速度与稳定性', vip: false },
  { id: 'premium', label: '会员高速档', limit: 4, threads: 12, hint: '4 并发 × 12 线程 · Premium 会员推荐', vip: true },
] as const

const values = ref<Settings>()
const savedSnapshot = ref('')
const origins = ref('')
const savedOrigins = ref('')
const current = ref('')
const password = ref('')
const confirmPassword = ref('')
const busy = ref(false)
const tokenStatus = ref<QuickTokenStatus>({ enabled: false, hint: '' })
const tokenLoaded = ref(false)
const freshSecret = ref('')

const webhookEndpoint = computed(() => location.origin + appUrl('api/quick-download/webhook'))

// 桌面免密自动登录态：首启随机口令模式下首次设密无需旧密码，设密成功后自动退出免密态
const initialDesktopLock = computed(() => Boolean(auth.value?.desktop && auth.value?.desktop_auto_login))

// ===================== 桌面窗口与托盘 =====================
const desktopInfo = ref<DesktopState>()
const desktopCloseAction = ref<DesktopCloseAction>('hide')
const desktopBusy = ref(false)
const closeActionOptions: { value: DesktopCloseAction; label: string; desc: string }[] = [
  { value: 'hide', label: '最小化到系统托盘继续后台下载（推荐）', desc: '关闭窗口后下载任务继续运行，托盘图标可随时唤醒主窗口。' },
  { value: 'quit', label: '直接退出 TelePull', desc: '关闭窗口即退出程序，未完成的下载任务会被暂停。' },
]
// 仅在宿主确认托盘已就绪后展示最小化选项。
const trayAvailable = computed(() => desktopInfo.value?.tray_available === true)
const desktopSectionLoaded = ref(false)

async function loadDesktopState() {
  if (desktopSectionLoaded.value || !isDesktop.value) return
  await run(async () => {
    const s = await desktopState()
    desktopSectionLoaded.value = true
    desktopInfo.value = s
    desktopCloseAction.value = s.close_action
  })
}

async function setCloseAction(action: DesktopCloseAction) {
  if (desktopBusy.value || desktopCloseAction.value === action) return
  desktopBusy.value = true
  await run(async () => {
    desktopInfo.value = await desktopSetCloseAction(action)
    desktopCloseAction.value = action
  }, action === 'hide' ? '关闭按钮已设为最小化到系统托盘' : '关闭按钮已设为直接退出')
  desktopBusy.value = false
}

const cspHeading = computed(() => isFnos.value
  ? '高级 · 飞牛桌面内嵌访问（CSP 可信来源）'
  : '高级 · 反向代理内嵌访问（CSP 可信来源）')

async function loadSection(sec: Section) {
  if ((sec === 'download' || sec === 'security') && !values.value) {
    await run(async () => {
      const s = await api<Settings>('settings')
      if (!s.categories) s.categories = { enabled: false, fallback_mode: 'uncategorized', uncategorized: '未分类', rules: [] }
      if (!s.routing) s.routing = defaultRoutingConfig(true)
      if (!s.routing.saved_context_tag) {
        s.routing.saved_context_tag = { enabled: false, ttl_minutes: 10, reset_tags: ['结束', '重置', 'clear'] }
      }
      values.value = s
      savedSnapshot.value = JSON.stringify({ ...s, frame_ancestors: undefined })
      origins.value = (s.frame_ancestors || []).join('\n')
      savedOrigins.value = origins.value
    })
  }
  if (sec === 'security' && !tokenLoaded.value) {
    await run(async () => {
      tokenStatus.value = await api<QuickTokenStatus>('quick-download/token')
      tokenLoaded.value = true
    })
  }
}

watch(() => props.section, sec => { void loadSection(sec); if (sec === 'security') void loadDesktopState() }, { immediate: true })

const activePreset = computed(() => {
  if (!values.value) return undefined
  return speedPresets.find(p => p.limit === values.value!.limit && p.threads === values.value!.threads)
})

const downloadDirty = computed(() => {
  if (!values.value || !savedSnapshot.value) return false
  return JSON.stringify({ ...values.value, frame_ancestors: undefined }) !== savedSnapshot.value
})

const originsDirty = computed(() => origins.value.trim() !== savedOrigins.value.trim())

const originsCount = computed(() => origins.value.split('\n').map(s => s.trim()).filter(Boolean).length)

const advancedDownloadSummary = computed(() => {
  if (!values.value) return ''
  const parts = [`${values.value.limit}并发×${values.value.threads}线程`, `预留 ${values.value.min_free_mb} MB`]
  if (values.value.naming_template) parts.push('自定义命名')
  if (values.value.ffmpeg_path) parts.push('自定义 FFmpeg')
  return parts.join(' · ')
})

const activeFilterCount = computed(() => {
  const r = values.value?.rule
  if (!r) return 0
  let n = 0
  if (r.min_size_mb > 0) n++
  if (r.max_size_mb > 0) n++
  if (r.min_duration_sec > 0) n++
  if (r.max_duration_sec > 0) n++
  if (r.min_height > 0) n++
  if (r.allow_animated) n++
  if (r.include_keywords?.length) n++
  if (r.exclude_keywords?.length) n++
  if (r.exclude_regex?.trim()) n++
  return n
})

function selectPreset(limit: number, threads: number) {
  if (!values.value) return
  values.value.limit = limit
  values.value.threads = threads
}

async function save() {
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    const body = props.section === 'security'
      ? { frame_ancestors: origins.value.split('\n').map(s => s.trim()).filter(Boolean) }
      : { ...values.value, frame_ancestors: undefined }
    const updated = await api<Settings>('settings', 'PUT', body)
    if (props.section === 'security') {
      origins.value = (updated.frame_ancestors || []).join('\n')
      savedOrigins.value = origins.value
    } else {
      values.value = updated
      savedSnapshot.value = JSON.stringify({ ...updated, frame_ancestors: undefined })
    }
    await refresh()
  }, '设置已保存')
  busy.value = false
}

async function generateQuickToken() {
  if (busy.value) return
  if (tokenStatus.value.enabled && !await ask('重新生成将使旧的快捷下载令牌立即失效，确定继续？')) return
  busy.value = true
  await run(async () => {
    const res = await post<QuickTokenStatus>('quick-download/token')
    tokenStatus.value = res
    freshSecret.value = res.plain_secret || ''
  }, '快捷下载令牌已生成，请立即复制保存')
  busy.value = false
}

async function revokeQuickToken() {
  if (busy.value || !await ask('确定吊销快捷下载 API 令牌？外部快捷指令将无法再推送链接。')) return
  busy.value = true
  await run(async () => {
    tokenStatus.value = await api<QuickTokenStatus>('quick-download/token', 'DELETE')
    freshSecret.value = ''
  }, '令牌已吊销')
  busy.value = false
}

async function copyText(val: string, label: string) {
  try {
    await navigator.clipboard.writeText(val)
    notify(`${label}已复制到剪贴板`)
  } catch {
    notify(val)
  }
}

function copyWebhookCurl() {
  const token = freshSecret.value || '<YOUR_TOKEN>'
  const cmd = `curl -fsS -X POST '${webhookEndpoint.value}' -H 'Authorization: Bearer ${token}' -H 'Content-Type: application/json' -d '{"links":"https://t.me/channel/123","allow_partial":true}'`
  void copyText(cmd, 'curl 测试命令')
}

function copyShortcutTemplate() {
  const token = freshSecret.value || '<YOUR_TOKEN>'
  const tpl = `URL: ${webhookEndpoint.value}\nMethod: POST\nHeader Authorization: Bearer ${token}\nHeader Content-Type: application/json\nBody: {"links":"<剪贴板链接>","allow_partial":true}`
  void copyText(tpl, '快捷指令配置摘要')
}

async function logout(all: boolean) {
  if (busy.value || (all && !await ask('确定让所有设备退出管理台，包括此设备？'))) return
  busy.value = true
  await run(async () => {
    if (!all && password.value !== confirmPassword.value) throw new Error('两次新密码输入不一致')
    if (all) await post('auth/logout-all')
    // 桌面免密自动登录态下首次设密：old_password 传空字符串即可，无需旧密码
    else await post('auth/password', { old_password: initialDesktopLock.value ? '' : current.value, new_password: password.value })
    signOut()
  }, all ? '已退出全部设备' : '密码已修改，请重新登录')
  busy.value = false
}
</script>
<template>
  <div class="stack page-view">
    <div class="hub-bar">
      <PageTabs :items="tabs" aria-label="系统设置分段" />
    </div>

    <div v-if="!transportSecure && section === 'security'" class="notice warn">
      当前使用 HTTP，管理员密码与 API 令牌会明文传输，建议通过 HTTPS 访问。
    </div>

    <!-- 1. 下载与归档：常用开箱即用 + 高级按需折叠 -->
    <div v-if="section === 'download' && values" class="stack">
    <form class="stack" @submit.prevent="save">
      <section class="panel stack">
        <div class="panel-head">
          <h2 class="heading-with-icon"><Gauge />常用下载与归档</h2>
          <span class="pill" :class="activePreset ? 'completed' : 'active'">
            {{ activePreset ? activePreset.label : `自定义 · ${values.limit} 并发 × ${values.threads} 线程` }}
          </span>
        </div>

        <div class="stack tight">
          <strong>下载速度档位</strong>
          <div class="preset-grid">
            <button
              v-for="p in speedPresets"
              :key="p.id"
              type="button"
              class="preset-card"
              :aria-pressed="values.limit === p.limit && values.threads === p.threads"
              :class="{ chosen: values.limit === p.limit && values.threads === p.threads }"
              @click="selectPreset(p.limit, p.threads)"
            >
              <span class="preset-head">
                <strong>
                  <Crown v-if="p.vip" class="vip-crown" />
                  {{ p.label }}
                </strong>
                <span class="pill" :class="values.limit === p.limit && values.threads === p.threads ? 'completed' : ''">
                  {{ p.limit }}×{{ p.threads }}
                </span>
              </span>
              <small>{{ p.hint }}</small>
            </button>
          </div>
        </div>

        <Directory v-model="values.default_target" optional />
        <Layout v-model:layout="values.media_mode" v-model:template="values.naming_template" hide-template />
        <small>默认目录与布局用于新订阅及单链接下载；如需把指定订阅直接上传至 Google Drive / OneDrive，请前往 <RouterLink class="link" to="/connect/drive">连接配置 → 网盘直传</RouterLink>。</small>
      </section>

      <details class="disclosure-panel">
        <summary>
          <span class="heading-with-icon"><SlidersHorizontal />高级下载与自愈参数</span>
          <span class="summary-meta">
            <span>{{ advancedDownloadSummary }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="stack">
          <div class="grid2">
            <label>同时下载文件数<input v-model.number="values.limit" min="1" max="32" type="number" required></label>
            <label>单文件下载线程数<input v-model.number="values.threads" min="1" max="64" type="number" required></label>
          </div>
          <div class="grid2">
            <label>大文件独立成批阈值 (MB)<input v-model.number="values.large_file_mb" min="0" max="102400" type="number" required></label>
            <label>卡死自动重连超时 (秒，0 关闭)<input v-model.number="values.stall_timeout_sec" min="0" max="3600" type="number" required></label>
          </div>
          <div class="grid2">
            <label>磁盘安全预留空间 (MB)<input v-model.number="values.min_free_mb" type="number" min="0" required></label>
            <label>FFmpeg 路径<input v-model.trim="values.ffmpeg_path" placeholder="留空自动查找系统 FFmpeg"></label>
          </div>
          <label>自定义文件名模板
            <input v-model.trim="values.naming_template" placeholder="留空使用布局默认命名">
            <small>可用变量 <code>{channel}</code> <code>{category}</code> <code>{year}</code> <code>{month}</code> <code>{date}</code> <code>{msg_id}</code> <code>{tag}</code> <code>{title}</code> <code>{filename}</code> <code>{part}</code> <code>{ext}</code>。留空默认使用 <code>[标签] 智能清洗标题_消息ID</code>。</small>
          </label>
        </div>
      </details>

      <details class="disclosure-panel">
        <summary>
          <span class="heading-with-icon"><Filter />全局基础过滤规则（体积 / 时长 / 关键词 / 正则）</span>
          <span class="summary-meta">
            <span class="pill" :class="activeFilterCount ? 'active' : ''">
              {{ activeFilterCount ? `已启用 ${activeFilterCount} 项条件` : '默认无限制' }}
            </span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <Rules v-model="values.rule" />
      </details>

      <div class="save-bar">
        <small v-if="downloadDirty" class="warning">有未保存的设置更改</small>
        <small v-else>所有更改保存后立即对新任务生效。</small>
        <button class="primary" :disabled="busy">{{ busy ? '保存中…' : '保存下载与归档设置' }}</button>
      </div>
    </form>
    <ScheduleQuotaPanel />
    </div>

    <!-- 2. 通知与联动 -->
    <Notifications v-else-if="section === 'notifications'" />

    <!-- 3. 安全与快捷指令 -->
    <div v-else-if="section === 'security'" class="stack">
      <div class="settings-grid">
        <section class="panel stack">
          <div class="panel-head">
            <h2 class="heading-with-icon"><Link2 />手机快捷指令 · API 令牌</h2>
            <span class="pill" :class="tokenStatus.enabled ? 'completed' : ''">
              {{ tokenStatus.enabled ? '已启用 · ' + tokenStatus.hint : '未启用' }}
            </span>
          </div>
          <small>供 iOS 快捷指令、Android HTTP Shortcuts 或浏览器脚本一键向 TelePull 推送 Telegram 视频链接（仅限入队权限，无法读写系统设置）。</small>

          <div v-if="freshSecret" class="notice ok stack tight">
            <div class="row split">
              <strong>请立即复制（关闭后不再显示明文）：</strong>
              <button type="button" class="primary" @click="copyText(freshSecret, 'API 令牌')"><Copy />复制令牌</button>
            </div>
            <code class="mono">{{ freshSecret }}</code>
          </div>

          <div class="inset stack tight">
            <small>接口：<code>POST {{ webhookEndpoint }}</code></small>
            <div class="row gap-8 mt-2">
              <button type="button" @click="copyText(webhookEndpoint, 'Webhook 地址')"><Copy />复制地址</button>
              <button type="button" @click="copyShortcutTemplate"><Copy />复制快捷指令模板</button>
              <button type="button" @click="copyWebhookCurl"><Copy />复制 curl</button>
            </div>
          </div>

          <div class="row end gap-10 end-block">
            <button v-if="tokenStatus.enabled" type="button" class="btn-danger" :disabled="busy" @click="revokeQuickToken">
              <Trash2 />吊销令牌
            </button>
            <button type="button" class="primary" :disabled="busy" @click="generateQuickToken">
              <RefreshCw />{{ tokenStatus.enabled ? '轮换生成新令牌' : '生成快捷下载令牌' }}
            </button>
          </div>
        </section>

        <form class="panel stack" @submit.prevent="logout(false)">
          <div class="panel-head">
            <h2 class="heading-with-icon"><LockKeyhole />管理员密码与登录会话</h2>
          </div>
          <template v-if="initialDesktopLock">
            <div class="notice ok">
              当前处于桌面免密自动登录模式。设置自定义密码后将启用启动密码锁，下次启动 TelePull 时需输入该密码。
            </div>
          </template>
          <template v-else>
            <label>当前密码<input v-model="current" autocomplete="current-password" type="password" required></label>
          </template>
          <label>新密码<input v-model="password" autocomplete="new-password" type="password" required></label>
          <label>确认新密码<input v-model="confirmPassword" autocomplete="new-password" type="password" required></label>
          <small>修改密码后所有设备将退出并需重新登录。</small>
          <div class="row split end-block">
            <button class="btn-danger" type="button" :disabled="busy" @click="logout(true)">退出全部设备</button>
            <button class="primary" :disabled="busy">{{ initialDesktopLock ? '设置密码并启用启动密码锁' : '修改密码' }}</button>
          </div>
        </form>
      </div>

      <details class="disclosure-panel" :open="originsCount > 0">
        <summary>
          <span class="heading-with-icon"><ShieldCheck />{{ cspHeading }}</span>
          <span class="summary-meta">
            <span>{{ originsCount > 0 ? `已配置 ${originsCount} 个来源` : '默认仅允许同源内嵌' }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <form class="stack" @submit.prevent="save">
          <label v-if="isFnos">可信来源（每行一个完整来源，包含协议和非默认端口）
            <textarea v-model="origins" rows="4" placeholder="https://nas.example.com:5667" />
          </label>
          <label v-else>可信来源（每行一个完整来源，包含协议和端口；用于允许反向代理等来源内嵌管理台）
            <textarea v-model="origins" rows="4" placeholder="https://telepull.example.com" />
          </label>
          <div class="row split">
            <small v-if="originsDirty" class="warning">有未保存的可信来源修改</small>
            <small v-else>留空仅允许同源内嵌访问。</small>
            <button class="primary" :disabled="busy || !values">保存可信来源</button>
          </div>
        </form>
      </details>
      <details v-if="isDesktop" class="disclosure-panel">
        <summary>
          <span class="heading-with-icon"><Monitor />桌面窗口与托盘</span>
          <span class="summary-meta">
            <span>{{ trayAvailable ? (desktopCloseAction === 'hide' ? '关闭最小化到托盘' : '关闭直接退出') : '关闭即安全退出' }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="stack">
          <div v-if="trayAvailable" class="choice-grid">
            <label
              v-for="opt in closeActionOptions"
              :key="opt.value"
              class="choice-card"
              :class="{ chosen: desktopCloseAction === opt.value }"
            >
              <input
                type="radio"
                name="desktop-close-action"
                :checked="desktopCloseAction === opt.value"
                :disabled="desktopBusy"
                @change="setCloseAction(opt.value)"
              >
              <div>
                <strong>{{ opt.label }}</strong>
                <small>{{ opt.desc }}</small>
              </div>
            </label>
          </div>
          <small v-else>当前系统平台关闭主窗口时将安全停止后台任务并退出 TelePull。</small>
          <small v-if="trayAvailable">更改立即生效并保存，无需手动保存。</small>
        </div>
      </details>
      <ConfigBackupPanel />
    </div>

    <!-- 4. 运行日志 -->
    <Logs v-else embedded />
  </div>
</template>

<style scoped>
.vip-crown {
  width: 14px;
  height: 14px;
  color: var(--amber);
}
</style>
