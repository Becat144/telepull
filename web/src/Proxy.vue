<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import {
  Activity, ArrowDown, ArrowRight, Calendar, Cpu, Database, Download, Eye, EyeOff,
  Gauge, Globe, HardDrive, Layers, MapPin, MemoryStick, Network, RefreshCw,
  RotateCcw, Rss, Server, Sliders, Wifi, Zap,
} from 'lucide-vue-next'
import './proxy.css'
import { bytes, dashboard, duration, errorText, live, rate, refresh, repeat, run, speed, when } from './api'
import type { ProxyMode, ProxyNodeItem, ProxyNodeTestResult, ProxyStatus, SpeedTest } from './models'
import {
  countryFlag, formatExpireDate, getProxyIPInfo, getProxyStatus, listProxyNodes,
  listProxySubscriptions, mbps, protocolLabel, proxyModeLabel, proxyStateMeta, retryProxy,
  runProxySiteTest, runProxySpeedtest, selectProxyNode, setProxyMode, testProxyNode,
  type ProxyIPInfo, type ProxyStatusEx, type ProxySubscriptionItem, type SiteTestResult, type SiteTestTargetId,
} from './proxyApi'
import ProxyBuiltin from './ProxyBuiltin.vue'
import ProxyExternal from './ProxyExternal.vue'
import ProxySpeedResult from './ProxySpeedResult.vue'
import ProxyFailoverRanking from './ProxyFailoverRanking.vue'

const props = defineProps<{ wizard?: boolean }>()
const emit = defineEmits<{ next: [] }>()

const status = ref<ProxyStatusEx>()
const selectedMode = ref<ProxyMode>('direct')
const builtin = ref<InstanceType<typeof ProxyBuiltin>>()
const externalCard = ref<HTMLElement>()
const loading = ref(false)
const busy = ref(false)
const speeding = ref(false)
const retrying = ref(false)
const speedResult = ref<SpeedTest>()
const loadError = ref('')

const nodes = ref<ProxyNodeItem[]>([])
const subscriptions = ref<ProxySubscriptionItem[]>([])
const quickSource = ref('all')
const quickTesting = ref(false)
const nodeResults = reactive<Record<string, ProxyNodeTestResult>>({})

// 实时流量采样缓冲区（仅记录真实遥测速率，绝不伪造数据）
const MAX_SAMPLES = 30
const speedSamples = ref<number[]>([])

// 网站连通性测试状态
const siteTargets: { id: SiteTestTargetId; name: string }[] = [
  { id: 'telegram', name: 'Telegram' },
  { id: 'telegram_api', name: 'Telegram API' },
  { id: 'google', name: 'Google' },
  { id: 'github', name: 'GitHub' },
]
const siteResults = reactive<Partial<Record<SiteTestTargetId, SiteTestResult>>>({})
const siteTesting = reactive<Partial<Record<SiteTestTargetId, boolean>>>({})
const testingAllSites = ref(false)

// 出口 IP 信息状态
const ipInfo = ref<ProxyIPInfo>()
const ipLoading = ref(false)
const revealIP = ref(false)

const nowSec = ref(Math.floor(Date.now() / 1000))
repeat(() => { nowSec.value = Math.floor(Date.now() / 1000) }, 1000)

let pollTimer: number | undefined
let sequence = 0
let ipSequence = 0
const modes = [
  { value: 'builtin', icon: Cpu },
  { value: 'external', icon: Globe },
  { value: 'direct', icon: Wifi },
] as const

const locked = computed(() => busy.value || speeding.value || loading.value)
const currentSpeed = computed(() => speed.value || dashboard.value?.speed_bps || 0)
const activeDownloads = computed(() => {
  if (live.value.size > 0) return live.value.size
  return dashboard.value?.counts?.downloading || 0
})

// 采样真实下载速度
repeat(() => {
  if (props.wizard) return
  const next = [...speedSamples.value, currentSpeed.value]
  if (next.length > MAX_SAMPLES) next.shift()
  speedSamples.value = next
}, 2000)

const missingCore = computed(() => {
  const s = status.value
  if (!s) return false
  return s.last_error_code === 'CORE_MISSING' || (!s.available && s.state === 'disabled')
})

const stateMeta = computed(() => proxyStateMeta(status.value?.state, !missingCore.value))
const activeNode = computed(() =>
  nodes.value.find(n => n.id === status.value?.active_node_id) || status.value?.active_node,
)
const retryLeft = computed(() => Math.max(0, (status.value?.next_retry_at || 0) - nowSec.value))

// 顶部订阅概览：优先当前活动节点所属订阅，其次有流量信息的订阅
const primarySub = computed<ProxySubscriptionItem | undefined>(() => {
  const activeSubId = activeNode.value?.subscription_id
  if (activeSubId) {
    const found = subscriptions.value.find(s => s.id === activeSubId)
    if (found) return found
  }
  return subscriptions.value.find(s => s.user_info) || subscriptions.value[0]
})

const primaryUsage = computed(() => {
  const info = primarySub.value?.user_info
  if (!info) return null
  const used = Math.max(0, (info.upload || 0) + (info.download || 0))
  const total = Math.max(0, info.total || 0)
  const pct = total > 0 ? Math.min(100, Math.round((used * 100) / total)) : 0
  return { used, total, pct, expire: info.expire }
})

const quickFilteredNodes = computed(() => {
  if (quickSource.value === 'all') return nodes.value
  if (quickSource.value === 'manual') return nodes.value.filter(n => !n.subscription_id)
  return nodes.value.filter(n => n.subscription_id === quickSource.value)
})

const quickSelectedNodeId = computed(() => {
  const id = status.value?.active_node_id
  return id && quickFilteredNodes.value.some(n => n.id === id) ? id : ''
})

const activeNodeTest = computed(() => {
  const id = status.value?.active_node_id
  return id ? nodeResults[id] : undefined
})

const activeLatencyBadge = computed(() => {
  const res = activeNodeTest.value
  if (!res) return { text: '—', cls: '' }
  if (!res.dc_ok || !res.proxy_ok || res.error_message || res.error_code) return { text: '异常', cls: 'is-bad' }
  if (res.rtt_ms <= 250) return { text: String(res.rtt_ms), cls: 'is-good' }
  if (res.rtt_ms <= 600) return { text: String(res.rtt_ms), cls: 'is-warn' }
  return { text: String(res.rtt_ms), cls: 'is-bad' }
})

const modeDescription = computed(() => {
  switch (selectedMode.value) {
    case 'builtin':
      return '使用内置 sing-box 核心按所选节点代理 Telegram 与媒体下载流量，支持多协议与平滑热切换'
    case 'external':
      return '将 Telegram 与下载流量转发到外部代理服务（如本机或局域网 Clash / Mihomo SOCKS5 或 HTTP 端口）'
    default:
      return '使用 NAS 所在网络直接连接 Telegram，不使用任何代理节点'
  }
})

const runtimeStripClass = computed(() => {
  const s = status.value
  if (!s) return ''
  if (s.mode === 'builtin') {
    if (s.state === 'running') return 'is-ok'
    if (s.state === 'failed' || missingCore.value) return 'is-bad'
    return 'is-warn'
  }
  if (s.mode === 'external') return s.external_host ? 'is-ok' : 'is-warn'
  return ''
})

// 平滑 SVG 贝塞尔流量图路径
const chartGeometry = computed(() => {
  const w = 600
  const h = 112
  const padY = 10
  const pts = speedSamples.value.length >= 2 ? speedSamples.value : [currentSpeed.value, currentSpeed.value]
  const rawMax = Math.max(...pts, 0)
  const maxVal = rawMax > 0 ? rawMax * 1.18 : 1024
  const stepX = w / Math.max(1, pts.length - 1)
  const coords = pts.map((v, idx) => ({
    x: idx * stepX,
    y: h - padY - (Math.max(0, v) / maxVal) * (h - padY * 2),
  }))

  let line = `M ${coords[0].x.toFixed(1)} ${coords[0].y.toFixed(1)}`
  for (let i = 0; i < coords.length - 1; i++) {
    const p0 = coords[i]
    const p1 = coords[i + 1]
    const cx = ((p0.x + p1.x) / 2).toFixed(1)
    line += ` C ${cx} ${p0.y.toFixed(1)}, ${cx} ${p1.y.toFixed(1)}, ${p1.x.toFixed(1)} ${p1.y.toFixed(1)}`
  }
  const area = `${line} L ${coords[coords.length - 1].x.toFixed(1)} ${h} L 0 ${h} Z`
  return { line, area, maxVal, midVal: maxVal / 2, rawMax }
})

function schedulePoll() {
  window.clearTimeout(pollTimer)
  const s = status.value
  if (s?.mode === 'builtin' && ['starting', 'switching', 'stopping', 'backoff'].includes(s.state)) {
    pollTimer = window.setTimeout(fetchStatus, 3000)
  }
}

// 节点和订阅写入后，运行中的核心可能仍报告上一次启动时的版本。
function syncRevision(revision: number) {
  if (status.value && revision > status.value.revision) status.value.revision = revision
}

async function loadCatalogSummary() {
  if (props.wizard) return
  await Promise.all([
    run(async () => {
      const res = await listProxyNodes()
      nodes.value = res.items || []
      syncRevision(res.revision)
    }),
    run(async () => {
      const res = await listProxySubscriptions()
      subscriptions.value = res.items || []
      syncRevision(res.revision)
    }),
  ])
}

async function fetchStatus() {
  const request = ++sequence
  try {
    const next = await getProxyStatus()
    if (request !== sequence) return
    const previous = status.value
    if (!previous) selectedMode.value = next.mode || 'direct'
    if (previous?.mode !== next.mode || previous?.active_node_id !== next.active_node_id) speedResult.value = undefined
    status.value = next
    if (previous) syncRevision(previous.revision)
    loadError.value = ''
    // 未打开内置面板时也要取得目录的最新版本，以便直接保存其他连接方式。
    if (!builtin.value && selectedMode.value !== 'builtin' && (!previous || loading.value)) {
      await run(async () => syncRevision((await listProxySubscriptions()).revision))
    }
  } catch (e) {
    if (request === sequence) loadError.value = errorText(e)
  } finally {
    if (request === sequence) schedulePoll()
  }
}

async function fetchIPInfo(force = false) {
  if (props.wizard) return
  const req = ++ipSequence
  ipLoading.value = true
  try {
    const res = await getProxyIPInfo(force)
    if (req !== ipSequence) return
    ipInfo.value = res
  } catch (e) {
    if (req !== ipSequence) return
    ipInfo.value = { error: errorText(e), checked_at: Math.floor(Date.now() / 1000) }
  } finally {
    if (req === ipSequence) ipLoading.value = false
  }
}

async function reloadAll() {
  loading.value = true
  await Promise.all([
    fetchStatus(),
    builtin.value?.loadAll() ?? loadCatalogSummary(),
    run(refresh),
    fetchIPInfo(true),
  ])
  loading.value = false
}

onMounted(async () => {
  loading.value = true
  speedSamples.value = [currentSpeed.value, currentSpeed.value]
  await fetchStatus()
  if (!props.wizard) {
    void loadCatalogSummary()
    void fetchIPInfo(false)
  }
  loading.value = false
})

onUnmounted(() => {
  sequence++
  ipSequence++
  window.clearTimeout(pollTimer)
})

watch(() => [status.value?.mode, status.value?.active_node_id], (next, prev) => {
  if (!props.wizard && prev && (next[0] !== prev[0] || next[1] !== prev[1])) {
    void fetchIPInfo(false)
  }
})

function handleStatusUpdated(next: ProxyStatus) {
  sequence++
  const revision = status.value?.revision
  status.value = next
  if (revision) syncRevision(revision)
  selectedMode.value = next.mode
  speedResult.value = undefined
  loadError.value = ''
  schedulePoll()
}

function handleCatalogUpdated(nextNodes: ProxyNodeItem[], nextSubs: ProxySubscriptionItem[]) {
  nodes.value = nextNodes
  subscriptions.value = nextSubs
}

function handleNodeTested(nodeId: string, result: ProxyNodeTestResult) {
  nodeResults[nodeId] = result
}

async function applyDirect() {
  if (!status.value || locked.value) return
  busy.value = true
  await run(async () => {
    const next = await setProxyMode({ mode: 'direct', revision: status.value!.revision })
    handleStatusUpdated(next)
    await refresh()
    emit('next')
  }, props.wizard ? '已保存为直连模式' : '已切换为直连模式')
  busy.value = false
}

async function switchModeFromCard(target: ProxyMode) {
  selectedMode.value = target
  if (props.wizard || !status.value || locked.value) return
  if (target === 'direct' && status.value.mode !== 'direct') {
    await applyDirect()
    return
  }
  if (target === 'builtin' && status.value.mode !== 'builtin' && status.value.active_node_id && !missingCore.value) {
    busy.value = true
    await run(async () => {
      const next = await setProxyMode({
        mode: 'builtin',
        active_node_id: status.value!.active_node_id,
        revision: status.value!.revision,
      })
      handleStatusUpdated(next)
      await refresh()
    }, '已切换为内置代理')
    busy.value = false
    return
  }
  if (target === 'external' && status.value.mode !== 'external') {
    if (status.value.external_url || status.value.external_host) {
      busy.value = true
      await run(async () => {
        const next = await setProxyMode({ mode: 'external', revision: status.value!.revision })
        handleStatusUpdated(next)
        await refresh()
      }, '已切换为外部代理')
      busy.value = false
    } else {
      window.requestAnimationFrame(() => {
        externalCard.value?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
      })
    }
  }
}

async function handleQuickNodeChange(event: Event) {
  const nodeId = (event.target as HTMLSelectElement).value
  if (!nodeId || !status.value || locked.value || missingCore.value) return
  const picked = nodes.value.find(n => n.id === nodeId)
  busy.value = true
  await run(async () => {
    const next = await selectProxyNode(nodeId, { activate: true, revision: status.value!.revision })
    handleStatusUpdated(next)
    await refresh()
  }, picked ? `已切换至节点「${picked.name}」` : '已切换节点')
  busy.value = false
}

async function handleQuickTestActive() {
  const id = status.value?.active_node_id
  if (!id || quickTesting.value || locked.value || missingCore.value) return
  quickTesting.value = true
  await run(async () => {
    const res = await testProxyNode(id)
    nodeResults[id] = res
  })
  quickTesting.value = false
}

async function handleRetryCore() {
  if (locked.value || retrying.value) return
  retrying.value = true
  busy.value = true
  const ok = await run(async () => {
    handleStatusUpdated(await retryProxy())
    await refresh()
  }, '已发起内置代理重试')
  if (!ok) void fetchStatus()
  retrying.value = false
  busy.value = false
}

async function runSpeedtest() {
  if (locked.value) return
  speeding.value = true
  speedResult.value = undefined
  await run(async () => {
    speedResult.value = await runProxySpeedtest({ check_session: Boolean(dashboard.value?.telegram.online) })
  })
  speeding.value = false
}

async function testSingleSite(id: SiteTestTargetId) {
  if (siteTesting[id]) return
  siteTesting[id] = true
  try {
    siteResults[id] = await runProxySiteTest(id)
  } catch (e) {
    siteResults[id] = {
      target: id,
      ok: false,
      rtt_ms: 0,
      error: errorText(e),
      checked_at: Math.floor(Date.now() / 1000),
    }
  } finally {
    siteTesting[id] = false
  }
}

async function testAllSites() {
  if (testingAllSites.value) return
  testingAllSites.value = true
  await Promise.all(siteTargets.map(t => testSingleSite(t.id)))
  testingAllSites.value = false
}

function siteBtnClass(res?: SiteTestResult) {
  if (!res) return ''
  if (!res.ok) return 'is-bad'
  if (res.rtt_ms <= 350) return 'is-good'
  if (res.rtt_ms <= 900) return 'is-warn'
  return 'is-bad'
}

function maskedIP(ip?: string) {
  if (!ip) return '—'
  if (revealIP.value) return ip
  return ip.includes(':') ? '••••:••••:••••:••••' : '•••.•••.•••.•••'
}
</script>
<template>
  <section class="proxy-view stack" :class="{ panel: wizard }" aria-label="网络与代理">
    <div v-if="loadError" class="notice warn row split" role="alert">
      <span>{{ loadError }}</span>
      <button type="button" :disabled="loading" @click="reloadAll">重试</button>
    </div>
    <small v-if="!status && !loadError" role="status">正在读取代理状态…</small>

    <!-- 向导模式：保持精简流程 -->
    <template v-if="status && wizard">
      <div class="proxy-head">
        <nav class="proxy-modes" aria-label="连接方式">
          <button
            v-for="item in modes" :key="item.value" type="button"
            :aria-pressed="selectedMode === item.value" :disabled="busy"
            @click="selectedMode = item.value"
          >
            <component :is="item.icon" />{{ proxyModeLabel(item.value) }}
          </button>
        </nav>
        <div class="row proxy-tools">
          <small>当前模式 · <strong>{{ proxyModeLabel(status.mode) }}</strong></small>
          <button type="button" class="plain" :disabled="locked" @click="runSpeedtest">
            <Gauge />{{ speeding ? '测速中…' : '出口测速' }}
          </button>
          <button type="button" class="icon" title="刷新状态和列表" aria-label="刷新状态和列表" :disabled="locked" @click="reloadAll">
            <RefreshCw :class="{ 'proxy-spin': loading }" />
          </button>
        </div>
      </div>

      <ProxySpeedResult
        v-if="speedResult" :result="speedResult" :title="proxyModeLabel(status.mode) + '出口'"
        @close="speedResult = undefined"
      />

      <div v-if="selectedMode === 'direct'" class="row split">
        <div>
          <h3>直接连接 Telegram</h3>
          <small>使用 NAS 所在网络访问 Telegram，切换到直连会停用代理。</small>
        </div>
        <button v-if="status.mode !== 'direct' || wizard" type="button" class="primary" :disabled="locked" @click="applyDirect">
          {{ busy ? '正在应用…' : '使用直连并下一步' }}
          <ArrowRight />
        </button>
      </div>
      <ProxyExternal
        v-else-if="selectedMode === 'external'"
        :status="status" :wizard="wizard" :locked="locked"
        @busy="busy = $event" @updated="handleStatusUpdated" @next="emit('next')"
      />
      <ProxyBuiltin
        v-else ref="builtin"
        :status="status" :wizard="wizard" :locked="locked"
        @busy="busy = $event" @updated="handleStatusUpdated" @revision="syncRevision"
        @recheck="fetchStatus" @next="emit('next')"
      />
    </template>

    <!-- 完整仪表盘模式（Clash Verge Bento Layout） -->
    <div v-else-if="status" class="px-dash">
      <!-- 第一行：订阅概览 + 代理节点快速切换 -->
      <div class="px-grid-2">
        <article class="px-card">
          <header class="px-card-head">
            <span class="px-card-title">
              <span class="px-title-icon"><Layers /></span>
              {{ primarySub ? '订阅概览' : '代理概览' }}
            </span>
            <div class="px-card-actions">
              <span class="pill" :class="stateMeta.pillClass">{{ stateMeta.label }}</span>
              <button type="button" class="px-icon-btn" title="全部刷新" aria-label="全部刷新" :disabled="locked" @click="reloadAll">
                <RefreshCw :class="{ 'proxy-spin': loading }" />
              </button>
            </div>
          </header>

          <div v-if="primarySub && primaryUsage" class="px-sub-meta">
            <div class="px-sub-row">
              <Rss />
              <span class="px-sub-name" :title="primarySub.name">{{ primarySub.name }}</span>
              <small class="muted">· {{ primarySub.node_count }} 个节点</small>
            </div>
            <div class="px-sub-row">
              <HardDrive />
              <span>已使用 / 总量: <strong>{{ bytes(primaryUsage.used) }}</strong> / {{ primaryUsage.total > 0 ? bytes(primaryUsage.total) : '不限' }}</span>
            </div>
            <div class="px-sub-row">
              <Calendar />
              <span>到期时间: {{ formatExpireDate(primaryUsage.expire) }}</span>
            </div>
            <div v-if="primaryUsage.total > 0" class="px-progress-wrap">
              <div class="px-progress-head">
                <span>{{ primaryUsage.pct }}%</span>
                <span>{{ status.core_name || 'sing-box' }} {{ status.core_version }}</span>
              </div>
              <div class="px-progress-track">
                <div class="px-progress-fill" :style="{ width: primaryUsage.pct + '%' }" />
              </div>
            </div>
          </div>

          <div v-else class="px-sub-meta">
            <div class="px-overview-stats">
              <div class="px-overview-stat">
                <span>可用节点</span>
                <strong>{{ nodes.length }} 个</strong>
              </div>
              <div class="px-overview-stat">
                <span>已添订阅</span>
                <strong>{{ subscriptions.length }} 个</strong>
              </div>
              <div class="px-overview-stat">
                <span>代理核心</span>
                <strong :title="status.core_version">{{ status.core_name || 'sing-box' }} {{ status.core_version || '' }}</strong>
              </div>
            </div>
            <div class="px-sub-row">
              <Server />
              <span>
                当前出口:
                <strong>
                  {{ status.mode === 'builtin' ? (activeNode?.name || '未选节点') : status.mode === 'external' ? (status.external_host || '外部代理') : 'NAS 直连' }}
                </strong>
              </span>
            </div>
          </div>
        </article>

        <article class="px-card">
          <header class="px-card-head">
            <span class="px-card-title">
              <span class="px-title-icon"><Network /></span>
              代理节点
            </span>
            <div class="px-card-actions">
              <button
                type="button" class="px-pill-btn"
                :disabled="!status.active_node_id || quickTesting || locked || missingCore"
                title="测试当前节点延迟" @click="handleQuickTestActive"
              >
                <Activity :class="{ 'proxy-spin': quickTesting }" />
                {{ quickTesting ? '测速中' : '测延迟' }}
              </button>
            </div>
          </header>

          <div class="px-selector-stack">
            <div class="px-field-box">
              <span class="px-field-label">代理来源 / 分组</span>
              <div class="px-field-row">
                <select v-model="quickSource" class="px-field-select" aria-label="代理来源分组">
                  <option value="all">全部来源 ({{ nodes.length }})</option>
                  <option value="manual">手动导入</option>
                  <option v-for="sub in subscriptions" :key="sub.id" :value="sub.id">{{ sub.name }} ({{ sub.node_count }})</option>
                </select>
              </div>
            </div>

            <div class="px-field-box">
              <span class="px-field-label">当前节点</span>
              <div class="px-field-row">
                <select
                  class="px-field-select"
                  :value="quickSelectedNodeId"
                  :disabled="locked || missingCore || !quickFilteredNodes.length"
                  aria-label="快速切换当前节点"
                  @change="handleQuickNodeChange"
                >
                  <option value="" disabled>
                    {{
                      !quickFilteredNodes.length
                        ? '暂无可用节点，请在下方添加'
                        : status.active_node_id && !quickSelectedNodeId
                          ? `当前使用 ${activeNode?.name || '其他分组节点'}（选择以切换）`
                          : '请选择节点…'
                    }}
                  </option>
                  <option v-for="n in quickFilteredNodes" :key="n.id" :value="n.id">
                    {{ n.name }} · {{ protocolLabel(n.protocol) }}
                  </option>
                </select>
                <span class="px-lat-badge" :class="activeLatencyBadge.cls" title="最近一次节点测活延迟 (ms)">
                  {{ activeLatencyBadge.text }}
                </span>
              </div>
            </div>
          </div>
        </article>
      </div>

      <!-- 第二行：网络核心设置 + 代理模式 -->
      <div class="px-grid-2">
        <article class="px-card">
          <header class="px-card-head">
            <span class="px-card-title">
              <span class="px-title-icon"><Server /></span>
              网络设置
            </span>
            <span class="px-meta-note">版本 #{{ status.revision }} · 代数 #{{ status.generation }}</span>
          </header>

          <div class="px-seg-bar" role="radiogroup" aria-label="运行态视图">
            <button
              type="button" class="px-seg-btn" :class="{ 'is-active': selectedMode !== 'external' }"
              :aria-checked="selectedMode !== 'external'" role="radio"
              @click="selectedMode = 'builtin'"
            >
              <Cpu />内置核心
            </button>
            <button
              type="button" class="px-seg-btn" :class="{ 'is-active': selectedMode === 'external' }"
              :aria-checked="selectedMode === 'external'" role="radio"
              @click="selectedMode = 'external'"
            >
              <Globe />外部代理
            </button>
          </div>

          <div class="px-desc-box">
            <template v-if="missingCore">
              未检测到 sing-box 核心可执行文件，可配置外部代理或切换为直连模式。
            </template>
            <template v-else-if="status.mode === 'builtin'">
              内置核心已接管下载与会话流量{{ status.started_at ? ` · 启动于 ${when(status.started_at)}` : '' }}
            </template>
            <template v-else-if="status.mode === 'external'">
              已启用外部上游代理（{{ status.external_host || '未指定主机' }}）接管流量
            </template>
            <template v-else>
              当前处于直连状态，选择节点或配置外部代理即可启用加速
            </template>
          </div>

          <div class="px-status-strip" :class="runtimeStripClass">
            <div class="px-status-lead">
              <span class="px-status-dot" />
              <strong class="px-status-name">{{ proxyModeLabel(status.mode) }} · {{ stateMeta.label }}</strong>
              <span v-if="status.state === 'backoff' && retryLeft" class="muted">({{ duration(retryLeft) }}后重试)</span>
            </div>
            <div class="px-status-meta">
              <span>租约 {{ status.active_leases }}</span>
              <span>重启 {{ status.restart_count }}</span>
              <button
                v-if="status.mode === 'builtin' && !missingCore && status.state !== 'running'"
                type="button" class="px-pill-btn" :disabled="locked || retrying" @click="handleRetryCore"
              >
                <RotateCcw />{{ retrying ? '重试中…' : '重试启动' }}
              </button>
            </div>
          </div>
        </article>

        <article class="px-card">
          <header class="px-card-head">
            <span class="px-card-title">
              <span class="px-title-icon"><Sliders /></span>
              代理模式
            </span>
            <small class="muted">当前生效: <strong>{{ proxyModeLabel(status.mode) }}</strong></small>
          </header>

          <div class="px-seg-bar" role="radiogroup" aria-label="代理模式切换">
            <button
              v-for="item in modes" :key="item.value" type="button"
              class="px-seg-btn" :class="{ 'is-active': selectedMode === item.value }"
              :aria-pressed="selectedMode === item.value" :aria-checked="selectedMode === item.value" role="radio"
              :disabled="busy" @click="switchModeFromCard(item.value)"
            >
              <component :is="item.icon" />{{ proxyModeLabel(item.value) }}
            </button>
          </div>

          <div class="px-desc-box">
            {{ modeDescription }}
          </div>

          <div v-if="selectedMode !== status.mode" class="row split wrap">
            <small class="muted">点击切换或前往下方配置生效</small>
            <button
              v-if="selectedMode === 'direct'" type="button" class="primary" :disabled="locked" @click="applyDirect"
            >
              {{ busy ? '切换中…' : '立即切换为直连' }}
            </button>
            <button
              v-else-if="selectedMode === 'external'" type="button" class="px-pill-btn"
              @click="externalCard?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })"
            >
              填写外部代理地址
            </button>
          </div>
        </article>
      </div>

      <!-- 第三行：通栏流量统计（平滑实时曲线 + 6 格柔和 KPI 瓷砖） -->
      <article class="px-card">
        <header class="px-card-head">
          <span class="px-card-title">
            <span class="px-title-icon is-amber"><Activity /></span>
            流量统计
          </span>
          <div class="px-chart-legend">
            <span>最近 60 秒采样</span>
            <span><i class="px-legend-dot" />下载速度</span>
          </div>
        </header>

        <div class="px-chart-box">
          <div class="px-chart-y" aria-hidden="true">
            <span>{{ chartGeometry.rawMax > 0 ? rate(chartGeometry.maxVal) : '0 B/s' }}</span>
            <span>{{ chartGeometry.rawMax > 0 ? rate(chartGeometry.midVal) : '' }}</span>
            <span>{{ chartGeometry.rawMax > 0 ? '0 B/s' : '' }}</span>
          </div>
          <svg class="px-chart-svg" viewBox="0 0 600 112" preserveAspectRatio="none" aria-label="实时下载流量曲线图">
            <defs>
              <linearGradient id="pxSpeedFill" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stop-color="var(--solid)" stop-opacity="0.28" />
                <stop offset="100%" stop-color="var(--solid)" stop-opacity="0.02" />
              </linearGradient>
            </defs>
            <line x1="0" y1="10" x2="600" y2="10" class="px-chart-grid" />
            <line x1="0" y1="56" x2="600" y2="56" class="px-chart-grid" />
            <line x1="0" y1="102" x2="600" y2="102" class="px-chart-grid" />
            <path :d="chartGeometry.area" fill="url(#pxSpeedFill)" />
            <path :d="chartGeometry.line" fill="none" stroke="var(--solid)" stroke-width="2.2" stroke-linecap="round" vector-effect="non-scaling-stroke" />
          </svg>
          <div class="px-chart-x" aria-hidden="true">
            <span>-60s</span>
            <span>-30s</span>
            <span>现在</span>
          </div>
        </div>

        <div class="px-kpi-grid">
          <div class="px-kpi px-kpi-blue">
            <span class="px-kpi-icon"><ArrowDown /></span>
            <div class="px-kpi-body">
              <span class="px-kpi-label">下载速度</span>
              <strong class="px-kpi-val">{{ rate(currentSpeed) }}</strong>
            </div>
          </div>
          <div class="px-kpi px-kpi-green">
            <span class="px-kpi-icon"><Zap /></span>
            <div class="px-kpi-body">
              <span class="px-kpi-label">活跃下载 / 租约</span>
              <strong class="px-kpi-val">{{ activeDownloads }} / {{ status.active_leases }}</strong>
            </div>
          </div>
          <div class="px-kpi px-kpi-blue">
            <span class="px-kpi-icon"><Download /></span>
            <div class="px-kpi-body">
              <span class="px-kpi-label">今日下载量</span>
              <strong class="px-kpi-val">{{ bytes(dashboard?.telegram?.stats?.today_bytes || 0) }}</strong>
            </div>
          </div>
          <div class="px-kpi px-kpi-amber">
            <span class="px-kpi-icon"><Database /></span>
            <div class="px-kpi-body">
              <span class="px-kpi-label">累计归档量</span>
              <strong class="px-kpi-val">{{ bytes(dashboard?.telegram?.stats?.total_bytes || 0) }}</strong>
            </div>
          </div>
          <div class="px-kpi px-kpi-rose">
            <span class="px-kpi-icon"><MemoryStick /></span>
            <div class="px-kpi-body">
              <span class="px-kpi-label">内核内存占用</span>
              <strong class="px-kpi-val">{{ status.memory_bytes ? bytes(status.memory_bytes) : '—' }}</strong>
            </div>
          </div>
          <div class="px-kpi px-kpi-amber">
            <span class="px-kpi-icon"><Gauge /></span>
            <div class="px-kpi-body">
              <span class="px-kpi-label">{{ speedResult ? '最近测速带宽' : '节点 / 订阅规模' }}</span>
              <strong class="px-kpi-val">
                {{ speedResult ? `${mbps(speedResult.speed_bps)} Mbps` : `${nodes.length} 节点 / ${subscriptions.length} 订阅` }}
              </strong>
            </div>
          </div>
        </div>
      </article>

      <!-- 第四行：连通性测试（网站测试 + 出口测速） & IP 信息 -->
      <div class="px-grid-2">
        <article class="px-card">
          <header class="px-card-head">
            <span class="px-card-title">
              <span class="px-title-icon"><Wifi /></span>
              连通性测试
            </span>
            <div class="px-card-actions">
              <button type="button" class="px-pill-btn" :disabled="locked" @click="runSpeedtest">
                <Gauge />{{ speeding ? '测速中…' : '出口测速' }}
              </button>
              <button
                type="button" class="px-icon-btn" title="测试全部网站" aria-label="测试全部网站"
                :disabled="testingAllSites" @click="testAllSites"
              >
                <Zap :class="{ 'proxy-spin': testingAllSites }" />
              </button>
            </div>
          </header>

          <div class="px-site-grid">
            <div v-for="site in siteTargets" :key="site.id" class="px-site-tile">
              <span class="px-site-logo" aria-hidden="true">
                <!-- Telegram -->
                <svg v-if="site.id === 'telegram'" viewBox="0 0 24 24" fill="none">
                  <circle cx="12" cy="12" r="10" fill="#229ED9" />
                  <path d="M16.9 7.6L14.9 17c-.15.67-.54.83-1.1.52l-3.04-2.24-1.47 1.41c-.16.16-.3.3-.61.3l.22-3.09 5.63-5.08c.24-.22-.05-.34-.38-.12L7.2 13.08l-3-.94c-.65-.2-.66-.65.14-.96l11.72-4.52c.54-.2 1.02.13.84.94z" fill="#fff" />
                </svg>
                <!-- Telegram API -->
                <svg v-else-if="site.id === 'telegram_api'" viewBox="0 0 24 24" fill="none">
                  <rect x="2" y="2" width="20" height="20" rx="6" fill="#007AFF" />
                  <path d="M13 6l-5 7h4l-1 5 5-7h-4l1-5z" fill="#fff" />
                </svg>
                <!-- Google -->
                <svg v-else-if="site.id === 'google'" viewBox="0 0 24 24">
                  <path fill="#EA4335" d="M12 5c1.6 0 3 .6 4.1 1.6l3.1-3.1C17.3 1.7 14.8 1 12 1 7.4 1 3.5 3.6 1.6 7.4l3.7 2.8C6.2 7.2 8.9 5 12 5z" />
                  <path fill="#4285F4" d="M23.5 12.3c0-.8-.1-1.6-.2-2.3H12v4.5h6.5c-.3 1.5-1.1 2.8-2.4 3.6l3.7 2.9c2.2-2 3.7-5 3.7-8.7z" />
                  <path fill="#FBBC05" d="M5.3 14.8c-.2-.8-.4-1.8-.4-2.8s.2-2 .4-2.8L1.6 6.4C.6 8.1 0 10 0 12s.6 3.9 1.6 5.6l3.7-2.8z" />
                  <path fill="#34A853" d="M12 23c3.2 0 6-1.1 8-3l-3.7-2.9c-1.1.7-2.5 1.2-4.3 1.2-3.1 0-5.8-2.1-6.7-5l-3.7 2.8C3.5 20.4 7.4 23 12 23z" />
                </svg>
                <!-- GitHub -->
                <svg v-else viewBox="0 0 24 24" fill="currentColor">
                  <path d="M12 .5C5.65.5.5 5.65.5 12c0 5.08 3.29 9.39 7.86 10.91.58.11.79-.25.79-.56 0-.28-.01-1.02-.02-2-3.2.7-3.88-1.54-3.88-1.54-.52-1.33-1.28-1.68-1.28-1.68-1.05-.72.08-.7.08-.7 1.16.08 1.77 1.19 1.77 1.19 1.03 1.77 2.71 1.26 3.37.96.1-.75.4-1.26.73-1.55-2.55-.29-5.24-1.28-5.24-5.69 0-1.26.45-2.28 1.19-3.09-.12-.29-.52-1.46.11-3.05 0 0 .97-.31 3.18 1.18a11.1 11.1 0 0 1 5.8 0c2.2-1.49 3.17-1.18 3.17-1.18.63 1.59.23 2.76.11 3.05.74.81 1.19 1.83 1.19 3.09 0 4.42-2.69 5.39-5.26 5.68.41.36.78 1.06.78 2.14 0 1.55-.01 2.8-.01 3.18 0 .31.21.68.8.56A11.51 11.51 0 0 0 23.5 12C23.5 5.65 18.35.5 12 .5z" />
                </svg>
              </span>
              <span class="px-site-name">{{ site.name }}</span>
              <button
                type="button" class="px-site-btn" :class="siteBtnClass(siteResults[site.id])"
                :disabled="Boolean(siteTesting[site.id])"
                :title="siteResults[site.id]?.error || '点击测试连通性'"
                @click="testSingleSite(site.id)"
              >
                <template v-if="siteTesting[site.id]">测试中…</template>
                <template v-else-if="siteResults[site.id]?.ok">{{ siteResults[site.id]!.rtt_ms }} ms</template>
                <template v-else-if="siteResults[site.id]">超时</template>
                <template v-else>测试</template>
              </button>
            </div>
          </div>

          <ProxySpeedResult
            v-if="speedResult" :result="speedResult" :title="proxyModeLabel(status.mode) + '出口'"
            @close="speedResult = undefined"
          />
        </article>

        <article class="px-card">
          <header class="px-card-head">
            <span class="px-card-title">
              <span class="px-title-icon is-green"><MapPin /></span>
              IP 信息
            </span>
            <button
              type="button" class="px-icon-btn" title="刷新出口 IP 信息" aria-label="刷新出口 IP 信息"
              :disabled="ipLoading" @click="fetchIPInfo(true)"
            >
              <RefreshCw :class="{ 'proxy-spin': ipLoading }" />
            </button>
          </header>

          <div class="px-ip-country">
            <span class="px-ip-flag" aria-hidden="true">{{ countryFlag(ipInfo?.country_code) }}</span>
            <span>{{ ipInfo?.country || (ipLoading ? '正在查询出口 IP…' : '未获取出口信息') }}</span>
          </div>

          <div class="px-ip-grid">
            <div class="px-ip-row">
              <span>IP:</span>
              <span class="px-ip-val mono">{{ maskedIP(ipInfo?.ip) }}</span>
              <button
                v-if="ipInfo?.ip" type="button" class="px-ip-eye"
                :aria-label="revealIP ? '隐藏出口 IP' : '显示出口 IP'" @click="revealIP = !revealIP"
              >
                <EyeOff v-if="revealIP" /><Eye v-else />
              </button>
            </div>
            <div class="px-ip-row">
              <span>服务商:</span>
              <span class="px-ip-val" :title="ipInfo?.isp">{{ ipInfo?.isp || '—' }}</span>
            </div>
            <div class="px-ip-row">
              <span>自治域:</span>
              <span class="px-ip-val mono">{{ ipInfo?.asn || '—' }}</span>
            </div>
            <div class="px-ip-row">
              <span>组织:</span>
              <span class="px-ip-val" :title="ipInfo?.org">{{ ipInfo?.org || '—' }}</span>
            </div>
            <div class="px-ip-row">
              <span>位置:</span>
              <span class="px-ip-val">{{ [ipInfo?.city, ipInfo?.region].filter(Boolean).join(', ') || '—' }}</span>
            </div>
            <div class="px-ip-row">
              <span>时区:</span>
              <span class="px-ip-val">{{ ipInfo?.timezone || '—' }}</span>
            </div>
          </div>

          <footer class="px-ip-foot">
            <span v-if="ipInfo?.error" class="danger">{{ ipInfo.error }}</span>
            <span v-else-if="ipInfo?.checked_at">更新于 {{ when(ipInfo.checked_at) }}</span>
            <span v-else>按当前代理模式实时探测</span>
            <span v-if="ipInfo?.country_code && (ipInfo.latitude || ipInfo.longitude)" class="mono">
              {{ ipInfo.country_code }}, {{ ipInfo.longitude?.toFixed(2) }}, {{ ipInfo.latitude?.toFixed(2) }}
            </span>
          </footer>
        </article>
      </div>

      <!-- 下方完整管理区：外部代理配置 / 节点与订阅管理 -->
      <div v-if="selectedMode === 'external'" ref="externalCard" class="px-card">
        <ProxyExternal
          :status="status" :locked="locked"
          @busy="busy = $event" @updated="handleStatusUpdated" @next="emit('next')"
        />
      </div>

      <div v-else class="px-card">
        <ProxyBuiltin
          ref="builtin"
          :status="status" :locked="locked" :node-results="nodeResults"
          @busy="busy = $event" @updated="handleStatusUpdated" @revision="syncRevision"
          @catalog="handleCatalogUpdated" @tested="handleNodeTested"
          @recheck="fetchStatus" @next="emit('next')"
        />
      </div>

      <ProxyFailoverRanking
        v-if="nodes.length > 0"
        :nodes="nodes"
        :active-node-id="status.active_node_id"
      />
    </div>
  </section>
</template>
