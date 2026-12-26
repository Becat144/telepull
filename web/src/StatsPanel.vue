<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { BarChart3, CloudDownload, CloudUpload, Download, RefreshCw, Trophy } from 'lucide-vue-next'
import { api, bytes, errorText, notify, query, rate } from './api'
import type { StatsBucketPoint, StatsResponse } from './models'

const bucket = ref<'day' | 'week' | 'month'>('day')
const sourceId = ref('')
const data = ref<StatsResponse>()
const loading = ref(false)
const metric = ref<'bytes' | 'files'>('bytes')

function rangeFor(b: 'day' | 'week' | 'month') {
  const now = new Date()
  const end = new Date(now)
  end.setHours(23, 59, 59, 0)
  const start = new Date(now)
  if (b === 'day') start.setDate(start.getDate() - 13)
  else if (b === 'week') start.setDate(start.getDate() - 7 * 11)
  else start.setMonth(start.getMonth() - 11, 1)
  start.setHours(0, 0, 0, 0)
  return { from: Math.floor(start.getTime() / 1000), to: Math.floor(end.getTime() / 1000) }
}

async function loadStats() {
  loading.value = true
  try {
    const range = rangeFor(bucket.value)
    const res = await api<StatsResponse>('stats' + query({
      from: range.from,
      to: range.to,
      bucket: bucket.value,
      source_id: sourceId.value || 0,
    }))
    data.value = res
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    loading.value = false
  }
}

watch([bucket, sourceId], () => { void loadStats() })
onMounted(loadStats)

const summary = computed(() => data.value?.summary)
const successPct = computed(() => {
  const s = summary.value
  if (!s) return 0
  if (s.success_count + s.fail_count === 0) return 0
  const r = s.success_rate ?? 0
  return Math.min(100, Math.max(0, r <= 1 ? r * 100 : r))
})
const failPct = computed(() => Math.max(0, 100 - successPct.value))

function bucketLabel(p: StatsBucketPoint) {
  if (p.label || p.date) return p.label || p.date || ''
  const ts = p.bucket_start || p.start
  if (!ts) return ''
  const d = new Date(ts * 1000)
  return bucket.value === 'month' ? `${d.getMonth() + 1}月` : `${d.getMonth() + 1}/${d.getDate()}`
}

const series = computed(() => data.value?.series || [])
const maxVal = computed(() => {
  if (metric.value === 'files') return Math.max(1, ...series.value.map(s => s.ingested_files || 0))
  return Math.max(1, ...series.value.map(s => s.ingested_bytes || 0))
})
const chartHeight = 140
const bars = computed(() => {
  const list = series.value
  const slot = 600 / Math.max(list.length, 1)
  const barW = Math.max(3, Math.min(38, slot * 0.62))
  return list.map((p, i) => {
    const v = metric.value === 'files' ? p.ingested_files : p.ingested_bytes
    const h = (v / maxVal.value) * (chartHeight - 24)
    const x = i * slot + (slot - barW) / 2
    return { x, y: chartHeight - h, w: barW, h, p }
  })
})

function sourceName(s: { title?: string; source_title?: string; source_id: number }) {
  return s.title || s.source_title || ('来源 #' + s.source_id)
}
const topSources = computed(() => {
  const list = data.value?.top_sources || []
  const maxB = Math.max(1, ...list.map(s => s.ingested_bytes || s.bytes || 0))
  return list.slice(0, 8).map(s => {
    const b = s.ingested_bytes || s.bytes || 0
    return { ...s, label: sourceName(s), bytes: b, files: s.ingested_files || s.files || 0, pct: Math.round((b / maxB) * 100) }
  })
})
const coverageText = computed(() => data.value?.coverage_start ? new Date(data.value.coverage_start * 1000).toLocaleDateString('zh-CN') : '')
</script>

<template>
  <section class="panel stats-panel stack">
    <div class="panel-head flex-wrap">
      <h2 class="heading-with-icon"><BarChart3 />下载数据统计</h2>
      <div class="row gap-8 flex-wrap">
        <nav class="tabs" aria-label="统计粒度">
          <button type="button" :class="{ chosen: bucket === 'day' }" @click="bucket = 'day'">按日</button>
          <button type="button" :class="{ chosen: bucket === 'week' }" @click="bucket = 'week'">按周</button>
          <button type="button" :class="{ chosen: bucket === 'month' }" @click="bucket = 'month'">按月</button>
        </nav>
        <button type="button" class="icon" title="刷新统计" aria-label="刷新统计" :disabled="loading" @click="loadStats">
          <RefreshCw />
        </button>
      </div>
    </div>

    <div class="stats-kpis">
      <div class="stat-tile">
        <small><Download />新入库文件</small>
        <b>{{ summary?.ingested_files ?? 0 }} <em>个</em></b>
        <span>有效容量 {{ bytes(summary?.ingested_bytes || 0) }}</span>
      </div>
      <div class="stat-tile">
        <small><CloudDownload />传输流量估计</small>
        <b>{{ bytes(summary?.transfer_download_bytes || 0) }}</b>
        <span class="row gap-8">
          <span>下行 {{ bytes(summary?.transfer_download_bytes || 0) }}</span>
          <span>上行 {{ bytes(summary?.transfer_upload_bytes || 0) }}</span>
        </span>
      </div>
      <div class="stat-tile">
        <small><CloudUpload />成功率</small>
        <b>{{ successPct.toFixed(1) }}<em>%</em></b>
        <span>成功 {{ summary?.success_count || 0 }} · 失败 {{ summary?.fail_count || 0 }}</span>
      </div>
      <div class="stat-tile">
        <small>平均速率</small>
        <b class="speed-val">{{ rate(summary?.avg_bps || 0) }}</b>
        <span>失败占比 {{ failPct.toFixed(1) }}%</span>
      </div>
    </div>

    <div class="chart-toolbar row split flex-wrap gap-8">
      <div class="row gap-8 align-center">
        <label class="check">
          <input type="radio" value="bytes" v-model="metric">入库容量
        </label>
        <label class="check">
          <input type="radio" value="files" v-model="metric">入库数量
        </label>
      </div>
      <small class="muted">
        <template v-if="coverageText">历史统计覆盖自 {{ coverageText }} 起</template>
      </small>
    </div>

    <div v-if="series.length" class="chart-wrap">
      <svg viewBox="0 0 600 170" preserveAspectRatio="none" role="img" aria-label="入库趋势图" class="trend-svg">
        <line x1="0" :y1="chartHeight" x2="600" :y2="chartHeight" stroke="var(--edge-strong)" stroke-width="1" />
        <g v-for="(b, i) in bars" :key="i">
          <rect :x="b.x" :y="b.y" :width="b.w" :height="Math.max(1, b.h)" rx="3" fill="var(--solid)" opacity="0.85">
            <title>{{ bucketLabel(b.p) }}：{{ metric === 'files' ? b.p.ingested_files + ' 个文件' : bytes(b.p.ingested_bytes) }}</title>
          </rect>
        </g>
      </svg>
      <div class="chart-x-labels">
        <small v-for="(p, i) in series" :key="i" class="clip">{{ bucketLabel(p) }}</small>
      </div>
    </div>
    <div v-else class="empty stats-empty"><span>所选周期内还没有入库统计数据</span></div>

    <div class="leaderboard">
      <div class="row split">
        <strong class="row gap-6 lb-title"><Trophy />频道入库排行</strong>
        <select v-model="sourceId" class="source-filter" aria-label="按订阅源筛选统计">
          <option value="">全部来源</option>
          <option v-for="s in topSources" :key="s.source_id" :value="s.source_id">{{ s.label }}</option>
        </select>
      </div>
      <div v-if="topSources.length" class="rank-list stack tight">
        <div v-for="(s, i) in topSources" :key="s.source_id" class="rank-row">
          <span class="rank-no" :class="{ top: i < 3 }">{{ i + 1 }}</span>
          <div class="grow">
            <div class="row split">
              <span class="clip">{{ s.label }}</span>
              <small class="muted">{{ s.files }} 个 · {{ bytes(s.bytes) }}</small>
            </div>
            <div class="rank-bar-track"><i :style="{ width: s.pct + '%' }" /></div>
          </div>
        </div>
      </div>
      <p v-else class="muted">暂无来源排行数据。</p>
    </div>
  </section>
</template>

<style scoped>
.stats-panel { margin-top: 16px; gap: 14px }
.stat-tile {
  background: var(--soft); border: 0.5px solid var(--edge); border-radius: var(--radius-md);
  padding: 10px 12px; display: flex; flex-direction: column; gap: 4px;
}
.stat-tile small { display: flex; align-items: center; gap: 5px; color: var(--muted); font-size: 12px }
.stat-tile small :deep(svg) { width: 13px; height: 13px }
.stat-tile b { font-size: 20px; font-weight: 650; letter-spacing: -0.02em }
.stat-tile b em { font-style: normal; font-size: 12px; font-weight: 400; color: var(--muted) }
.stat-tile span { font-size: 11.5px; color: var(--muted) }
.speed-val { font-size: 16px !important }
.stats-kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); gap: 10px }
.trend-svg { width: 100%; height: 145px; display: block; overflow: visible }
.chart-x-labels { display: flex; justify-content: space-between; gap: 2px }
.chart-x-labels small { flex: 1; text-align: center; font-size: 10px; color: var(--muted) }
.stats-empty { padding: 20px; min-height: 0 }
.lb-title :deep(svg) { width: 16px; height: 16px; color: var(--amber) }
.source-filter { min-height: 30px; font-size: 12px }
.rank-row { display: flex; align-items: center; gap: 10px; padding: 4px 0 }
.rank-no {
  width: 22px; height: 22px; border-radius: 7px; background: var(--soft); color: var(--muted);
  display: inline-flex; align-items: center; justify-content: center; font-size: 12px; flex: none;
}
.rank-no.top { background: var(--pale); color: var(--blue); font-weight: 600 }
.rank-bar-track { height: 4px; background: var(--subtle); border-radius: 99px; overflow: hidden; margin-top: 3px }
.rank-bar-track i { display: block; height: 100%; background: var(--solid); border-radius: 99px }
.align-center { align-items: center }
</style>
