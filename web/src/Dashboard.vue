<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { vTabMotion } from './tabMotion'
import { useRoute, useRouter } from 'vue-router'
import {
  Activity, SquarePlus, ArrowUpRight, BarChart3, ChevronDown, ChevronRight, Cloud, CloudDownload,
  Download, HardDrive, History, Link2, MoreHorizontal, Pause, Play, Radio, RotateCw,
  Server, TriangleAlert, X,
} from 'lucide-vue-next'
import {
  api, bytes, bytesFixed, dashboard as d, duration, errorText, live, notify, onPush, percent, post,
  primaryNasVolume, query, rate, rateParts, refresh, repeat, run, samples, speed, when,
} from './api'
import type { AssetCardView, Task } from './models'
import { taskStorage, videoName } from './videoStorage'
import { scene } from './scene'
import TaskCover from './TaskCover.vue'
import StatsPanel from './StatsPanel.vue'
import HealthMetricsPanel from './HealthMetricsPanel.vue'
import AssetDetailDrawer from './AssetDetailDrawer.vue'

const emit = defineEmits<{ connect: []; quick: [payload?: { links?: string; tab?: 'link' | 'import'; autoParse?: boolean }] }>()
const route = useRoute()
const router = useRouter()

const themeTick = ref(0)
const isDark = computed(() => {
  void themeTick.value
  return document.documentElement.dataset.theme === 'dark'
})
const isNarrow = ref(typeof window !== 'undefined' && window.innerWidth < 661)
function onResize() {
  isNarrow.value = window.innerWidth < 661
}
onMounted(() => window.addEventListener('resize', onResize, { passive: true }))
onUnmounted(() => window.removeEventListener('resize', onResize))
let themeObserver: MutationObserver | undefined
onMounted(() => {
  themeObserver = new MutationObserver(() => { themeTick.value++ })
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
})
onUnmounted(() => themeObserver?.disconnect())

type DriveQuota = { id: string; email: string; used: number; total: number | null; failed: boolean }
const quotas = ref<DriveQuota[]>([])
const quotaError = ref(false)
const quotaRequest = new AbortController()
async function loadQuotas() {
  if (document.hidden) return
  try {
    quotas.value = await api<DriveQuota[]>('drive/quotas', 'GET', undefined, quotaRequest.signal)
    quotaError.value = false
  } catch (err) {
    if ((err as Error)?.name === 'AbortError') return
    quotaError.value = true
  }
}
onMounted(loadQuotas)
onUnmounted(() => quotaRequest.abort())
repeat(loadQuotas, 60000)

const volumes = computed(() => d.value?.storage?.filter(v => !v.cloud) || d.value?.volumes?.map(v => ({ ...v, state: '' })) || [])

function quotaPercent(used: number, total: number) {
  if (used > 0 && used < total / 100) return '<1%'
  return Math.floor(100 * used / total) + '%'
}

// ---------- Hero 快速下载 ----------
const draftLink = ref('')
function openQuickWith(text = '', autoParse = false, tab: 'link' | 'import' = 'link') {
  emit('quick', { links: text, tab, autoParse })
}
function submitHeroLink() {
  const value = draftLink.value.trim()
  openQuickWith(value, Boolean(value), 'link')
  if (value) draftLink.value = ''
}
function onHeroPaste(e: ClipboardEvent) {
  const pasted = e.clipboardData?.getData('text/plain')?.trim() || ''
  if (pasted && /\r|\n/.test(pasted)) {
    e.preventDefault()
    draftLink.value = ''
    openQuickWith(pasted, false, 'link')
  }
}

// ---------- 左侧任务预览 ----------
type DashTab = 'downloading' | 'pending' | 'paused' | 'failed'
const filtersVisible = ref(false)
const activeTab = ref<DashTab>('downloading')
const tabRows = ref<Task[]>([])
const tasksLoading = ref(true)
const tasksError = ref('')
let taskSeq = 0

const dashTabs: { key: DashTab; label: string }[] = [
  { key: 'downloading', label: '下载中' },
  { key: 'pending', label: '等待中' },
  { key: 'paused', label: '已暂停' },
  { key: 'failed', label: '失败' },
]

function tabCount(key: DashTab) {
  const c = d.value?.counts || {}
  if (key === 'downloading') return (c.downloading || 0) + (c.moving || 0)
  return c[key] || 0
}
function navigateTabs(event: KeyboardEvent) {
  const index = dashTabs.findIndex(tab => tab.key === activeTab.value)
  const last = dashTabs.length - 1
  const next = { ArrowLeft: index ? index - 1 : last, ArrowRight: index === last ? 0 : index + 1, Home: 0, End: last }
  if (!Object.hasOwn(next, event.key)) return
  event.preventDefault()
  activeTab.value = dashTabs[next[event.key as keyof typeof next]].key
  document.getElementById('task-tab-' + activeTab.value)?.focus()
}

const activeTabLabel = computed(() => dashTabs.find(t => t.key === activeTab.value)?.label || '')

async function loadTabTasks() {
  const seq = ++taskSeq
  try {
    const res = await api<{ items: Task[]; total: number }>(
      'tasks' + query({ scope: 'active', status: activeTab.value, page: 1, page_size: 5 }),
    )
    if (seq !== taskSeq) return
    tasksError.value = ''
    tabRows.value = res.items || []
  } catch (e) {
    if (seq !== taskSeq) return
    if (tabRows.value.length) notify(errorText(e), true)
    else tasksError.value = errorText(e)
  } finally {
    if (seq === taskSeq) tasksLoading.value = false
  }
}

onMounted(loadTabTasks)
watch(activeTab, () => {
  tasksError.value = ''
  tasksLoading.value = true
  tabRows.value = []
  void loadTabTasks()
})
repeat(() => { if (!document.hidden) void loadTabTasks() }, 6000)

let pushTimer: number | undefined
onPush(({ type }) => {
  if (type === 'task_status') {
    window.clearTimeout(pushTimer)
    pushTimer = window.setTimeout(() => void loadTabTasks(), 250)
  }
})
onUnmounted(() => window.clearTimeout(pushTimer))

// 合并实时 WebSocket 进度与速度
const mergedTasks = computed<Task[]>(() =>
  tabRows.value.slice(0, isNarrow.value ? 1 : 2).map(t => {
    const p = live.value.get(t.id)
    return p ? { ...t, ...p, status: t.status } : t
  }),
)
function taskPct(t: Task) {
  return percent(t.downloaded_bytes || 0, t.file_size || 0)
}
function taskBarColor(t: Task) {
  if (activeTab.value === 'failed' || t.status === 'failed') return 'var(--red)'
  if (t.status === 'downloading' || t.status === 'moving') return 'var(--solid)'
  return 'var(--muted)'
}
function sourceTitle(t: Task) {
  return d.value?.source_titles?.[String(t.source_id)]
    || d.value?.sources?.find(s => s.id === t.source_id)?.title
    || (t.source_id ? t.peer_key || '频道源' : '链接下载')
}
function taskMetaStatus(t: Task) {
  if (t.status === 'failed') return t.error_msg || t.error_code || '下载失败'
  if (t.status === 'paused') return t.pause_reason === 'user' ? '手动暂停' : '已暂停'
  if (t.status === 'pending') return '排队等待'
  return ''
}

const controlBusy = ref<Set<number>>(new Set())
async function taskAction(t: Task, action: 'pause' | 'resume' | 'retry') {
  if (controlBusy.value.has(t.id)) return
  const next = new Set(controlBusy.value)
  next.add(t.id)
  controlBusy.value = next
  await run(async () => {
    await post(`tasks/${t.id}/${action}`)
    await Promise.all([refresh(), loadTabTasks()])
  }, action === 'pause' ? '任务已暂停' : action === 'resume' ? '已继续下载' : '正在重试任务')
  const rest = new Set(controlBusy.value)
  rest.delete(t.id)
  controlBusy.value = rest
}

// 全局暂停/继续
const globalBusy = ref(false)
async function toggleGlobalPause() {
  if (globalBusy.value || !d.value) return
  globalBusy.value = true
  await run(async () => {
    await post(d.value!.download_paused ? 'downloader/resume' : 'downloader/pause', d.value!.download_paused ? {} : { mode: 'graceful' })
    await refresh()
  }, d.value.download_paused ? '已恢复下载队列' : '已暂停下载队列')
  globalBusy.value = false
}

// ---------- 右侧传输概览与速度曲线 ----------
const speedParts = computed(() => rateParts(speed.value))
const freeSpace = computed(() => {
  const volume = primaryNasVolume.value
  return volume?.total && !volume.state ? bytes(volume.free).split(' ') : ['—']
})
const chartScale = computed(() => {
  const max = Math.max(speed.value, ...samples.value)
  const unit = max >= 1024 ** 3 ? 1024 ** 3 : max > 0 && max < 1024 ** 2 ? 1024 : 1024 ** 2
  const step = 2 ** Math.ceil(Math.log2(Math.max(max / unit, 1) / 4))
  return { limit: step * unit * 4, step, label: unit === 1024 ? 'KB/s' : unit === 1024 ** 3 ? 'GB/s' : 'MB/s' }
})
const coords = computed(() => {
  const list = samples.value.length ? samples.value : [speed.value]
  const n = Math.max(60, list.length)
  return list.map((val, i) => ({
    x: 4 + ((n - list.length + i) * 292) / 59,
    y: 90 - (val * 86) / chartScale.value.limit,
  }))
})
// Catmull-Rom 平滑曲线转三次贝塞尔，视觉更接近预览原型的柔和曲线
const linePath = computed(() => {
  const pts = coords.value
  if (pts.length < 2) return ''
  let dAttr = `M${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`
  for (let i = 0; i < pts.length - 1; i++) {
    const p0 = pts[Math.max(0, i - 1)]
    const p1 = pts[i]
    const p2 = pts[i + 1]
    const p3 = pts[Math.min(pts.length - 1, i + 2)]
    const c1x = p1.x + (p2.x - p0.x) / 6
    const c1y = p1.y + (p2.y - p0.y) / 6
    const c2x = p2.x - (p3.x - p1.x) / 6
    const c2y = p2.y - (p3.y - p1.y) / 6
    dAttr += `C${c1x.toFixed(1)} ${c1y.toFixed(1)} ${c2x.toFixed(1)} ${c2y.toFixed(1)} ${p2.x.toFixed(1)} ${p2.y.toFixed(1)}`
  }
  return dAttr
})
const areaPath = computed(() => (linePath.value ? `${linePath.value} L296 90 L${coords.value[0].x} 90 Z` : ''))
const lastPoint = computed(() => coords.value[coords.value.length - 1])
const hasRateData = computed(() => Math.max(0, ...samples.value) > 0 || speed.value > 0)

const todayBytesInfo = computed(() => {
  const stats = d.value?.telegram.stats
  const today = stats?.today_bytes || 0
  const total = stats?.total_bytes || 0
  const useTotal = today <= 0 && total > 0
  return { label: useTotal ? '累计传输' : '今日下载', parts: bytesFixed(useTotal ? total : today).split(' ') }
})

// ---------- 健康状态弹窗 ----------
const componentLinks = [
  { key: 'engine' as const, label: '下载引擎', to: '/settings/logs' },
  { key: 'proxy' as const, label: '网络代理', to: '/connect/proxy' },
  { key: 'telegram' as const, label: 'Telegram', to: '/connect/account' },
  { key: 'storage' as const, label: '存储卷', to: '/storage' },
  { key: 'queue' as const, label: '下载队列', to: '/tasks' },
]
const allHealthy = computed(() => {
  const comps = d.value?.components
  if (!comps) return Boolean(d.value?.telegram.online && d.value?.engine_ready)
  return Object.values(comps).every(c => c.status === 'ok') && Boolean(d.value?.telegram.online)
})
const degradedCount = computed(() => {
  const comps = d.value?.components
  if (!comps) return d.value?.telegram.online ? 0 : 1
  return Object.values(comps).filter(c => c.status !== 'ok').length + (d.value?.telegram.online ? 0 : 1)
})
const healthSummaryText = computed(() => (allHealthy.value ? '运行正常' : `${degradedCount.value} 项待关注`))

const healthDialog = ref<HTMLDialogElement>()
function openHealthDialog() {
  if (healthDialog.value && !healthDialog.value.open) healthDialog.value.showModal()
}
function closeHealthDialog() {
  if (healthDialog.value?.open) healthDialog.value.close()
}
function compStatusLabel(status?: string) {
  return status === 'ok' ? '正常' : status === 'down' ? '异常' : status === 'degraded' ? '降级' : '未知'
}
function compStatusClass(status?: string) {
  return status === 'ok' ? 'completed' : status === 'down' ? 'failed' : 'warn'
}

onMounted(() => {
  if (route.query.health) {
    openHealthDialog()
    const rest = { ...route.query }
    delete rest.health
    void router.replace({ path: route.path, query: rest })
  }
})

// ---------- 最近入库 ----------
const openAssetId = ref<number>()
const openAssetInitial = ref<Partial<AssetCardView>>()

async function openRecentAsset(t: Task) {
  try {
    const res = await api<{ items?: AssetCardView[] }>('assets?page=1&page_size=30&q=' + encodeURIComponent(t.file_name || ''))
    const hit = (res.items || []).find(a => a.task_id === t.id || (a.file_name === t.file_name && a.final_path === t.final_path))
    if (hit) {
      openAssetInitial.value = hit
      openAssetId.value = hit.id
      return
    }
    const byTask = await api<{ items?: AssetCardView[] }>('assets?task_id=' + t.id + '&page=1&page_size=1')
    const hit2 = byTask.items?.[0]
    if (hit2) {
      openAssetInitial.value = hit2
      openAssetId.value = hit2.id
      return
    }
  } catch (e) {
    notify(errorText(e), true)
    return
  }
  notify('该任务尚未建立媒体库资产索引，可在「媒体库」中检索', true)
}

const recentItems = computed(() => (d.value?.recent || []).slice(0, isNarrow.value ? 2 : 4))

// ---------- 可折叠遥测面板 ----------
const showTelemetry = ref(false)
const telemetryRef = ref<HTMLElement>()
function toggleTelemetry(force?: boolean) {
  showTelemetry.value = typeof force === 'boolean' ? force : !showTelemetry.value
  if (showTelemetry.value) {
    setTimeout(() => telemetryRef.value?.scrollIntoView({ behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth', block: 'start' }), 60)
  }
}
</script>

<template>
  <div v-if="d" class="dashboard-page page-view telepull-workspace">
    <!-- 1. Hero 快速下载横幅 -->
    <section class="hero-banner">
      <img class="hero-art" :src="scene(0, isDark)" alt="">
      <div class="hero-body">
        <div class="hero-title-row">
          <h1>快速下载</h1>
          <button v-if="!d.telegram.online" type="button" class="hero-offline-pill" @click="$emit('connect')">
            <TriangleAlert />未登录 Telegram · 点击配置向导
          </button>

        </div>

        <form class="hero-entry" @submit.prevent="submitHeroLink">
          <Link2 class="hero-entry-icon" aria-hidden="true" />
          <input
            v-model="draftLink"
            aria-label="Telegram 消息链接"
            autocomplete="off"
            placeholder="粘贴 Telegram 链接"
            enterkeyhint="go"
            @paste="onHeroPaste"
          >
          <button type="submit" class="primary hero-submit" :class="{ ready: draftLink.trim() }">解析下载</button>
        </form>

        <div class="hero-quick">
          <button type="button" @click="router.push('/sources?action=add')"><SquarePlus />添加订阅</button>
          <i aria-hidden="true" />
          <button type="button" @click="openQuickWith('', false, 'import')"><Download />批量导入</button>
          <i aria-hidden="true" />
          <button type="button" @click="router.push('/sources/scans')"><History />历史扫描</button>

        </div>
      </div>
    </section>

    <nav class="metrics" aria-label="下载与存储概况">
      <RouterLink to="/tasks">
        <span>下载速度</span>
        <strong>{{ speedParts[0] }} <small>{{ speedParts[1] }}</small></strong>
      </RouterLink>
      <RouterLink to="/tasks?status=downloading">
        <span>传输中</span>
        <strong>{{ tabCount('downloading') }} <small>项</small></strong>
      </RouterLink>
      <RouterLink to="/tasks/library">
        <span>今日入库</span>
        <strong>{{ d.telegram.stats?.today_files ?? '—' }} <small>个</small></strong>
      </RouterLink>
      <RouterLink to="/storage" :class="{ low: primaryNasVolume?.warning }" :title="primaryNasVolume?.path">
        <span>剩余空间</span>
        <strong>{{ freeSpace[0] }} <small>{{ freeSpace[1] }}</small></strong>
      </RouterLink>
    </nav>

    <!-- 2. 左任务 / 右传输概览分栏 -->
    <div class="ws-split">
      <section class="ws-queue">
        <div class="ws-head">
          <h2><button type="button" class="status-picker" :aria-expanded="filtersVisible" aria-controls="task-filters" @click="filtersVisible = !filtersVisible">
            {{ activeTab === 'downloading' ? '正在下载' : activeTabLabel }}<ChevronDown />
          </button></h2>
          <div class="ws-head-actions">
            <button
              v-if="d.download_paused || filtersVisible"
              type="button"
              class="ws-mini-btn"
              :aria-label="d.download_paused ? '继续队列' : '暂停队列'"
              :class="{ primary: d.download_paused }"
              :disabled="globalBusy"
              @click="toggleGlobalPause"
            >
              <Play v-if="d.download_paused" /><Pause v-else />
              <span>{{ d.download_paused ? '继续队列' : '暂停队列' }}</span>
            </button>
            <RouterLink to="/tasks" class="link ws-more-link">{{ isNarrow ? '全部' : '查看全部' }}<ChevronRight /></RouterLink>
          </div>
        </div>

        <div v-if="filtersVisible" id="task-filters" v-tab-motion="activeTab" class="ws-tabs" role="tablist" aria-label="任务状态筛选" @keydown="navigateTabs">
          <button
            v-for="tab in dashTabs"
            :key="tab.key"
            type="button"
            role="tab"
            :id="'task-tab-' + tab.key"
            aria-controls="task-panel"
            :tabindex="activeTab === tab.key ? 0 : -1"
            :aria-selected="activeTab === tab.key"
            :class="{ chosen: activeTab === tab.key }"
            @click="activeTab = tab.key"
          >
            {{ tab.label }}
            <i v-if="activeTab === tab.key" class="tab-line" aria-hidden="true" />
            <span :class="{ danger: tab.key === 'failed' && tabCount('failed') > 0 }">{{ tabCount(tab.key) }}</span>
          </button>
        </div>

        <div id="task-panel" class="ws-task-list" :role="filtersVisible ? 'tabpanel' : 'region'" :aria-label="activeTabLabel" :aria-busy="tasksLoading">
          <article v-for="t in mergedTasks" :key="t.id" class="ws-task">
            <button
              type="button"
              class="ws-task-cover-btn"
              :aria-label="'查看 ' + videoName(t)"
              @click="t.status === 'completed' ? openRecentAsset(t) : router.push('/tasks?status=' + activeTab)"
            >
              <TaskCover :task-id="t.id" :status="t.status" :final-path="t.final_path" :is-direct="taskStorage(t).direct" :duration-sec="t.duration_sec" :title="videoName(t)" />
            </button>

            <div class="ws-task-main grow">
              <div class="ws-task-title-row">
                <strong class="clip" :title="videoName(t)">{{ videoName(t) }}</strong>

              </div>
              <div
                class="ws-progress"
                role="progressbar"
                aria-label="下载进度"
                :aria-valuenow="taskPct(t)"
                aria-valuemin="0"
                aria-valuemax="100"
              >
                <i :style="{ transform: 'scaleX(' + taskPct(t) / 100 + ')', background: taskBarColor(t) }" />
              </div>
              <div class="ws-task-meta">
                <b v-if="activeTab === 'downloading'" class="blue">{{ taskPct(t) }}%</b>
                <span v-else-if="activeTab === 'failed'" class="danger clip" :title="taskMetaStatus(t)">{{ taskMetaStatus(t) }}</span>
                <span v-else>{{ taskMetaStatus(t) }}</span>

                <span class="ws-speed" :title="[sourceTitle(t), bytes(t.file_size), t.eta_sec ? '剩余 ' + duration(t.eta_sec) : ''].filter(Boolean).join(' · ')">
                  <template v-if="t.status === 'moving'">转存中</template>
                  <template v-else-if="activeTab === 'downloading'">{{ rate(t.speed_bps || 0) }}</template>
                  <template v-else-if="activeTab === 'failed'">点击重试</template>
                </span>
              </div>
            </div>

            <div class="ws-task-actions">
              <button
                v-if="t.status === 'downloading'"
                type="button"
                class="ws-ctrl"
                aria-label="暂停任务"
                title="暂停"
                :disabled="controlBusy.has(t.id)"
                @click="taskAction(t, 'pause')"
              ><Pause /></button>
              <button
                v-else-if="t.status === 'paused' || t.status === 'pending'"
                type="button"
                class="ws-ctrl"
                aria-label="继续下载"
                title="继续下载"
                :disabled="controlBusy.has(t.id)"
                @click="taskAction(t, 'resume')"
              ><Play /></button>
              <button
                v-else-if="t.status === 'failed'"
                type="button"
                class="ws-ctrl"
                aria-label="重试任务"
                title="重试"
                :disabled="controlBusy.has(t.id)"
                @click="taskAction(t, 'retry')"
              ><RotateCw /></button>
              <RouterLink v-else to="/tasks" class="ws-ctrl ws-more-btn" aria-label="更多任务操作" title="更多操作">
                <MoreHorizontal />
              </RouterLink>
            </div>
          </article>

          <div v-if="!mergedTasks.length" class="ws-empty" role="status">
            <CloudDownload v-if="!tasksLoading" aria-hidden="true" />
            <div v-if="tasksLoading" class="skeleton task-loading" aria-label="正在读取任务" />
            <template v-else-if="tasksError">
              <span>{{ tasksError }}</span>
              <button type="button" class="plain link" @click="tasksLoading = true; loadTabTasks()"><RotateCw />重试</button>
            </template>
            <template v-else>
              <span>暂无{{ activeTabLabel }}的任务</span>
              <button type="button" class="plain link" @click="openQuickWith()"><Link2 />新建链接下载</button>
            </template>
          </div>
        </div>

      </section>

      <section class="ws-summary">
        <div class="ws-head">
          <h2>实时传输</h2>
          <button type="button" class="ws-health-btn" :class="{ warn: !allHealthy }" @click="openHealthDialog">
            <i class="live-dot" :class="{ online: allHealthy }" aria-hidden="true" />{{ healthSummaryText }}
          </button>
        </div>

        <div class="ws-summary-body">
          <div class="ws-chartbox">
            <div class="chart-labels" aria-hidden="true">
              <span v-for="v in [4,3,2,1,0]" :key="v">{{ v * chartScale.step }} {{ chartScale.label }}</span>
            </div>
            <svg class="ws-chart" viewBox="0 0 300 94" preserveAspectRatio="none" role="img" :aria-label="'最近一分钟下载速度曲线，当前 ' + rate(speed)">
              <defs>
                <linearGradient id="ws-speed-fill" x1="0" y1="0" x2="0" y2="1">
                  <stop stop-color="#408bff" stop-opacity=".33" />
                  <stop offset="1" stop-color="#408bff" stop-opacity=".015" />
                </linearGradient>
              </defs>
              <path d="M4 4H296M4 25.5H296M4 47H296M4 68.5H296M4 90H296M4 4V90M62.4 4V90M120.8 4V90M179.2 4V90M237.6 4V90M296 4V90" stroke="var(--edge)" stroke-width="1" vector-effect="non-scaling-stroke" fill="none" />
              <path v-if="!hasRateData" d="M4 90H296" stroke="var(--blue)" opacity=".45" stroke-width="2" />
              <circle v-if="hasRateData && !linePath && lastPoint" :cx="lastPoint.x" :cy="lastPoint.y" r="3" fill="var(--blue)" />
              <template v-if="hasRateData && linePath">
                <path :d="areaPath" fill="url(#ws-speed-fill)" />
                <path :d="linePath" stroke="#327efa" stroke-width="2.4" stroke-linejoin="round" stroke-linecap="round" fill="none" vector-effect="non-scaling-stroke" />
                <circle v-if="lastPoint" :cx="lastPoint.x" :cy="lastPoint.y" r="4" fill="#327efa" stroke="white" stroke-width="1.5" />
              </template>
            </svg>
          </div>
          <button class="ws-total" type="button" :aria-expanded="showTelemetry" @click="toggleTelemetry()">
            {{ todayBytesInfo.label }} <strong>{{ todayBytesInfo.parts.join(' ') }}</strong>
          </button>
          <small v-if="d.download_pausing" class="warning">当前文件下完后自动暂停</small>
          <small v-else-if="d.download_paused" class="warning">下载队列已暂停</small>
        </div>
      </section>
    </div>

    <!-- 3. 最近入库海报网格 -->
    <section class="ws-recent">
      <div class="ws-head">
        <h2>最近入库</h2>
        <RouterLink to="/tasks/library" class="link ws-more-link">查看全部<ChevronRight /></RouterLink>
      </div>

      <div v-if="recentItems.length" class="media-grid">
        <button
          v-for="t in recentItems"
          :key="t.id"
          type="button"
          class="poster-tile"
          @click="openRecentAsset(t)"
        >
          <div class="poster-cover">
            <TaskCover
              tile
              :task-id="t.id"
              :status="t.status"
              :final-path="t.final_path"
              :is-direct="taskStorage(t).direct"
              :duration-sec="t.duration_sec"
              :title="videoName(t)"
            />
          </div>
          <strong class="clip" :title="videoName(t)">{{ videoName(t) }}</strong>

        </button>
      </div>

      <div v-else class="ws-empty ws-recent-empty">
        <CloudDownload aria-hidden="true" />
        <strong>还没有已入库的视频</strong>
        <span>添加订阅源自动监听新视频，或粘贴单条消息链接立即下载</span>
        <div class="row gap-8 wrap">
          <RouterLink to="/sources" class="button primary"><Radio />添加订阅源</RouterLink>
          <button type="button" @click="openQuickWith()"><Link2 />单链接下载</button>
        </div>
      </div>
    </section>

    <!-- 4. 可折叠高级遥测与统计 -->
    <section class="panel ws-telemetry">
      <button type="button" class="ws-telemetry-toggle" :aria-expanded="showTelemetry" @click="toggleTelemetry()">
        <span class="row">
          <BarChart3 />
          <strong>传输趋势与系统指标</strong>
          <small class="muted">入库统计、下载报表、服务监控与存储配额</small>
        </span>
        <ChevronDown :class="{ rotated: showTelemetry }" />
      </button>

      <div v-if="showTelemetry" ref="telemetryRef" class="ws-telemetry-body stack">
        <div class="ws-extra-overview">
          <section class="panel">
            <div class="panel-head">
              <h2 class="heading-with-icon"><Server />账号与服务详情</h2>
              <RouterLink class="link" to="/connect/account">账号详情<ArrowUpRight /></RouterLink>
            </div>
            <div class="kv-list">
              <div class="kv-row">
                <span>Telegram 账号</span>
                <span class="pill" :class="d.telegram.online ? 'completed' : 'failed'">
                  {{ d.telegram.online ? (d.telegram.profile?.display_name || '已连接') : '未登录' }}
                </span>
              </div>
              <div class="kv-row">
                <span>通道模式</span>
                <span class="pill" :class="d.telegram.dual_session && d.telegram.download_online ? 'downloading' : ''">
                  {{ d.telegram.dual_session && d.telegram.download_online ? '双通道并发（边下边扫）' : '单通道（默认免二次登录）' }}
                </span>
              </div>
              <div class="kv-row">
                <span>累计入库</span>
                <b>{{ d.telegram.stats?.total_files || 0 }} 个 · {{ bytes(d.telegram.stats?.total_bytes || 0) }}</b>
              </div>
              <div class="kv-row">
                <span>下载引擎</span>
                <b :class="d.engine_ready ? 'good' : 'danger'">{{ d.engine_mode }} {{ d.tdl_version }} · {{ d.engine_ready ? '就绪' : '未就绪' }}</b>
              </div>
              <div class="kv-row">
                <span>FFmpeg 封面</span>
                <b class="clip mono" :title="d.ffmpeg_version">{{ d.ffmpeg_version || '未启用' }}</b>
              </div>
            </div>
          </section>

          <section class="panel">
            <div class="panel-head">
              <h2 class="heading-with-icon"><HardDrive />存储空间</h2>
              <RouterLink class="link" to="/storage">存储管理<ArrowUpRight /></RouterLink>
            </div>
            <div v-if="volumes.length || quotas.length || quotaError" class="volume-list">
              <div v-for="q in quotas" :key="q.id" class="volume">
                <div class="row split">
                  <strong class="row"><Cloud />Google Drive 账号空间</strong>
                  <span v-if="q.failed || quotaError" class="pill warn">读取失败</span>
                  <span v-else-if="q.total" class="pill" :class="{ failed: q.used >= q.total }">{{ quotaPercent(q.used, q.total) }}</span>
                </div>
                <small v-if="quotas.length > 1" class="clip">{{ q.email || q.id }}</small>
                <template v-if="!q.failed && !quotaError">
                  <progress v-if="q.total" :class="{ low: q.used >= q.total }" :value="Math.min(q.used, q.total)" :max="q.total" />
                  <small>已用 {{ bytes(q.used) }} · {{ q.total == null ? '未设上限' : '共 ' + bytes(q.total) }}</small>
                </template>
              </div>
              <small v-if="quotaError && !quotas.length" class="warning">暂时无法读取 Google 账号配额</small>
              <div v-for="v in volumes" :key="v.path" class="volume">
                <div class="row split flex-nowrap">
                  <strong class="row" :title="v.path"><HardDrive />NAS 空间</strong>
                  <span v-if="v.state" class="pill warn">读取失败</span>
                  <span v-else class="pill" :class="v.warning ? 'failed' : ''">{{ percent(v.total - v.free, v.total) }}%</span>
                </div>
                <small v-if="volumes.length > 1" class="clip" :title="v.path">{{ v.path }}</small>
                <template v-if="v.state !== 'error' && v.state !== 'unknown'">
                  <progress :class="{ low: v.warning }" :value="percent(v.total - v.free, v.total)" max="100" />
                  <small :class="{ danger: v.warning }">可用 {{ bytes(v.free) }} · 共 {{ bytes(v.total) }}</small>
                </template>
                <small v-else>暂时无法读取容量</small>
              </div>
            </div>
            <small v-else>{{ d.storage == null ? '正在读取存储空间…' : '在系统设置中指定下载目录后可实时查看容量。' }}</small>
          </section>

          <section class="panel">
            <div class="panel-head">
              <h2 class="heading-with-icon"><Radio />轮询延迟</h2>
              <RouterLink class="link" to="/sources">管理<ArrowUpRight /></RouterLink>
            </div>
            <div v-if="d.sources?.length" class="record-list">
              <div v-for="s in d.sources.slice(0, 6)" :key="s.id" class="record">
                <span class="grow clip" :title="s.title">{{ s.title }}</span>
                <span class="pill" :class="s.enabled && s.auto_watch && s.last_polled_at ? 'completed' : ''" :title="when(s.last_polled_at)">
                  {{ !s.enabled || !s.auto_watch ? '未监听' : s.last_polled_at ? duration(s.actual_poll_lag_sec) : '待检查' }}
                </span>
              </div>
            </div>
            <small v-else>还没有启用自动监听的订阅源。</small>
          </section>
        </div>

        <StatsPanel />
        <HealthMetricsPanel />
      </div>
    </section>

    <!-- 健康详情弹窗 -->
    <dialog ref="healthDialog" class="two-factor health-dialog" aria-labelledby="health-dialog-title" @close="closeHealthDialog" @click="e => { if (e.target === healthDialog) closeHealthDialog() }">
      <div class="modal-header">
        <h2 id="health-dialog-title">服务健康检查</h2>
        <button type="button" class="icon" aria-label="关闭健康检查" @click="closeHealthDialog"><X /></button>
      </div>
      <div class="stack health-dialog-body">
        <div v-for="item in componentLinks" :key="item.key" class="dialog-section">
          <div>
            <strong>{{ item.label }}</strong>
            <small v-if="d.components?.[item.key]?.detail" class="health-detail">{{ d.components[item.key].detail }}</small>
          </div>
          <div class="row gap-8">
            <span class="pill" :class="compStatusClass(d.components?.[item.key]?.status)">{{ compStatusLabel(d.components?.[item.key]?.status) }}</span>
            <RouterLink :to="item.to" class="plain link" @click="closeHealthDialog">查看</RouterLink>
          </div>
        </div>
        <div class="inset stack tight">
          <div class="row split"><span>Telegram 会话</span><b>{{ d.telegram.online ? '在线' : '离线' }} · {{ d.telegram.dual_session && d.telegram.download_online ? '双通道并发' : '单通道' }}</b></div>
          <div class="row split"><span>FFmpeg 封面引擎</span><b class="clip mono">{{ d.ffmpeg_version || '未启用' }}</b></div>
          <div class="row split"><span>Google Drive 配额</span><b>{{ quotas.length ? quotas.length + ' 个网盘账号' : quotaError ? '读取失败' : '未绑定或未启用' }}</b></div>
          <div class="row split"><span>NAS 本地存储卷</span><b>{{ volumes.length }} 个可用卷</b></div>
        </div>
      </div>
      <div class="modal-footer">
        <RouterLink to="/connect/account" class="button" @click="closeHealthDialog"><Activity />管理账号与连接</RouterLink>
        <button type="button" class="primary" @click="closeHealthDialog">关闭</button>
      </div>
    </dialog>

    <AssetDetailDrawer
      v-if="openAssetId"
      :asset-id="openAssetId"
      :initial="openAssetInitial"
      @close="openAssetId = undefined"
    />
  </div>
</template>

<style scoped>
/* 工作台沿用同一白色画布，仅用分隔线组织各区。 */
.telepull-workspace { gap: 0; }
.hero-banner {
  position: relative;
  isolation: isolate;
  overflow: hidden;
  border-radius: 16px;
  background: #deefff;
  color: #0a1c36;
}
:root[data-theme=dark] .hero-banner { background: #172c49; color: var(--fg); }
.hero-art { position: absolute; inset: 0; width: 100%; height: 100%; z-index: -1; object-fit: cover; object-position: right center; }
.hero-body { padding: 20px clamp(20px, 3vw, 40px) 15px; }
.hero-title-row, .hero-entry, .hero-quick, .ws-head, .ws-head-actions, .ws-task, .ws-task-meta { display: flex; align-items: center; }
.hero-title-row { gap: 12px; flex-wrap: wrap; }
.hero-title-row h1 { font-size: clamp(24px, 2.15vw, 31px); line-height: 1.3; letter-spacing: -.02em; }
.hero-offline-pill { color: var(--amber); background: var(--cream); border: none; }
.hero-entry { width: clamp(430px, 60%, 730px); gap: 16px; position: relative; margin-top: 14px; }
.hero-entry-icon { position: absolute; left: 16px; width: 20px; height: 20px; color: var(--fg-2); pointer-events: none; }
.hero-entry input:not([type=checkbox], [type=radio]) {
  min-width: 0; flex: 1; padding-left: 46px; height: 46px; font-size: 16px;
  background: var(--panel); border-color: var(--edge-strong); box-shadow: 0 2px 5px rgb(30 73 140 / 4%);
}
.hero-entry input:focus-visible { outline: 3px solid var(--ring); }
.hero-submit { height: 46px; padding: 0 clamp(22px, 2.3vw, 36px); font-size: 16px; }
.hero-quick { gap: 20px; margin-top: 10px; }
.hero-quick button, .status-picker, .ws-total, .poster-tile, .ws-task-cover-btn {
  background: transparent; border: 0; box-shadow: none; padding: 0; min-height: 0; color: inherit;
}
.hero-quick button { min-height: 38px; font-size: 15px; gap: 9px; }
.hero-quick button svg { width: 19px; height: 19px; }
.hero-quick i { width: 1px; height: 16px; background: currentColor; opacity: .2; }
.hero-quick button:hover, .status-picker:hover, .poster-tile:hover, .ws-total:hover { color: var(--blue); background: transparent; }
.metrics { display: flex; padding: 18px 0 20px; border-bottom: 1px solid var(--edge); }
.metrics a {
  position: relative; flex: 1; display: flex; flex-direction: column-reverse; align-items: center; justify-content: center;
  min-width: 0; font-size: 15px; color: var(--muted); text-decoration: none; gap: 3px;
}
.metrics a + a::before { content: ''; position: absolute; left: 0; height: 76%; width: 1px; background: var(--edge-strong); }
.metrics strong { color: var(--fg); font-weight: 700; line-height: 1.25; font-size: clamp(23px, 2.15vw, 32px); }
.metrics small { display: inline; color: inherit; font-size: .73em; font-weight: 650; }
.metrics a:hover strong { color: var(--blue); }
.metrics .low strong { color: var(--red); }
.ws-split { display: grid; grid-template-columns: minmax(0, 61fr) minmax(280px, 39fr); padding: 16px 0; border-bottom: 1px solid var(--edge); }
.ws-queue { padding-right: clamp(16px, 2.5vw, 38px); min-width: 0; }
.ws-head { justify-content: space-between; gap: 8px; min-height: 34px; }
.ws-head h2, .status-picker { font-size: clamp(18px, 1.58vw, 23px); font-weight: 650; letter-spacing: -.01em; }
.status-picker svg { color: var(--muted); width: 15px; }
.status-picker[aria-expanded=true] svg { transform: rotate(180deg); }
.ws-head-actions { gap: 10px; }
.ws-more-link { color: var(--blue); font-size: 14px; gap: 4px; }
.ws-mini-btn { padding: 4px 8px; min-height: 32px; }
.ws-tabs { display: flex; gap: 16px; overflow-x: auto; }
.ws-tabs button { position: relative; padding: 0 2px; min-height: 42px; flex: none; border: 0; box-shadow: none; background: transparent; }
.ws-tabs .chosen { color: var(--blue); }
.tab-line { position: absolute; inset: auto 0 0; height: 2px; background: var(--blue); transform-origin: left; }
.ws-task { gap: 16px; margin-top: 14px; }
.ws-task-cover-btn { width: 28%; flex: none; }
.ws-task-cover-btn :deep(.task-cover) { width: 100%; border: 0; border-radius: 10px; }
.ws-task-main { min-width: 0; }
.ws-task-title-row strong, .poster-tile strong { display: block; font-size: 16px; font-weight: 600; text-align: left; }
.ws-progress { margin: 11px 0 7px; height: 6px; background: var(--edge); border-radius: 8px; overflow: hidden; }
.ws-progress i { display: block; height: 100%; width: 100%; transform-origin: left; transition: transform .35s ease-out; border-radius: inherit; }
.ws-task-meta { font-size: 14px; color: var(--muted); gap: 12px; }
.ws-task-meta b { font-weight: 500; }
.ws-speed { padding-left: 12px; border-left: 1px solid var(--edge-strong); line-height: 1.1; white-space: nowrap; }
.ws-task-actions { flex: none; }
.ws-ctrl { display: grid; place-items: center; position: relative; width: 32px; height: 32px; min-height: 0; padding: 0; border: 1.6px solid currentColor; color: var(--blue); background: var(--panel); border-radius: 50%; box-shadow: none; }
.ws-ctrl::after { content: ''; position: absolute; inset: -7px; }
.ws-ctrl svg { width: 16px; height: 16px; stroke-width: 2.4; }
.ws-empty { display: flex; align-items: center; justify-content: center; flex-direction: column; gap: 8px; min-height: 165px; color: var(--muted); text-align: center; }
.ws-empty > svg { width: 30px; height: 30px; }
.task-loading { width: 100%; height: 100px; }
.ws-summary { padding-left: clamp(18px, 2vw, 32px); border-left: 1px solid var(--edge); min-width: 0; display: flex; flex-direction: column; }
.ws-health-btn { border: 0; padding: 4px 8px; background: var(--mint); color: var(--green); min-height: 26px; font-size: 12px; border-radius: 20px; box-shadow: none; }
.ws-health-btn.warn { color: var(--amber); background: var(--cream); }
.ws-summary-body { flex: 1; display: flex; flex-direction: column; align-items: center; }
.ws-chartbox { display: flex; width: 100%; gap: 8px; margin-top: 14px; flex: 1; min-height: 110px; }
.chart-labels { display: flex; flex-direction: column; justify-content: space-between; font-size: 12px; color: var(--muted); white-space: nowrap; }
.ws-chart { width: 0; flex: 1; height: auto; align-self: stretch; }
.ws-total { font-size: 15px; padding: 7px 10px 0; gap: 9px; }
.ws-total strong { font-size: 18px; }
.ws-recent { padding: 14px 0 22px; min-width: 0; }
.media-grid { display: grid; grid-template-columns: repeat(4,minmax(0,1fr)); gap: 16px; margin-top: 13px; }
.poster-tile { display: block; min-width: 0; text-align: left; }
.poster-tile strong { margin-top: 8px; font-size: 15px; }
.poster-tile :deep(.task-cover) { border: 0; }
.poster-tile:hover :deep(.task-cover-photo.visible) { transform: scale(1.035); }

/* ---------- 遥测折叠面板 ---------- */
.ws-telemetry {
  padding: 0 !important;
  overflow: hidden;
}
.ws-telemetry-toggle {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 16px 24px;
  border: 0;
  background: transparent;
  box-shadow: none;
  border-radius: 0;
  min-height: 58px;
}
.ws-telemetry-toggle:hover {
  background: var(--soft);
}
.ws-telemetry-toggle > span {
  gap: 10px;
  flex-wrap: wrap;
}
.ws-telemetry-toggle strong {
  font-size: 15px;
}
.ws-telemetry-toggle svg.rotated {
  transform: rotate(180deg);
}
.ws-telemetry-body {
  padding: 0 20px 20px;
}
.ws-extra-overview {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 14px;
}

.health-dialog {
  width: min(560px, 94vw);
  max-height: 86dvh;
  overflow-y: auto;
}
.health-dialog-body {
  margin: 14px 0;
}
.health-detail {
  max-width: 320px;
  white-space: normal;
}

@media (max-width: 1190px) {
  .ws-extra-overview { grid-template-columns: minmax(0, 1fr); }
  .ws-task { gap: 12px; }
  .ws-task-title-row strong { font-size: 15px; }
  .ws-task-meta { font-size: 13px; }
  .hero-entry { width: 64%; }
  .hero-art { object-position: 75% center; }
}
@media (max-width: 850px) {
  .ws-split { grid-template-columns: minmax(0, 1fr) 245px; }
  .hero-quick { gap: 12px; }
  .hero-entry { width: 72%; }
  .ws-health-btn:not(.warn) { font-size: 0; min-width: 30px; }
  .ws-task { gap: 10px; }
  .ws-progress { margin: 6px 0; }
  .media-grid { gap: 10px; }
  .ws-task-meta { gap: 6px; }
  .ws-speed { padding-left: 6px; }
}
@media (max-width: 660px) {
  .hero-banner { border-radius: 13px; }
  .hero-art { width: 168%; height: 100%; left: auto; right: -9%; object-position: right top; }
  .hero-body { padding: 16px; }
  .hero-title-row h1 { font-size: 21px; }
  .hero-offline-pill { font-size: 12px; padding: 4px; }
  .hero-entry { width: 100%; gap: 6px; margin-top: 17px; }
  .hero-entry input:not([type=checkbox], [type=radio]) { padding-left: 38px; height: 44px; }
  .hero-entry-icon { left: 11px; width: 17px; }
  .hero-submit { min-height: 44px; height: 44px; padding: 0 9px; font-size: 14px; }
  .hero-submit:not(.ready), .hero-quick, .metrics a:nth-child(n+3) { display: none; }
  .metrics { padding: 20px 0; }
  .metrics strong { font-size: 24px; }
  .metrics a { font-size: 14px; }
  .ws-split { display: contents; }
  .ws-queue { padding: 12px 0 20px; border-bottom: 1px solid var(--edge); }
  .ws-task { gap: 12px; margin-top: 8px; }
  .ws-task-cover-btn { width: 34%; }
  .ws-task-title-row strong { font-size: 15px; }
  .ws-task-meta { gap: 8px; }
  .ws-progress { margin: 8px 0; height: 5px; }
  .ws-ctrl { width: 29px; height: 29px; }
  .ws-summary { order: 1; padding: 16px 0; border-left: 0; border-top: 1px solid var(--edge); }
  .ws-health-btn:not(.warn) { font-size: 12px; }
  .ws-health-btn, .ws-total, .ws-more-link, .ws-mini-btn, .status-picker, .ws-empty .link { min-height: 44px; }
  .ws-tabs { gap: 12px; }
  .ws-mini-btn span { display: none; }
  .ws-mini-btn { width: 44px; }
  .ws-recent { padding: 12px 0 20px; }
  .media-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); margin-top: 7px; gap: 12px; }
  .poster-tile strong { font-size: 14px; }
  .ws-telemetry { order: 2; }
  .ws-telemetry-toggle { padding: 14px 0; }
  .ws-telemetry-toggle small { display: none; }
  .ws-telemetry-body { padding: 0 0 12px; }
}
@media (max-width: 360px) {
  .hero-body { padding: 12px; }
  .ws-task { gap: 9px; }
  .ws-task-meta { gap: 5px; font-size: 12px; }
  .ws-speed { padding-left: 5px; }
  .ws-tabs { gap: 8px; }
}
</style>
