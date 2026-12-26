<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import {
  Activity, ArrowUpRight, CheckCircle2, Clock3, CloudDownload,
  Cloud, Crown, HardDrive, Link2, Pause, Radio, Server, TriangleAlert, Video,
} from 'lucide-vue-next'
import { api, bytes, dashboard as d, duration, errorText, notify, percent, post, rate, rateParts, refresh, repeat, run, samples, speed, when } from './api'
import { statuses, type AssetCardView, type Task } from './models'
import { taskStorage, videoName } from './videoStorage'
import StatsPanel from './StatsPanel.vue'
import HealthMetricsPanel from './HealthMetricsPanel.vue'
import AssetDetailDrawer from './AssetDetailDrawer.vue'

defineEmits<{ connect: []; quick: [] }>()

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

const volumes = computed(() => d.value?.storage?.filter(v => !v.cloud) || [])

function quotaPercent(used: number, total: number) {
  if (used > 0 && used < total / 100) return '<1%'
  return Math.floor(100 * used / total) + '%'
}

const metrics = [
  { status: 'downloading', icon: CloudDownload },
  { status: 'pending', icon: Clock3 },
  { status: 'completed', icon: CheckCircle2 },
  { status: 'failed', icon: TriangleAlert },
]
const peak = computed(() => Math.max(1, ...samples.value))
const coords = computed(() =>
  samples.value.map((n, i) => ({
    x: 8 + ((60 - samples.value.length + i) * 584) / 59,
    y: 144 - (n * 126) / peak.value,
  })),
)
const points = computed(() => coords.value.map(p => `${p.x},${p.y}`).join(' '))
const areaPoints = computed(() => {
  if (!coords.value.length) return ''
  const first = coords.value[0]
  const last = coords.value[coords.value.length - 1]
  return `${first.x},144 ${points.value} ${last.x},144`
})
const lastPoint = computed(() => coords.value[coords.value.length - 1])
const speedParts = computed(() => rateParts(speed.value))
const busy = ref(false)
const openAssetId = ref<number>()
const openAssetInitial = ref<Partial<AssetCardView>>()

async function openRecentAsset(t: Task) {
  try {
    const res = await api<{ items?: AssetCardView[] }>('assets?page=1&page_size=30&q=' + encodeURIComponent(t.file_name || ''))
    const hit = (res.items || []).find(a => a.task_id === t.id || (a.file_name === t.file_name && a.final_path === t.final_path))
      || (res.items || []).find(a => a.task_id === t.id)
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
  notify('该任务尚未建立媒体库资产索引，可在「任务 → 媒体库」中检索', true)
}
const componentLinks = [
  { key: 'engine' as const, label: '引擎', to: '/settings/logs' },
  { key: 'proxy' as const, label: '代理', to: '/connect/proxy' },
  { key: 'telegram' as const, label: 'Telegram', to: '/connect/account' },
  { key: 'storage' as const, label: '存储', to: '/settings/download' },
  { key: 'queue' as const, label: '队列', to: '/tasks' },
]

async function pauseDownload() {
  if (busy.value || !d.value || d.value.download_paused) return
  busy.value = true
  await run(async () => {
    await post('downloader/pause', { mode: 'graceful' })
    await refresh()
  }, d.value.counts?.downloading ? '已设为安全暂停：当前文件完成后停下' : '已暂停下载队列')
  busy.value = false
}
</script>
<template>
  <div v-if="d" class="dashboard-page page-view">
    <div class="kpi-grid">
      <RouterLink
        v-for="m in metrics"
        :key="m.status"
        class="kpi-card"
        :to="m.status === 'completed' ? { path: '/tasks/history', query: { status: 'completed' } } : { path: '/tasks', query: { status: m.status } }"
      >
        <span :class="'badge-icon ' + m.status"><component :is="m.icon" /></span>
        <div class="kpi-meta grow">
          <small>{{ statuses[m.status] }}</small>
          <b class="kpi-val">{{ d.counts?.[m.status] || 0 }}</b>
        </div>
        <ArrowUpRight class="kpi-arrow" />
      </RouterLink>
    </div>

    <div v-if="d.components" class="row component-status">
      <RouterLink
        v-for="item in componentLinks"
        :key="item.key"
        :to="item.to"
        class="pill component-pill"
        :class="d.components[item.key]?.status === 'ok' ? 'completed' : d.components[item.key]?.status === 'down' ? 'failed' : 'warn'"
        :title="d.components[item.key]?.detail || ''"
      >
        {{ item.label }} · {{ d.components[item.key]?.status === 'ok' ? '正常' : d.components[item.key]?.status === 'down' ? '异常' : '降级' }}
      </RouterLink>
    </div>

    <div class="overview">
      <section class="panel speed">
        <div class="panel-head">
          <h2 class="heading-with-icon"><Activity />实时下载速率</h2>
          <span class="pill peak-pill">最近 60 秒 · 峰值 {{ rate(Math.max(0, ...samples)) }}</span>
        </div>
        <div class="readout-bar">
          <div class="readout">{{ speedParts[0] }} <small>{{ speedParts[1] }}</small></div>
          <div class="readout-actions">
            <small v-if="d.download_pausing" class="warning">当前文件下完后自动暂停</small>
            <small v-else-if="d.download_paused" class="warning">下载队列已暂停</small>
            <small v-else-if="d.counts?.downloading" class="live-status">
              <i class="live-dot online" aria-hidden="true" />正在并行传输 {{ d.counts.downloading }} 个任务
            </small>
            <small v-else>当前空闲，等待新视频任务</small>
            <button type="button" @click="$emit('quick')"><Link2 />链接随手下</button>
            <button v-if="!d.download_paused && (d.counts?.downloading || 0) + (d.counts?.pending || 0) > 0" type="button" class="btn-warn" :disabled="busy" @click="pauseDownload"><Pause />安全暂停</button>
          </div>
        </div>
        <div class="chart">
          <svg viewBox="0 0 600 156" preserveAspectRatio="none" role="img" :aria-label="'最近一分钟最高速率 ' + rate(Math.max(0, ...samples))">
            <defs>
              <linearGradient id="area" x1="0" y1="0" x2="0" y2="1">
                <stop stop-color="currentColor" stop-opacity=".2" />
                <stop offset="1" stop-color="currentColor" stop-opacity=".0" />
              </linearGradient>
            </defs>
            <path v-for="i in 4" :key="i" :d="'M8 ' + (i * 33 + 12) + 'h584'" class="guide" stroke-dasharray="3 5" />
            <polygon v-if="areaPoints" :points="areaPoints" fill="url(#area)" />
            <polyline :points="points" vector-effect="non-scaling-stroke" stroke="currentColor" stroke-width="2.2" fill="none" stroke-linejoin="round" stroke-linecap="round" />
            <circle v-if="lastPoint" :cx="lastPoint.x" :cy="lastPoint.y" r="6" fill="currentColor" opacity="0.2" />
            <circle v-if="lastPoint" :cx="lastPoint.x" :cy="lastPoint.y" r="3.5" fill="currentColor" />
          </svg>
          <small class="chart-axis"><span>60 秒前</span><span>现在</span></small>
        </div>
      </section>

      <section class="panel runtime">
        <div class="panel-head">
          <h2 class="heading-with-icon"><Server />账号与服务健康</h2>
          <RouterLink class="link" to="/connect/account">账号详情<ArrowUpRight /></RouterLink>
        </div>
        <div class="kv-list">
          <div class="kv-row">
            <span>Telegram 账号</span>
            <span class="row gap-6 flex-nowrap">
              <span v-if="d.telegram.profile?.is_premium" class="pill vip"><Crown />VIP</span>
              <span class="pill" :class="d.telegram.online ? 'completed' : 'failed'">
                {{ d.telegram.online ? (d.telegram.profile?.display_name || '已连接') : '未登录' }}
              </span>
            </span>
          </div>
          <div class="kv-row">
            <span>通道模式</span>
            <span class="pill" :class="d.telegram.dual_session && d.telegram.download_online ? 'downloading' : ''">
              {{ d.telegram.dual_session && d.telegram.download_online ? '双通道并发（边下边扫）' : '单通道（默认免二次登录）' }}
            </span>
          </div>
          <div class="kv-row">
            <span>今日 / 累计入库</span>
            <b>{{ d.telegram.stats?.today_files || 0 }} 个 · 共 {{ bytes(d.telegram.stats?.total_bytes || 0) }}</b>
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
        <small v-if="d.telegram.error" class="danger">{{ d.telegram.error }}</small>
      </section>

      <section class="panel recent-panel">
        <div class="panel-head">
          <h2 class="heading-with-icon"><Video />最近入库</h2>
          <RouterLink class="link" :to="{ path: '/tasks/history', query: { status: 'completed' } }">查看历史<ArrowUpRight /></RouterLink>
        </div>
        <div v-if="d.recent?.length" class="record-list">
          <div v-for="t in d.recent" :key="t.id" class="record recent-clickable" role="button" tabindex="0" @click="openRecentAsset(t)" @keydown.enter="openRecentAsset(t)">
            <div class="grow">
              <strong class="clip" :title="t.final_path">{{ videoName(t) }}</strong>
              <small>
                {{ taskStorage(t).label }} · {{ bytes(t.file_size) }}
                <template v-if="t.resolved_category"> · #{{ t.resolved_category }}</template>
                · {{ when(t.completed_at) }}
              </small>
            </div>
            <span class="pill" :class="t.status">{{ statuses[t.status] || t.status }}</span>
          </div>
        </div>
        <div v-else class="empty">
          <CloudDownload />
          <span>还没有已入库的视频任务</span>
          <div class="row gap-8">
            <RouterLink to="/sources" class="button primary">添加订阅源</RouterLink>
            <button type="button" @click="$emit('quick')"><Link2 />单链接下载</button>
          </div>
        </div>
      </section>

      <div class="overview-side">
        <section class="panel storage-panel">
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
              <small v-if="q.failed || quotaError">请检查代理和<RouterLink to="/connect/drive">网盘授权</RouterLink></small>
              <template v-else>
                <progress v-if="q.total" :class="{ low: q.used >= q.total }" :value="Math.min(q.used, q.total)" :max="q.total" />
                <small>已用 {{ bytes(q.used) }} · {{ q.total == null ? '未设上限' : '共 ' + bytes(q.total) }}</small>
              </template>
            </div>
            <small v-if="quotaError && !quotas.length" class="warning">暂时无法读取 Google 账号配额</small>
            <div v-for="v in volumes" :key="v.path" class="volume">
              <div class="row split flex-nowrap">
                <strong class="row" :title="v.path">
                  <HardDrive />NAS 空间
                </strong>
                <span v-if="v.state" class="pill warn">读取失败</span>
                <span v-else class="pill" :class="v.warning ? 'failed' : ''">{{ percent(v.total - v.free, v.total) }}%</span>
              </div>
              <small v-if="volumes.length > 1" class="clip" :title="v.path">{{ v.path }}</small>
              <small v-if="v.state">暂时无法读取容量</small>
              <template v-else>
                <progress :class="{ low: v.warning }" :value="percent(v.total - v.free, v.total)" max="100" />
                <small :class="{ danger: v.warning }">可用 {{ bytes(v.free) }} · 共 {{ bytes(v.total) }}</small>
              </template>
            </div>
          </div>
          <small v-else>{{ d.storage == null ? '正在读取存储空间…' : '在系统设置中指定下载目录后可实时查看容量。' }}</small>
        </section>

        <section class="panel lag-panel">
          <div class="panel-head">
            <h2 class="heading-with-icon"><Radio />轮询延迟</h2>
            <RouterLink class="link" to="/sources">管理<ArrowUpRight /></RouterLink>
          </div>
          <div v-if="d.sources?.length" class="record-list">
            <div v-for="s in d.sources" :key="s.id" class="record">
              <span class="grow clip" :title="s.title">{{ s.title }}</span>
              <span class="pill" :class="s.enabled && s.auto_watch && s.last_polled_at ? 'completed' : ''" :title="when(s.last_polled_at)">
                {{ !s.enabled || !s.auto_watch ? '未监听' : s.last_polled_at ? duration(s.actual_poll_lag_sec) : '待检查' }}
              </span>
            </div>
          </div>
          <small v-else>还没有启用自动监听的订阅源。</small>
        </section>
      </div>
    </div>

    <StatsPanel />
    <HealthMetricsPanel />

    <AssetDetailDrawer
      v-if="openAssetId"
      :asset-id="openAssetId"
      :initial="openAssetInitial"
      @close="openAssetId = undefined"
    />
  </div>
</template>

<style scoped>
.component-pill { text-decoration: none }
.recent-clickable { cursor: pointer; border-radius: 10px; padding-inline: 6px; margin-inline: -6px }
.recent-clickable:hover { background: var(--soft) }
</style>
