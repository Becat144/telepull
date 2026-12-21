<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, ref } from 'vue'
import {
  Bell, Copy, Crown, Filter, FolderSearch, FolderSync, Globe,
  HardDrive, KeyRound, Link2, LockKeyhole, RefreshCw, ShieldCheck, SlidersHorizontal, Trash2,
} from 'lucide-vue-next'
import { api, appUrl, notify, post, refresh, run, signOut, transportSecure } from './api'
import { defaultRoutingConfig, type QuickTokenStatus, type ReorgSummary, type Settings } from './models'
import Directory from './Directory.vue'
import Layout from './Layout.vue'
import Rules from './Rules.vue'
import RoutingRules from './RoutingRules.vue'
import Account from './Account.vue'
import ProxyForm from './Proxy.vue'
import Notifications from './Notifications.vue'
import FileIndex from './FileIndex.vue'

const tabs = [
  { name: '下载与归档', icon: HardDrive },
  { name: '网络与代理', icon: Globe },
  { name: 'Telegram 账号', icon: KeyRound },
  { name: '通知与联动', icon: Bell },
  { name: '文件索引', icon: FolderSearch },
  { name: '管理安全', icon: ShieldCheck },
]
const tab = ref(0)
const values = ref<Settings>()
const origins = ref('')
const current = ref('')
const password = ref('')
const confirmPassword = ref('')
const busy = ref(false)
const reorgPreview = ref<ReorgSummary>()
const reorgModal = ref<HTMLDialogElement>()
const tokenStatus = ref<QuickTokenStatus>({ enabled: false, hint: '' })
const freshSecret = ref('')

const webhookEndpoint = computed(() => location.origin + appUrl('api/quick-download/webhook'))

onMounted(() => run(async () => {
  values.value = await api<Settings>('settings')
  if (!values.value.categories) values.value.categories = { enabled: false, fallback_mode: 'uncategorized', uncategorized: '未分类', rules: [] }
  if (!values.value.routing) values.value.routing = defaultRoutingConfig(true)
  if (!values.value.routing.saved_context_tag) {
    values.value.routing.saved_context_tag = { enabled: false, ttl_minutes: 10, reset_tags: ['结束', '重置', 'clear'] }
  }
  origins.value = (values.value.frame_ancestors || []).join('\n')
  tokenStatus.value = await api<QuickTokenStatus>('quick-download/token')
}))

function fillPreset(limit: number, threads: number) {
  if (!values.value) return
  values.value.limit = limit
  values.value.threads = threads
  notify(`已填入 ${limit} 并发 × ${threads} 线程，点击下方保存生效`)
}

async function save() {
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    const body = tab.value === 5
      ? { frame_ancestors: origins.value.split('\n').map(s => s.trim()).filter(Boolean) }
      : { ...values.value, frame_ancestors: undefined }
    const updated = await api<Settings>('settings', 'PUT', body)
    if (tab.value !== 5) values.value = updated
    await refresh()
  }, '设置已保存')
  busy.value = false
}

async function previewGlobalReorg() {
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    const updated = await api<Settings>('settings', 'PUT', { ...values.value, frame_ancestors: undefined })
    values.value = updated
    reorgPreview.value = await post<ReorgSummary>('archive/reorg', { dry_run: true, source_id: 0 })
    reorgModal.value?.showModal()
  })
  busy.value = false
}

async function confirmGlobalReorg() {
  reorgModal.value?.close()
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<ReorgSummary>('archive/reorg', { dry_run: false, source_id: 0 })
    await refresh()
    notify(`全局归档整理完成：移动 ${res.renamed} 项，刷新 NFO ${res.refreshed} 项，跳过 ${res.skipped} 项`)
  })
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

async function logout(all: boolean) {
  if (busy.value || (all && !await ask('确定让所有设备退出管理台，包括此设备？'))) return
  busy.value = true
  await run(async () => {
    if (!all && password.value !== confirmPassword.value) throw new Error('两次新密码输入不一致')
    if (all) await post('auth/logout-all')
    else await post('auth/password', { old_password: current.value, new_password: password.value })
    signOut()
  }, all ? '已退出全部设备' : '密码已修改，请重新登录')
  busy.value = false
}
</script>
<template>
  <div class="stack">
    <div v-if="!transportSecure" class="notice warn">当前使用 HTTP，管理员密码、代理地址和验证码会明文传输，建议通过 HTTPS 访问。</div>

    <div class="row" style="overflow-x:auto">
      <nav class="tabs" aria-label="系统设置分组">
        <button v-for="(item, i) in tabs" :key="item.name" type="button" :class="{ chosen: tab === i }" :aria-pressed="tab === i" @click="tab = i">
          <component :is="item.icon" /><span>{{ item.name }}</span>
        </button>
      </nav>
    </div>

    <form v-if="tab === 0 && values" class="settings-grid" @submit.prevent="save">
      <section class="panel stack">
        <div class="row split" style="flex-wrap:wrap;gap:8px">
          <h2 class="heading-with-icon"><SlidersHorizontal />下载并发与自愈策略</h2>
          <div class="row" style="gap:6px">
            <button type="button" class="plain" @click="fillPreset(2, 4)">稳健 2×4</button>
            <button type="button" class="plain" @click="fillPreset(2, 8)">均衡 2×8</button>
            <button type="button" class="plain chosen" @click="fillPreset(4, 12)"><Crown style="width:13px;height:13px" />会员 4×12</button>
          </div>
        </div>
        <div class="grid2">
          <label>同时下载文件数<input v-model.number="values.limit" min="1" max="32" type="number" required></label>
          <label>单文件下载线程数<input v-model.number="values.threads" min="1" max="64" type="number" required></label>
        </div>
        <div class="grid2">
          <label>大文件独立成批阈值 (MB)<input v-model.number="values.large_file_mb" min="0" max="102400" type="number" required></label>
          <label>卡死自动重连超时 (秒，0 关闭)<input v-model.number="values.stall_timeout_sec" min="0" max="3600" type="number" required></label>
        </div>
        <label>磁盘安全预留空间 (MB)<input v-model.number="values.min_free_mb" type="number" min="0" required></label>
        <Directory v-model="values.default_target" optional />
        <Layout v-model:layout="values.media_mode" v-model:template="values.naming_template" />
        <label>FFmpeg 路径<input v-model.trim="values.ffmpeg_path" placeholder="留空自动查找系统 FFmpeg"></label>
        <small>大文件达到阈值后将独立成批，避免暂停单个任务波及其他视频；目录与布局默认用于新订阅与单链接下载。</small>
      </section>

      <section class="panel stack">
        <h2 class="heading-with-icon"><Filter />全局基础过滤规则</h2>
        <Rules v-model="values.rule" />
        <div class="row end" style="margin-top:auto">
          <button class="primary" :disabled="busy">保存下载与归档设置</button>
        </div>
      </section>

      <RoutingRules v-model="values.routing" global :busy="busy" @reorg="previewGlobalReorg" />
    </form>

    <ProxyForm v-if="tab === 1" />

    <section v-if="tab === 2" class="panel stack">
      <h2 class="heading-with-icon"><KeyRound />Telegram 账号与加速通道</h2>
      <Account />
    </section>

    <Notifications v-if="tab === 3" />

    <FileIndex v-if="tab === 4" />

    <div v-if="tab === 5" class="settings-grid">
      <form class="panel stack" @submit.prevent="logout(false)">
        <h2 class="heading-with-icon"><LockKeyhole />修改管理员密码</h2>
        <label>当前密码<input v-model="current" autocomplete="current-password" type="password" required></label>
        <label>新密码<input v-model="password" autocomplete="new-password" type="password" required></label>
        <label>确认新密码<input v-model="confirmPassword" autocomplete="new-password" type="password" required></label>
        <small>修改后所有设备需要重新登录。</small>
        <div class="row split">
          <button class="btn-danger danger" type="button" :disabled="busy" @click="logout(true)">退出全部设备</button>
          <button class="primary" :disabled="busy">修改密码</button>
        </div>
      </form>

      <form class="panel stack" @submit.prevent="save">
        <h2 class="heading-with-icon"><ShieldCheck />飞牛内嵌访问</h2>
        <label>可信来源<textarea v-model="origins" rows="4" placeholder="https://nas.example.com"></textarea></label>
        <small>每行填写一个完整来源，包含协议和非默认端口。留空仅允许同源内嵌。</small>
        <div class="row end">
          <button class="primary" :disabled="busy || !values">保存可信来源</button>
        </div>
      </form>

      <section class="panel stack span2">
        <div class="row split" style="flex-wrap:wrap;gap:8px">
          <div>
            <h2 class="heading-with-icon"><Link2 />单链接随手下 · 外部快捷 API 令牌</h2>
            <small>供 iOS 快捷指令、Android HTTP Shortcuts 或浏览器脚本直接向飞牛推送 Telegram 链接（仅拥有限定入队权限，无法读取或修改系统设置）。</small>
          </div>
          <span class="pill" :class="tokenStatus.enabled ? 'completed' : ''">
            {{ tokenStatus.enabled ? '已启用 · ' + tokenStatus.hint : '未启用' }}
          </span>
        </div>

        <div v-if="freshSecret" class="notice ok stack tight">
          <div class="row split">
            <strong>请立即复制此令牌（关闭页面后将不再显示明文）：</strong>
            <button type="button" class="primary" @click="copyText(freshSecret, 'API 令牌')"><Copy />复制令牌</button>
          </div>
          <code class="mono">{{ freshSecret }}</code>
        </div>

        <div class="inset stack tight">
          <small>Webhook 接口地址：<code>POST {{ webhookEndpoint }}</code></small>
          <small>请求头：<code>Authorization: Bearer &lt;您的令牌&gt;</code> · JSON 正文：<code>{"links":"https://t.me/channel/123"}</code></small>
        </div>

        <div class="row end" style="gap:10px">
          <button v-if="tokenStatus.enabled" type="button" class="btn-danger danger" :disabled="busy" @click="revokeQuickToken">
            <Trash2 />吊销令牌
          </button>
          <button type="button" class="primary" :disabled="busy" @click="generateQuickToken">
            <RefreshCw />{{ tokenStatus.enabled ? '轮换生成新令牌' : '生成快捷下载令牌' }}
          </button>
        </div>
      </section>
    </div>

    <dialog ref="reorgModal" class="two-factor" aria-label="全局归档整理预览" @cancel.prevent="reorgModal?.close()">
      <div v-if="reorgPreview" class="stack">
        <h2 class="heading-with-icon"><FolderSync />全局已下载文件整理预览</h2>
        <p>
          按最新全局与订阅 #标签 路由规则，预计移动重命名 <strong>{{ reorgPreview.renamed }}</strong> 个视频，跳过 {{ reorgPreview.skipped }} 项（全程本地移动与刷新 NFO，不重复下载）。
        </p>
        <div v-if="reorgPreview.notes?.length" class="inset stack tight" style="max-height:220px;overflow:auto">
          <code v-for="(line, idx) in reorgPreview.notes" :key="idx" class="path-line">{{ line }}</code>
        </div>
        <div class="row end">
          <button type="button" @click="reorgModal?.close()">关闭</button>
          <button class="primary" type="button" :disabled="busy" @click="confirmGlobalReorg">确认执行整理</button>
        </div>
      </div>
    </dialog>
  </div>
</template>
