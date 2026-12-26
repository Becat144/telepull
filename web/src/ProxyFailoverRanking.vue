<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  Activity, ArrowDown, ArrowUp, Award, Gauge, Network, Plus, RefreshCw, Trash2,
} from 'lucide-vue-next'
import { api, bytes, post, put, run, when } from './api'
import type {
  ProxyFailoverConfig, ProxyFailoverEvent, ProxyNodeItem, ProxyRankingView,
} from './models'

defineProps<{ nodes: ProxyNodeItem[]; activeNodeId?: string }>()

const loading = ref(true)
const failover = ref<ProxyFailoverConfig>({
  enabled: false, candidate_node_ids: [], failure_threshold: 3, cooldown_sec: 600,
  auto_failback: true, last_switch_at: 0, last_reason: '',
})
const events = ref<ProxyFailoverEvent[]>([])
const ranking = ref<ProxyRankingView>({
  enabled: false, auto_apply: false, monthly_budget_mb: 500, used_budget_bytes: 0, interval_min: 30, scores: [],
})
const candidatePick = ref('')
const busy = ref<Record<string, boolean>>({})

const budgetUsedPct = computed(() => {
  const budgetMb = Number(ranking.value?.monthly_budget_mb) || 0
  const usedBytes = Number(ranking.value?.used_budget_bytes) || 0
  const total = budgetMb * 1048576
  if (!total) return 0
  return Math.min(100, Math.max(0, Math.round((usedBytes / total) * 100)))
})

const budgetExhausted = computed(() => {
  const budgetMb = Number(ranking.value?.monthly_budget_mb) || 0
  const usedBytes = Number(ranking.value?.used_budget_bytes) || 0
  return budgetMb > 0 && usedBytes >= budgetMb * 1048576
})

function nodeLabel(id: string) {
  const found = (ranking.value.scores || []).find(s => s.node_id === id)
  return found?.name || `节点 ${id.slice(0, 8)}`
}
function eventTime(ev: ProxyFailoverEvent) {
  return when(ev.created_at || ev.at || ev.timestamp)
}
function scoreNum(s: ProxyRankingView['scores'][number]) {
  return (Number(s.score ?? s.total_score) || 0).toFixed(1)
}
function pctText(v?: number) {
  if (v == null) return '—'
  const n = Number(v)
  if (!Number.isFinite(n)) return '—'
  return `${(n <= 1 ? n * 100 : n).toFixed(1)}%`
}

async function loadAll(silent = false) {
  const work = async () => {
    const [f, ev, rk] = await Promise.all([
      api<ProxyFailoverConfig>('proxy/failover'),
      api<{ items: ProxyFailoverEvent[] }>('proxy/failover/events'),
      api<ProxyRankingView>('proxy/ranking'),
    ])
    failover.value = { ...f, candidate_node_ids: f.candidate_node_ids || [] }
    events.value = ev.items || []
    ranking.value = { ...rk, scores: rk?.scores || [] }
  }
  if (silent) {
    try { await work() } catch { /* 静默 */ }
  } else {
    loading.value = true
    await run(work)
    loading.value = false
  }
}

function addCandidate() {
  if (!candidatePick.value) return
  if (!failover.value.candidate_node_ids.includes(candidatePick.value)) {
    failover.value.candidate_node_ids.push(candidatePick.value)
  }
  candidatePick.value = ''
}

function moveCandidate(i: number, delta: number) {
  const j = i + delta
  if (j < 0 || j >= failover.value.candidate_node_ids.length) return
  const arr = [...failover.value.candidate_node_ids]
  const [x] = arr.splice(i, 1)
  arr.splice(j, 0, x)
  failover.value.candidate_node_ids = arr
}

async function saveFailover() {
  if (busy.value.failover) return
  busy.value.failover = true
  await run(async () => {
    failover.value = await put<ProxyFailoverConfig>('proxy/failover', {
      enabled: failover.value.enabled,
      candidate_node_ids: failover.value.candidate_node_ids,
      failure_threshold: Math.max(1, Math.floor(Number(failover.value.failure_threshold) || 3)),
      cooldown_sec: Math.max(60, Math.floor(Number(failover.value.cooldown_sec) || 600)),
      auto_failback: failover.value.auto_failback,
    })
    failover.value.candidate_node_ids = failover.value.candidate_node_ids || []
  }, '代理自动切换策略已保存')
  busy.value.failover = false
}

async function saveRanking() {
  if (busy.value.ranking) return
  busy.value.ranking = true
  await run(async () => {
    ranking.value = await put<ProxyRankingView>('proxy/ranking', {
      enabled: ranking.value.enabled,
      auto_apply: ranking.value.auto_apply,
      monthly_budget_mb: Math.max(0, Math.floor(Number(ranking.value.monthly_budget_mb) || 0)),
      interval_min: Math.max(5, Math.floor(Number(ranking.value.interval_min) || 30)),
    })
  }, '代理自动优选设置已保存')
  busy.value.ranking = false
}

async function probeRanking(speedTest: boolean) {
  if (busy.value.probe) return
  busy.value.probe = true
  await run(async () => {
    ranking.value = await post<ProxyRankingView>('proxy/ranking/probe', { speed_test: speedTest })
  }, speedTest ? '轻量测活与限量测速已启动，评分稍后更新' : '节点轻量测活已启动，评分稍后更新')
  window.setTimeout(() => { void loadAll(true) }, 4000)
}

onMounted(() => { void loadAll() })
</script>

<template>
  <div class="px-card failover-ranking-card stack">
    <header class="px-card-head">
      <span class="px-card-title"><Network />代理自动切换与优选</span>
      <button type="button" class="px-pill-btn" :disabled="loading" @click="loadAll()">
        <RefreshCw :class="{ 'proxy-spin': loading }" />刷新
      </button>
    </header>

    <!-- #41 代理自动切换 -->
    <section class="inset stack tight fo-section">
      <div class="row split wrap">
        <strong>故障自动切换（仅内置代理模式生效）</strong>
        <label class="check"><input v-model="failover.enabled" type="checkbox">启用自动切换</label>
      </div>
      <small>连续达到阈值次数的独立连接失败才会触发切换，限流、验证码与单消息失败不触发；手动固定节点优先。外部代理模式仅告警不自动切。</small>

      <div class="grid3">
        <label>连续失败阈值（次）
          <input v-model.number="failover.failure_threshold" type="number" min="1" max="20">
        </label>
        <label>切换冷却时间（秒）
          <input v-model.number="failover.cooldown_sec" type="number" min="60" step="30">
        </label>
        <div class="stack tight">
          <small>自动回切</small>
          <label class="check"><input v-model="failover.auto_failback" type="checkbox">主节点恢复健康后自动回切</label>
        </div>
      </div>

      <div class="stack tight">
        <small>有序备用节点（按列表顺序尝试切换）</small>
        <div class="row gap-8">
          <select v-model="candidatePick" class="grow">
            <option value="" disabled>选择备用代理节点…</option>
            <option v-for="n in nodes" :key="n.id" :value="n.id">{{ n.name }}（{{ n.protocol }} · {{ n.server }}:{{ n.port }}）</option>
          </select>
          <button type="button" :disabled="!candidatePick" @click="addCandidate"><Plus />添加</button>
        </div>
        <div v-if="failover.candidate_node_ids.length" class="candidate-list">
          <div v-for="(id, i) in failover.candidate_node_ids" :key="id" class="row split candidate-row">
            <div class="row gap-8 min-w-0">
              <span class="pill">备 {{ i + 1 }}</span>
              <span class="clip">{{ nodeLabel(id) }}</span>
            </div>
            <div class="row gap-4">
              <button type="button" class="icon" :disabled="i === 0" @click="moveCandidate(i, -1)"><ArrowUp /></button>
              <button type="button" class="icon" :disabled="i === failover.candidate_node_ids.length - 1" @click="moveCandidate(i, 1)"><ArrowDown /></button>
              <button type="button" class="icon btn-danger" @click="failover.candidate_node_ids = failover.candidate_node_ids.filter(x => x !== id)"><Trash2 /></button>
            </div>
          </div>
        </div>
        <small v-else class="muted">尚未添加备用节点。</small>
      </div>

      <div class="row split wrap">
        <small v-if="failover.last_switch_at" class="muted">上次切换：{{ when(failover.last_switch_at) }} · {{ failover.last_reason || '自动切换' }}</small>
        <button type="button" class="primary" :disabled="busy.failover" @click="saveFailover">
          {{ busy.failover ? '保存中…' : '保存自动切换' }}
        </button>
      </div>

      <details class="disclosure-inline">
        <summary><span>故障切换事件日志（{{ events.length }}）</span></summary>
        <div class="stack tight event-list">
          <div v-for="(ev, i) in events.slice(0, 20)" :key="ev.id || i" class="event-row">
            <div class="row gap-6 wrap">
              <span class="pill" :class="ev.success === false ? 'failed' : 'info'">{{ ev.kind || ev.type || (ev.success === false ? '失败' : '切换') }}</span>
              <small class="mono">{{ ev.from_node || nodeLabel(ev.from_node_id || '') }} → {{ ev.to_node || nodeLabel(ev.to_node_id || '') }}</small>
            </div>
            <div class="row split">
              <small>{{ ev.reason || ev.message || ev.error_code }}</small>
              <small class="muted">{{ eventTime(ev) }}</small>
            </div>
          </div>
          <small v-if="!events.length" class="muted">暂无切换事件。</small>
        </div>
      </details>
    </section>

    <!-- #42 代理自动优选 -->
    <section class="inset stack tight rk-section">
      <div class="row split wrap">
        <strong>节点自动优选评分</strong>
        <div class="row gap-12 wrap">
          <label class="check"><input v-model="ranking.enabled" type="checkbox">定时轻量测活</label>
          <label class="check"><input v-model="ranking.auto_apply" type="checkbox">领先自动应用</label>
        </div>
      </div>
      <small>评分权重 = 近 24h 成功率 50% + 延迟（RTT 倒数）30% + 实测吞吐量 20%。开启“领先自动应用”需连续两轮领先至少 15 分才触发切换。</small>

      <div class="grid3">
        <label>每月探测流量预算（MB，0 为不限）
          <input v-model.number="ranking.monthly_budget_mb" type="number" min="0" step="50">
        </label>
        <label>测活间隔（分钟）
          <input v-model.number="ranking.interval_min" type="number" min="5" step="5">
        </label>
        <div class="stack tight budget-box">
          <div class="row split"><small>本月已用探测流量</small><small>{{ bytes(ranking.used_budget_bytes) }}（{{ budgetUsedPct }}%）</small></div>
          <progress :value="budgetUsedPct" max="100" :class="{ low: budgetUsedPct >= 90 }" />
          <small v-if="budgetExhausted" class="warning">预算已用尽：暂停吞吐探测，仍可轻量测活。</small>
        </div>
      </div>

      <div class="row split wrap">
        <button type="button" class="primary" :disabled="busy.ranking" @click="saveRanking">
          {{ busy.ranking ? '保存中…' : '保存优选设置' }}
        </button>
        <div class="row gap-8">
          <button type="button" :disabled="busy.probe" @click="probeRanking(false)">
            <Activity />立即轻量测活
          </button>
          <button type="button" :disabled="busy.probe" @click="probeRanking(true)">
            <Gauge />{{ busy.probe ? '探测中…' : '立即探测评分（含测速）' }}
          </button>
        </div>
      </div>

      <div v-if="ranking.scores?.length" class="score-table-wrap">
        <table class="score-table">
          <thead>
            <tr>
              <th>节点</th>
              <th>综合分</th>
              <th>成功率 (50%)</th>
              <th>延迟 (30%)</th>
              <th>吞吐 (20%)</th>
              <th>备注</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="s in [...ranking.scores].sort((a, b) => (b.score ?? 0) - (a.score ?? 0))" :key="s.node_id">
              <td>
                <div class="row gap-6 wrap">
                  <strong>{{ s.name || nodeLabel(s.node_id) }}</strong>
                  <span v-if="s.active || s.node_id === activeNodeId" class="pill completed">当前</span>
                  <span v-else-if="s.recommended" class="pill vip"><Award />推荐</span>
                </div>
                <small class="muted">{{ s.protocol }}<span v-if="s.server"> · {{ s.server }}</span></small>
              </td>
              <td><b class="mono score-val">{{ scoreNum(s) }}</b></td>
              <td class="mono">{{ pctText(s.success_rate) }}<small v-if="s.reliability_score != null" class="muted"> ({{ Number(s.reliability_score).toFixed(0) }})</small></td>
              <td class="mono">{{ s.rtt_ms ? s.rtt_ms + ' ms' : '—' }}<small v-if="s.latency_score != null" class="muted"> ({{ Number(s.latency_score).toFixed(0) }})</small></td>
              <td class="mono">
                {{ s.probe_bps || s.observed_bps ? (Math.round((s.probe_bps || s.observed_bps || 0) / 1024 / 1024 * 10) / 10 + ' MB/s') : '—' }}
              </td>
              <td>
                <span v-if="s.insufficient_data || s.insufficient" class="pill warn">样本不足</span>
                <small v-else class="muted">{{ s.reason || `${s.samples || s.sample_count || 0} 次样本` }}</small>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <small v-else class="muted">暂无评分数据，点击上方「立即轻量测活」生成节点评分。</small>
    </section>
  </div>
</template>

<style scoped>
.failover-ranking-card { flex-direction: column; align-items: stretch; }
.fo-section, .rk-section { padding: 14px 16px; }
.grid3 { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
.candidate-list { display: flex; flex-direction: column; gap: 4px; }
.candidate-row { padding: 4px 6px; border-radius: 8px; background: var(--panel); }
.event-list { margin-top: 8px; max-height: 260px; overflow-y: auto; }
.event-row { padding: 6px 0; border-bottom: 0.5px solid var(--edge); }
.budget-box { justify-content: center; }
progress { width: 100%; height: 8px; }
.score-table-wrap { overflow-x: auto; border: 0.5px solid var(--edge); border-radius: var(--radius-sm); }
.score-table { width: 100%; border-collapse: collapse; font-size: 13px; min-width: 640px; background: var(--panel); }
.score-table th, .score-table td { padding: 8px 10px; text-align: left; border-bottom: 0.5px solid var(--edge); }
.score-table th { background: var(--soft); font-size: 12px; color: var(--muted); }
.score-table tr:last-child td { border-bottom: none; }
.score-val { font-size: 15px; color: var(--blue); }
@media (max-width: 800px) { .grid3 { grid-template-columns: minmax(0, 1fr); } }
</style>
