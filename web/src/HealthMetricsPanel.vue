<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { Activity, Cpu, Gauge, HardDrive, RefreshCw, Save, Settings2, TriangleAlert } from 'lucide-vue-next'
import { api, bytes, errorText, notify, put, rate } from './api'
import type { HealthProcessMetrics, SystemHealthMetrics } from './models'

type ProcKey = 'main' | 'tdl' | 'proxy' | 'ffmpeg'
const procMeta: { key: ProcKey; label: string; desc: string }[] = [
  { key: 'main', label: '主程序 main', desc: 'Web 服务与调度核心' },
  { key: 'tdl', label: 'tdl 下载器', desc: 'Telegram 传输子进程' },
  { key: 'proxy', label: '代理内核', desc: '内置代理转发进程' },
  { key: 'ffmpeg', label: 'FFmpeg', desc: '封面/探测/转码进程' },
]

const metrics = ref<SystemHealthMetrics>()
const loading = ref(false)
const lastUpdated = ref('')
const cpuThreshold = ref(85)
const rssThreshold = ref(1024)
const showThresholdEditor = ref(false)
const savingThreshold = ref(false)
let timer: number | undefined
let firstLoad = true

async function loadHealth(silent = false) {
  if (!silent) loading.value = true
  try {
    const res = await api<SystemHealthMetrics>('health/metrics')
    metrics.value = res
    if (firstLoad || !showThresholdEditor.value) {
      cpuThreshold.value = res.thresholds?.cpu_percent ?? 85
      rssThreshold.value = res.thresholds?.rss_mb ?? 1024
    }
    firstLoad = false
    lastUpdated.value = new Date().toLocaleTimeString('zh-CN', { hour12: false })
  } catch (e) {
    if (!silent) notify(errorText(e), true)
  } finally {
    loading.value = false
  }
}

async function saveThresholds() {
  if (savingThreshold.value) return
  savingThreshold.value = true
  try {
    await put('health/thresholds', { cpu_percent: Number(cpuThreshold.value), rss_mb: Number(rssThreshold.value) })
    notify('健康告警阈值已保存')
    showThresholdEditor.value = false
    await loadHealth(true)
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    savingThreshold.value = false
  }
}

function proc(key: ProcKey): HealthProcessMetrics {
  const p = metrics.value?.processes?.[key]
  return {
    running: Boolean(p?.running),
    pid: Number(p?.pid) || 0,
    cpu_percent: Number(p?.cpu_percent) || 0,
    rss_bytes: Number(p?.rss_bytes) || 0,
    read_bps: Number(p?.read_bps) || 0,
    write_bps: Number(p?.write_bps) || 0,
  }
}

// 近 15 分钟趋势折线
const cpuPoints = computed(() => makePoints(p => p.cpu_percent || 0, 100))
const rssPoints = computed(() => {
  const s = metrics.value?.series || []
  const maxRss = Math.max(1, ...s.map(p => p.rss_bytes || 0))
  return makePoints(p => p.rss_bytes || 0, maxRss)
})
function makePoints(pick: (p: NonNullable<SystemHealthMetrics['series']>[number]) => number, max: number) {
  const s = metrics.value?.series || []
  if (s.length < 2) return ''
  const stepX = 560 / Math.max(1, s.length - 1)
  return s.map((p, i) => `${(i * stepX).toFixed(1)},${(54 - (pick(p) / max) * 50).toFixed(1)}`).join(' ')
}

const alerts = computed(() => metrics.value?.alerts || [])
onMounted(() => {
  void loadHealth()
  timer = window.setInterval(() => { if (!document.hidden) void loadHealth(true) }, 5000)
})
onUnmounted(() => { window.clearInterval(timer) })
</script>

<template>
  <section class="panel health-panel stack">
    <div class="panel-head flex-wrap">
      <h2 class="heading-with-icon"><Activity />系统健康监控</h2>
      <div class="row gap-8 flex-wrap">
        <span class="pill" :class="alerts.length ? 'failed' : 'completed'">
          {{ alerts.length ? alerts.length + ' 项告警中' : '运行状态正常' }}
        </span>
        <small v-if="lastUpdated" class="muted">更新于 {{ lastUpdated }}</small>
        <button type="button" class="icon" title="调整告警阈值" aria-label="调整告警阈值" @click="showThresholdEditor = !showThresholdEditor">
          <Settings2 />
        </button>
        <button type="button" class="icon" title="立即刷新" aria-label="立即刷新" :disabled="loading" @click="loadHealth()">
          <RefreshCw />
        </button>
      </div>
    </div>

    <div v-if="alerts.length" class="notice warn alert-list stack tight">
      <div v-for="(a, i) in alerts" :key="i" class="row gap-8 alert-row">
        <TriangleAlert /> <span>{{ a }}</span>
      </div>
    </div>

    <div v-if="showThresholdEditor" class="inset row gap-12 flex-wrap threshold-bar">
      <label class="threshold-field">CPU 告警阈值（%）
        <input v-model.number="cpuThreshold" type="number" min="10" max="100">
      </label>
      <label class="threshold-field">单进程内存告警阈值（MB）
        <input v-model.number="rssThreshold" type="number" min="64" step="64">
      </label>
      <button type="button" class="primary" :disabled="savingThreshold" @click="saveThresholds">
        <Save />{{ savingThreshold ? '保存中…' : '保存阈值' }}
      </button>
    </div>

    <div class="proc-grid">
      <article v-for="p in procMeta" :key="p.key" class="proc-card">
        <div class="row split">
          <strong>{{ p.label }}</strong>
          <span class="pill" :class="proc(p.key).running ? 'completed' : 'paused'">
            {{ proc(p.key).running ? '运行中' : '未运行' }}
          </span>
        </div>
        <small class="muted">{{ p.desc }}<template v-if="proc(p.key).pid"> · PID {{ proc(p.key).pid }}</template></small>
        <div class="proc-metrics">
          <div><small><Cpu />CPU</small><b :class="{ danger: proc(p.key).cpu_percent > cpuThreshold }">{{ proc(p.key).cpu_percent.toFixed(1) }}%</b></div>
          <div><small><Gauge />内存 RSS</small><b :class="{ danger: proc(p.key).rss_bytes / 1048576 > rssThreshold }">{{ bytes(proc(p.key).rss_bytes) }}</b></div>
        </div>
        <small class="io-line">
          <HardDrive /> 读 {{ rate(proc(p.key).read_bps) }} · 写 {{ rate(proc(p.key).write_bps) }}
        </small>
      </article>
    </div>

    <div class="spark-box stack tight">
      <div class="row split">
        <small class="muted">近 15 分钟资源趋势</small>
        <div class="row gap-12 legend">
          <span><i class="dot cpu-dot" />主进程 CPU%</span>
          <span><i class="dot rss-dot" />主进程内存占用</span>
        </div>
      </div>
      <svg v-if="cpuPoints || rssPoints" viewBox="0 0 560 58" preserveAspectRatio="none" class="spark-svg">
        <polyline :points="cpuPoints" fill="none" stroke="#0071e3" stroke-width="2" vector-effect="non-scaling-stroke" />
        <polyline :points="rssPoints" fill="none" stroke="#34c759" stroke-width="2" vector-effect="non-scaling-stroke" />
      </svg>
      <div v-else class="spark-placeholder">正在积累采样数据（每 5 秒采样一次，环形保留 15 分钟）…</div>
    </div>
  </section>
</template>

<style scoped>
.health-panel { margin-top: 16px; gap: 12px }
.proc-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(210px, 1fr)); gap: 10px }
.proc-card {
  background: var(--soft); border: 0.5px solid var(--edge); border-radius: var(--radius-md);
  padding: 11px 13px; display: flex; flex-direction: column; gap: 6px; font-size: 13px;
}
.proc-metrics { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; margin-top: 4px }
.proc-metrics small { display: flex; align-items: center; gap: 4px; color: var(--muted); font-size: 11px }
.proc-metrics small :deep(svg) { width: 12px; height: 12px }
.proc-metrics b { font-size: 17px; font-weight: 650 }
.io-line { font-size: 11.5px; color: var(--muted); display: flex; align-items: center; gap: 4px }
.io-line svg { width: 12px; height: 12px }
.alert-list { background: var(--cream); color: var(--amber); border-color: color-mix(in srgb, var(--amber) 20%, transparent) }
.alert-row { gap: 6px }
.alert-row svg { width: 15px; height: 15px; flex: none }
.threshold-field { display: flex; flex-direction: column; gap: 4px; font-size: 12px }
.threshold-field input { width: 150px }
.legend { font-size: 11px; color: var(--muted); align-items: center }
.legend span { display: inline-flex; align-items: center; gap: 4px }
.dot { width: 8px; height: 8px; border-radius: 50%; display: inline-block }
.cpu-dot { background: #0071e3 }
.rss-dot { background: #34c759 }
.spark-svg { width: 100%; height: 58px; display: block; background: var(--soft); border-radius: 8px; padding: 2px 0 }
.spark-placeholder { font-size: 11.5px; color: var(--muted); padding: 8px 10px; background: var(--soft); border-radius: 8px }
</style>
