<script setup lang="ts">
import { computed } from 'vue'
import { Activity, ArrowUpRight, CheckCircle2, Clock3, CloudDownload, HardDrive, Radio, Server, TriangleAlert, Video } from 'lucide-vue-next'
import { bytes, dashboard as d, duration, percent, samples, speed, when } from './api'
import { statuses } from './models'

defineEmits<{ connect: [] }>()

const metrics = [
  { status: 'downloading', icon: CloudDownload },
  { status: 'pending', icon: Clock3 },
  { status: 'completed', icon: CheckCircle2 },
  { status: 'failed', icon: TriangleAlert },
]
const peak = computed(() => Math.max(1, ...samples.value))
const coords = computed(() =>
  samples.value.map((n, i) => ({
    x: ((60 - samples.value.length + i) * 600) / 59,
    y: 144 - (n * 132) / peak.value,
  })),
)
const points = computed(() => coords.value.map(p => `${p.x},${p.y}`).join(' '))
const lastPoint = computed(() => coords.value[coords.value.length - 1])
const speedParts = computed(() => bytes(speed.value).split(' '))
</script>
<template>
  <template v-if="d">
    <div class="kpi-grid">
      <RouterLink v-for="m in metrics" :key="m.status" class="kpi-card" :to="{ path: '/tasks', query: { status: m.status } }">
        <span :class="'badge-icon ' + m.status"><component :is="m.icon" /></span>
        <div class="grow">
          <small>{{ statuses[m.status] }}</small>
          <b class="kpi-val">{{ d.counts?.[m.status] || 0 }}</b>
        </div>
        <ArrowUpRight class="kpi-arrow" />
      </RouterLink>
    </div>

    <div class="overview">
      <section class="panel stack speed">
        <div class="row split">
          <h2 class="heading-with-icon"><Activity />实时下载速率</h2>
          <span class="pill">最近 60 秒 · 峰值 {{ bytes(Math.max(0, ...samples)) }}/s</span>
        </div>
        <div class="readout-bar">
          <div class="readout">{{ speedParts[0] }} <small>{{ speedParts[1] }}/s</small></div>
          <small v-if="d.counts?.downloading">正在并行下载 {{ d.counts.downloading }} 个任务</small>
          <small v-else>当前空闲，等待新视频任务</small>
        </div>
        <div class="chart">
          <svg viewBox="0 0 600 150" preserveAspectRatio="none" role="img" :aria-label="'最近一分钟最高速率 ' + bytes(Math.max(0, ...samples)) + '/s'">
            <defs>
              <linearGradient id="area" x1="0" y1="0" x2="0" y2="1">
                <stop stop-color="currentColor" stop-opacity=".26" />
                <stop offset="1" stop-color="currentColor" stop-opacity=".01" />
              </linearGradient>
            </defs>
            <path v-for="i in 4" :key="i" :d="'M0 ' + (i * 34 + 8) + 'h600'" class="guide" stroke-dasharray="4 4" />
            <polygon v-if="points" :points="(((60 - samples.length) * 600) / 59) + ',144 ' + points + ' 600,144'" fill="url(#area)" />
            <polyline :points="points" vector-effect="non-scaling-stroke" stroke="currentColor" stroke-width="2.4" fill="none" stroke-linejoin="round" stroke-linecap="round" />
            <circle v-if="lastPoint" :cx="lastPoint.x" :cy="lastPoint.y" r="4" fill="currentColor" />
          </svg>
          <small class="row split"><span>60 秒前</span><span>实时传输曲线</span><span>现在</span></small>
        </div>
      </section>

      <section class="panel stack runtime">
        <div class="row split">
          <h2 class="heading-with-icon"><Server />服务健康</h2>
          <button class="link" @click="$emit('connect')">会话管理<ArrowUpRight /></button>
        </div>
        <div class="kv-list">
          <div class="kv-row">
            <span>控制会话</span>
            <span class="pill" :class="d.telegram.online ? 'completed' : 'failed'">{{ d.telegram.online ? '在线' : '离线' }}</span>
          </div>
          <div class="kv-row">
            <span>下载会话</span>
            <span class="pill" :class="!d.telegram.dual_session ? '' : d.telegram.download_online ? 'completed' : 'failed'">
              {{ !d.telegram.dual_session ? '共用控制会话' : d.telegram.download_online ? '在线' : '离线' }}
            </span>
          </div>
          <div class="kv-row">
            <span>下载引擎</span>
            <b :class="d.engine_ready ? 'good' : 'danger'">{{ d.engine_mode }} · {{ d.engine_ready ? '就绪' : '未就绪' }}</b>
          </div>
          <div class="kv-row">
            <span>tdl 核心</span>
            <b class="clip mono" :title="d.tdl_version">{{ d.tdl_version || '不可用' }}</b>
          </div>
          <div class="kv-row">
            <span>FFmpeg</span>
            <b class="clip mono" :title="d.ffmpeg_version">{{ d.ffmpeg_version || '未启用' }}</b>
          </div>
        </div>
        <small v-if="d.telegram.error" class="danger">{{ d.telegram.error }}</small>
      </section>

      <section class="panel">
        <div class="row split" style="margin-bottom:8px">
          <h2 class="heading-with-icon"><Video />最近入库</h2>
          <RouterLink class="link" to="/tasks">查看队列<ArrowUpRight /></RouterLink>
        </div>
        <div v-for="t in d.recent" :key="t.id" class="record">
          <span class="badge-icon brand" style="width:36px;height:36px;border-radius:9px"><Video style="width:17px;height:17px" /></span>
          <div class="grow">
            <strong class="clip" :title="t.final_path">{{ t.final_path?.split(/[\\/]/).pop() || t.file_name || '视频 #' + t.msg_id }}</strong>
            <small>{{ bytes(t.file_size) }} · {{ when(t.completed_at) }}</small>
          </div>
          <span class="pill" :class="t.status">{{ statuses[t.status] || t.status }}</span>
        </div>
        <div v-if="!d.recent?.length" class="empty">
          <CloudDownload />
          <span>还没有已入库的视频任务</span>
          <RouterLink to="/sources" class="button primary">添加订阅源</RouterLink>
        </div>
      </section>

      <div class="stack">
        <section class="panel stack">
          <h2 class="heading-with-icon"><HardDrive />存储空间</h2>
          <div v-for="v in d.volumes" :key="v.path" class="volume">
            <div class="row split">
              <strong class="row mono"><HardDrive />{{ v.path }}</strong>
              <span class="pill" :class="v.warning ? 'failed' : ''">{{ percent(v.total - v.free, v.total) }}%</span>
            </div>
            <progress :class="{ low: v.warning }" :value="percent(v.total - v.free, v.total)" max="100" />
            <small :class="{ danger: v.warning }">可用 {{ bytes(v.free) }} · 共 {{ bytes(v.total) }}</small>
          </div>
          <small v-if="!d.volumes?.length">在系统设置中指定下载目录后可实时查看容量。</small>
        </section>

        <section class="panel">
          <div class="row split" style="margin-bottom:8px">
            <h2 class="heading-with-icon"><Radio />轮询延迟</h2>
            <RouterLink class="link" to="/sources">管理<ArrowUpRight /></RouterLink>
          </div>
          <div v-for="s in d.sources" :key="s.id" class="record">
            <span class="grow clip" :title="s.title">{{ s.title }}</span>
            <span class="pill" :class="s.enabled && s.auto_watch && s.last_polled_at ? 'completed' : ''" :title="when(s.last_polled_at)">
              {{ !s.enabled || !s.auto_watch ? '未监听' : s.last_polled_at ? duration(s.actual_poll_lag_sec) : '待检查' }}
            </span>
          </div>
          <small v-if="!d.sources?.length">还没有启用自动监听的订阅源。</small>
        </section>
      </div>
    </div>
  </template>
</template>
