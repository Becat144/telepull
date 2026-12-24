<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  Activity, ArrowUpRight, CheckCircle2, Clock3, CloudDownload,
  Crown, HardDrive, Link2, Pause, Play, Radio, Server, TriangleAlert, Video,
} from 'lucide-vue-next'
import { bytes, dashboard as d, duration, percent, post, rate, rateParts, refresh, run, samples, speed, when } from './api'
import { statuses } from './models'

defineEmits<{ connect: []; quick: [] }>()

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

async function togglePause() {
  if (busy.value || !d.value) return
  const paused = !!d.value.download_paused
  busy.value = true
  await run(async () => {
    if (paused) await post('downloader/resume')
    else await post('downloader/pause', { mode: 'graceful' })
    await refresh()
  }, paused ? '已恢复下载队列' : (d.value.counts?.downloading ? '已设为安全暂停：当前文件完成后停下' : '已暂停下载队列'))
  busy.value = false
}
</script>
<template>
  <div v-if="d" class="dashboard-page page-view">
    <div class="kpi-grid">
      <RouterLink v-for="m in metrics" :key="m.status" class="kpi-card" :to="{ path: '/tasks', query: { status: m.status } }">
        <span :class="'badge-icon ' + m.status"><component :is="m.icon" /></span>
        <div class="kpi-meta grow">
          <small>{{ statuses[m.status] }}</small>
          <b class="kpi-val">{{ d.counts?.[m.status] || 0 }}</b>
        </div>
        <ArrowUpRight class="kpi-arrow" />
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
            <button v-if="d.download_paused" type="button" class="primary" :disabled="busy" @click="togglePause"><Play />继续下载</button>
            <button v-else-if="(d.counts?.downloading || 0) + (d.counts?.pending || 0) > 0" type="button" class="btn-warn" :disabled="busy" @click="togglePause"><Pause />安全暂停</button>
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
          <small class="chart-axis"><span>60 秒前</span><span>实时传输曲线</span><span>现在</span></small>
        </div>
      </section>

      <section class="panel runtime">
        <div class="panel-head">
          <h2 class="heading-with-icon"><Server />账号与服务健康</h2>
          <RouterLink class="link" to="/settings/account">账号详情<ArrowUpRight /></RouterLink>
        </div>
        <div class="kv-list">
          <div class="kv-row">
            <span>Telegram 账号</span>
            <span class="row" style="gap:6px;flex-wrap:nowrap">
              <span v-if="d.telegram.profile?.is_premium" class="pill vip"><Crown style="width:12px;height:12px" />VIP</span>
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
          <RouterLink class="link" :to="{ path: '/tasks', query: { status: 'completed' } }">查看历史<ArrowUpRight /></RouterLink>
        </div>
        <div v-if="d.recent?.length" class="record-list">
          <div v-for="t in d.recent" :key="t.id" class="record">
            <span class="badge-icon brand" style="width:36px;height:36px;border-radius:10px"><Video style="width:17px;height:17px" /></span>
            <div class="grow">
              <strong class="clip" :title="t.final_path">{{ t.final_path?.split(/[\\/]/).pop() || t.file_name || '视频 #' + t.msg_id }}</strong>
              <small>
                {{ bytes(t.file_size) }}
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
          <div class="row" style="gap:8px">
            <RouterLink to="/sources" class="button primary">添加订阅源</RouterLink>
            <button type="button" @click="$emit('quick')"><Link2 />单链接下载</button>
          </div>
        </div>
      </section>

      <div class="overview-side">
        <section class="panel storage-panel">
          <div class="panel-head">
            <h2 class="heading-with-icon"><HardDrive />存储空间</h2>
          </div>
          <div v-if="d.volumes?.length" class="volume-list">
            <div v-for="v in d.volumes" :key="v.path" class="volume">
              <div class="row split" style="flex-wrap:nowrap">
                <strong class="row mono" style="min-width:0;flex-wrap:nowrap"><HardDrive /><span class="clip" :title="v.path">{{ v.path }}</span></strong>
                <span class="pill" :class="v.warning ? 'failed' : ''">{{ percent(v.total - v.free, v.total) }}%</span>
              </div>
              <progress :class="{ low: v.warning }" :value="percent(v.total - v.free, v.total)" max="100" />
              <small :class="{ danger: v.warning }">可用 {{ bytes(v.free) }} · 共 {{ bytes(v.total) }}</small>
            </div>
          </div>
          <small v-else>在系统设置中指定下载目录后可实时查看容量。</small>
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
  </div>
</template>
