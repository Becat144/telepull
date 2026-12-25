<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { Activity, Check, ChevronDown, KeyRound, Search, Server, Trash2, Zap } from 'lucide-vue-next'
import { ask } from './confirm'
import { refresh, run, when } from './api'
import type { ProxyNodeItem, ProxyNodeTestResult, ProxyStatus, ProxySubscriptionView } from './models'
import { deleteProxyNode, formatEndpoint, protocolLabel, selectProxyNode, testProxyNode } from './proxyApi'

const props = defineProps<{
  nodes: ProxyNodeItem[]
  subscriptions: ProxySubscriptionView[]
  status: ProxyStatus
  loading: boolean
  locked: boolean
  missing: boolean
  externalResults?: Record<string, ProxyNodeTestResult>
}>()
const emit = defineEmits<{
  refresh: [revision: number]
  recheck: []
  updated: [status: ProxyStatus]
  busy: [value: boolean]
  tested: [nodeId: string, result: ProxyNodeTestResult]
}>()

const keyword = ref('')
const subFilter = ref('all')
const switchingId = ref('')
const testingId = ref('')
const batchTesting = ref(false)
const batchProgress = ref({ done: 0, total: 0 })
const expandedId = ref('')
const results = reactive<Record<string, ProxyNodeTestResult>>({})
const sources = computed(() => new Map(props.subscriptions.map(s => [s.id, s.name])))
const currentId = computed(() => props.status.mode === 'builtin' ? props.status.active_node_id : '')
const transitioning = computed(() => ['starting', 'switching', 'stopping'].includes(props.status.state))

function showSource(source: string) {
  keyword.value = ''
  subFilter.value = source
}
defineExpose({ showSource })

watch(sources, map => {
  if (!['all', 'manual'].includes(subFilter.value) && !map.has(subFilter.value)) showSource('all')
})
watch(() => props.nodes, nodes => {
  const ids = new Set(nodes.map(n => n.id))
  for (const id of Object.keys(results)) {
    if (!ids.has(id)) delete results[id]
  }
})
watch(() => props.externalResults, ext => {
  if (!ext) return
  for (const [id, res] of Object.entries(ext)) {
    results[id] = res
  }
}, { deep: true, immediate: true })

const filtered = computed(() => {
  const q = keyword.value.trim().toLowerCase()
  const rows = props.nodes.filter(node => {
    if (subFilter.value !== 'all' && (node.subscription_id || 'manual') !== subFilter.value) return false
    return !q || [node.name, formatEndpoint(node.server, node.port), node.protocol, protocolLabel(node.protocol),
      node.transport_type, sources.value.get(node.subscription_id)].some(value => value?.toLowerCase().includes(q))
  })
  const index = rows.findIndex(n => n.id === currentId.value)
  if (index > 0) rows.unshift(...rows.splice(index, 1))
  return rows
})

function features(node: ProxyNodeItem) {
  return [
    node.reality_enabled ? 'Reality' : node.tls_enabled ? 'TLS' : '',
    node.transport_type && node.transport_type !== 'tcp' ? node.transport_type.toUpperCase() : '',
  ].filter(Boolean).join(' · ')
}

function healthy(result: ProxyNodeTestResult) {
  return result.dc_ok && result.proxy_ok && !result.error_message && !result.error_code
}

async function handleTest(node: ProxyNodeItem) {
  if (testingId.value || batchTesting.value || props.locked) return
  testingId.value = node.id
  delete results[node.id]
  expandedId.value = ''
  await run(async () => {
    const result = await testProxyNode(node.id)
    results[node.id] = result
    emit('tested', node.id, result)
    if (!healthy(result)) expandedId.value = node.id
  })
  testingId.value = ''
}

async function handleBatchTest() {
  if (batchTesting.value || testingId.value || props.locked || props.missing || !filtered.value.length) return
  const queue = [...filtered.value]
  batchTesting.value = true
  batchProgress.value = { done: 0, total: queue.length }
  const concurrency = 3
  const workers = Array.from({ length: Math.min(concurrency, queue.length) }, async () => {
    while (queue.length > 0) {
      const node = queue.shift()
      if (!node) break
      try {
        const result = await testProxyNode(node.id)
        results[node.id] = result
        emit('tested', node.id, result)
      } catch {
        // 单节点异常不中断批量测活
      } finally {
        batchProgress.value.done++
      }
    }
  })
  await Promise.all(workers)
  batchTesting.value = false
}

async function handleSelect(node: ProxyNodeItem) {
  if (props.locked || props.missing || transitioning.value) return
  switchingId.value = node.id
  emit('busy', true)
  const ok = await run(async () => {
    const next = await selectProxyNode(node.id, { activate: true, revision: props.status.revision })
    emit('updated', next)
    await refresh()
  }, `已启用节点「${node.name}」`)
  if (!ok) emit('recheck')
  switchingId.value = ''
  emit('busy', false)
}

async function handleDelete(node: ProxyNodeItem) {
  if (props.locked || currentId.value === node.id) return
  if (!await ask(`确定删除节点「${node.name}」？此操作不可撤销。`)) return
  emit('busy', true)
  await run(async () => {
    const res = await deleteProxyNode(node.id)
    emit('refresh', res.revision)
  }, `已删除节点「${node.name}」`)
  emit('busy', false)
}
</script>
<template>
  <div class="stack tight">
    <div v-if="nodes.length" class="proxy-filters">
      <label class="search">
        <Search />
        <input v-model="keyword" type="search" aria-label="搜索节点" placeholder="搜索节点" title="按名称、地址、协议或订阅搜索">
      </label>
      <select v-model="subFilter" aria-label="按订阅筛选节点">
        <option value="all">全部来源</option>
        <option value="manual">手动导入</option>
        <option v-for="sub in subscriptions" :key="sub.id" :value="sub.id">{{ sub.name }}</option>
      </select>
      <button
        type="button" class="plain" :disabled="locked || missing || batchTesting || !!testingId || !filtered.length"
        @click="handleBatchTest"
      >
        <Zap />{{ batchTesting ? `测活中 (${batchProgress.done}/${batchProgress.total})` : '批量测活' }}
      </button>
      <small v-if="keyword || subFilter !== 'all'" role="status">匹配 {{ filtered.length }} 个节点</small>
    </div>
    <div v-if="loading && !nodes.length" class="proxy-empty" role="status">
      <Server />
      <strong>正在加载节点…</strong>
    </div>
    <div v-else-if="!nodes.length" class="proxy-empty">
      <Server />
      <strong>添加订阅或导入节点</strong>
      <small>有网站链接可添加 HTTP / HTTPS 订阅，支持 Mihomo / Clash YAML 和 Base64。<br>已有分享链接或配置内容可直接导入，再测试并启用节点。</small>
    </div>
    <div v-else-if="!filtered.length" class="proxy-empty">
      <Search />
      <strong>没有匹配的节点</strong>
      <small>试试调整搜索关键词或来源筛选条件。</small>
      <button type="button" class="link" @click="showSource('all')">清除筛选</button>
    </div>

    <div v-else class="proxy-list">
      <div class="proxy-node proxy-columns" aria-hidden="true">
        <span>节点 / 来源</span><span>协议 / 特性</span><span>延迟</span><span>操作</span>
      </div>
      <article
        v-for="node in filtered" :key="node.id" class="proxy-node proxy-item"
        :class="{ 'is-current': node.id === currentId }" :aria-label="node.name"
      >
        <div class="proxy-identity">
          <strong :title="node.name">{{ node.name }}</strong>
          <small>
            <span class="mono">{{ formatEndpoint(node.server, node.port) }}</span>
            · {{ node.subscription_id ? sources.get(node.subscription_id) || '订阅' : '手动导入' }}
          </small>
          <small v-if="node.removed_from_sub" class="warning">已移出订阅</small>
        </div>
        <div class="proxy-protocol">
          <span>{{ protocolLabel(node.protocol) }}</span>
          <small v-if="features(node)">{{ features(node) }}</small>
          <KeyRound v-if="node.has_auth" role="img" aria-label="已配置认证" />
        </div>
        <div class="proxy-latency" aria-live="polite">
          <small v-if="testingId === node.id">测试中…</small>
          <button
            v-else-if="results[node.id]" type="button" class="plain"
            :class="healthy(results[node.id]) ? 'good' : 'danger'"
            :aria-expanded="expandedId === node.id" title="查看测活详情"
            @click="expandedId = expandedId === node.id ? '' : node.id"
          >
            {{ healthy(results[node.id]) ? results[node.id].rtt_ms + ' ms' : '异常' }}<ChevronDown />
          </button>
          <small v-else>未测试</small>
        </div>
        <div class="proxy-actions">
          <button type="button" class="plain" :disabled="locked || !!testingId || missing" @click="handleTest(node)">
            <Activity />测试
          </button>
          <span v-if="node.id === currentId && status.state === 'running'" class="proxy-in-use"><Check />使用中</span>
          <button
            v-else type="button" class="proxy-enable"
            :disabled="locked || missing || transitioning" @click="handleSelect(node)"
          >
            {{ switchingId === node.id ? '启用中…' : currentId && currentId !== node.id ? '切换' : '启用' }}
          </button>
          <button
            type="button" class="icon danger" :disabled="locked || node.id === currentId || node.id === testingId"
            :title="node.id === currentId ? '请先切换节点或连接方式' : '删除节点'"
            :aria-label="`删除节点 ${node.name}`" @click="handleDelete(node)"
          ><Trash2 /></button>
        </div>
        <div v-if="expandedId === node.id && results[node.id]" class="proxy-probe">
          <small>
            代理握手{{ results[node.id].proxy_ok ? '正常' : '失败' }} ·
            Telegram HTTP {{ results[node.id].telegram_http_ok ? '正常' : '异常' }} ·
            数据中心 {{ results[node.id].dc_ok ? results[node.id].rtt_ms + ' ms' : '未连通' }}
            <template v-if="results[node.id].rpc_checked"> · RPC {{ results[node.id].rpc_ok ? '正常' : '异常' }}</template>
            · {{ when(results[node.id].checked_at) }}
          </small>
          <small class="danger">{{ results[node.id].error_message }} {{ results[node.id].error_code }}</small>
        </div>
      </article>
    </div>
  </div>
</template>
