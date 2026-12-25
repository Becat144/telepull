<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { AlertTriangle, ArrowRight, ChevronDown, Plus, RotateCcw, Rss, Server, Upload } from 'lucide-vue-next'
import { duration, refresh, repeat, run, when } from './api'
import type { ProxyImportResponse, ProxyNodeItem, ProxyNodeTestResult, ProxyStatus } from './models'
import { listProxyNodes, listProxySubscriptions, proxyModeLabel, proxyStateMeta, retryProxy, type ProxySubscriptionItem } from './proxyApi'
import ProxyImport from './ProxyImport.vue'
import ProxyNodes from './ProxyNodes.vue'
import ProxySubscriptions from './ProxySubscriptions.vue'

const props = defineProps<{
  status: ProxyStatus
  wizard?: boolean
  locked: boolean
  nodeResults?: Record<string, ProxyNodeTestResult>
}>()
const emit = defineEmits<{
  updated: [status: ProxyStatus]
  revision: [value: number]
  busy: [value: boolean]
  catalog: [nodes: ProxyNodeItem[], subscriptions: ProxySubscriptionItem[]]
  tested: [nodeId: string, result: ProxyNodeTestResult]
  recheck: []
  next: []
}>()

const tab = ref<'nodes' | 'subs'>('nodes')
const nodes = ref<ProxyNodeItem[]>([])
const subscriptions = ref<ProxySubscriptionItem[]>([])
const nodeList = ref<InstanceType<typeof ProxyNodes>>()
const loading = ref(false)
const retrying = ref(false)
const importOpen = ref(false)
const adding = ref(false)
const nowSec = ref(Math.floor(Date.now() / 1000))
repeat(() => { nowSec.value = Math.floor(Date.now() / 1000) }, 1000)

const current = computed(() => props.status.mode === 'builtin')
const running = computed(() => current.value && props.status.state === 'running')
// 启动中或等待重试时 available 也会为 false，不能据此判定核心缺失。
const missing = computed(() => props.status.last_error_code === 'CORE_MISSING'
  || (!props.status.available && props.status.state === 'disabled'))
const state = computed(() => proxyStateMeta(props.status.state, !missing.value))
const retryLeft = computed(() => Math.max(0, (props.status.next_retry_at || 0) - nowSec.value))
const activeNode = computed(() => nodes.value.find(n => n.id === props.status.active_node_id) || props.status.active_node)
const hasError = computed(() => props.status.last_error_message || props.status.last_error_code
  || ['failed', 'backoff'].includes(props.status.state))
const locked = computed(() => props.locked || loading.value)
let sequence = 0

async function loadAll(revision?: number) {
  if (revision) emit('revision', revision)
  const request = ++sequence
  loading.value = true
  await Promise.all([
    run(async () => {
      const res = await listProxyNodes()
      if (request !== sequence) return
      nodes.value = res.items || []
      emit('revision', res.revision)
    }),
    run(async () => {
      const res = await listProxySubscriptions()
      if (request !== sequence) return
      subscriptions.value = res.items || []
      emit('revision', res.revision)
    }),
  ])
  if (request === sequence) {
    loading.value = false
    emit('catalog', nodes.value, subscriptions.value)
  }
}

defineExpose({ loadAll })
onMounted(loadAll)

async function handleRetry() {
  if (locked.value) return
  retrying.value = true
  emit('busy', true)
  const ok = await run(async () => {
    emit('updated', await retryProxy())
    await refresh()
  }, '已发起内置代理重试')
  if (!ok) emit('recheck')
  retrying.value = false
  emit('busy', false)
}

function showNodes(source: string) {
  tab.value = 'nodes'
  nodeList.value?.showSource(source)
}

function handleImported(result: ProxyImportResponse) {
  if (result.imported) showNodes('manual')
  void loadAll(result.revision)
}

function handleActivated(next: ProxyStatus) {
  emit('updated', next)
  if (props.wizard && next.mode === 'builtin' && next.state === 'running') emit('next')
}
</script>
<template>
  <div class="proxy-builtin stack">
    <details class="proxy-runtime">
      <summary>
        <span class="pill" :class="state.pillClass">{{ state.label }}</span>
        <strong class="clip" :title="activeNode?.name">
          {{ current ? activeNode?.name || '未选择节点' : '选择节点即可启用内置代理' }}
        </strong>
        <span class="proxy-core">{{ status.core_name || '未检测到核心' }} {{ status.core_version }}</span>
        <span class="proxy-more">详情<ChevronDown /></span>
      </summary>
      <div class="row">
        <span v-if="!current && activeNode">上次选择 {{ activeNode.name }}</span>
        <span v-if="status.started_at && running">启动于 {{ when(status.started_at) }}</span>
        <span>配置版本 #{{ status.revision }}</span>
        <span>实例代数 #{{ status.generation }}</span>
        <span>活跃租约 {{ status.active_leases }}</span>
        <span>退出中 {{ status.retiring_instances }}</span>
        <span>重启 {{ status.restart_count }} 次</span>
      </div>
    </details>
    <div v-if="missing || hasError" class="notice warn row" role="alert">
      <AlertTriangle />
      <div class="grow">
        <strong v-if="missing">缺少代理核心，可先添加节点或改用其他连接方式。</strong>
        <strong v-else-if="status.state === 'backoff'">
          {{ retryLeft ? duration(retryLeft) + '后自动重试' : '正在等待自动重试' }}
        </strong>
        <strong v-else-if="running">切换失败，仍在使用原节点</strong>
        <strong v-else>内置代理运行异常</strong>
        <div>{{ status.last_error_message }} <span class="mono">{{ status.last_error_code }}</span></div>
      </div>
      <button v-if="current && !missing && !running" type="button" :disabled="locked" @click="handleRetry">
        <RotateCcw />{{ retrying ? '重试中…' : '重试启动' }}
      </button>
    </div>

    <div v-if="wizard" class="row end">
      <button type="button" :class="running ? 'primary' : 'link'" :disabled="locked" @click="emit('next')">
        {{ running ? '继续登录 Telegram' : '沿用' + proxyModeLabel(status.mode) + '继续登录' }}<ArrowRight />
      </button>
    </div>
    <div class="proxy-library">
      <nav class="row" aria-label="内置代理管理">
        <button type="button" class="plain" :aria-pressed="tab === 'nodes'" @click="tab = 'nodes'">
          <Server />节点<span class="tab-count">{{ nodes.length }}</span>
        </button>
        <button type="button" class="plain" :aria-pressed="tab === 'subs'" @click="tab = 'subs'">
          <Rss />订阅<span class="tab-count">{{ subscriptions.length }}</span>
        </button>
      </nav>
      <div class="row">
        <button type="button" class="primary" :disabled="locked" @click="adding = true">
          <Plus />添加订阅
        </button>
        <button type="button" :disabled="locked" @click="importOpen = true">
          <Upload />导入节点
        </button>
      </div>
    </div>

    <ProxyNodes
      v-show="tab === 'nodes'" ref="nodeList" :nodes="nodes" :subscriptions="subscriptions"
      :status="status" :loading="loading" :locked="locked" :missing="missing" :external-results="nodeResults"
      @refresh="loadAll" @updated="handleActivated" @busy="emit('busy', $event)"
      @tested="(id, res) => emit('tested', id, res)" @recheck="emit('recheck')"
    />
    <ProxySubscriptions
      v-model:adding="adding" :visible="tab === 'subs'" :subscriptions="subscriptions"
      :loading="loading" :locked="locked" :active-source="current ? activeNode?.subscription_id : undefined"
      @refresh="loadAll" @busy="emit('busy', $event)" @show-nodes="showNodes" @show-subs="tab = 'subs'"
    />
    <ProxyImport
      v-if="importOpen" :revision="status.revision" :available="!missing"
      @close="importOpen = false" @imported="handleImported" @activated="handleActivated" @recheck="emit('recheck')"
    />
  </div>
</template>
