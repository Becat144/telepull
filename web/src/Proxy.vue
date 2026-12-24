<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { ArrowRight, Cpu, Gauge, Globe, RefreshCw, Wifi } from 'lucide-vue-next'
import { dashboard, errorText, refresh, run } from './api'
import type { ProxyMode, ProxyStatus, SpeedTest } from './models'
import { getProxyStatus, listProxySubscriptions, proxyModeLabel, runProxySpeedtest, setProxyMode } from './proxyApi'
import ProxyBuiltin from './ProxyBuiltin.vue'
import ProxyExternal from './ProxyExternal.vue'
import ProxySpeedResult from './ProxySpeedResult.vue'

const props = defineProps<{ wizard?: boolean }>()
const emit = defineEmits<{ next: [] }>()

const status = ref<ProxyStatus>()
const selectedMode = ref<ProxyMode>('direct')
const builtin = ref<InstanceType<typeof ProxyBuiltin>>()
const loading = ref(false)
const busy = ref(false)
const speeding = ref(false)
const speedResult = ref<SpeedTest>()
const loadError = ref('')
let pollTimer: number | undefined
let sequence = 0
const modes = [
  { value: 'direct', icon: Wifi },
  { value: 'external', icon: Globe },
  { value: 'builtin', icon: Cpu },
] as const
const locked = computed(() => busy.value || speeding.value || loading.value)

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

async function reloadAll() {
  loading.value = true
  await Promise.all([fetchStatus(), builtin.value?.loadAll(), run(refresh)])
  loading.value = false
}

onMounted(async () => {
  loading.value = true
  await fetchStatus()
  loading.value = false
})
onUnmounted(() => {
  sequence++
  window.clearTimeout(pollTimer)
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

async function runSpeedtest() {
  if (locked.value) return
  speeding.value = true
  speedResult.value = undefined
  await run(async () => {
    speedResult.value = await runProxySpeedtest({ check_session: Boolean(dashboard.value?.telegram.online) })
  })
  speeding.value = false
}
</script>
<template>
  <section class="proxy-view stack" :class="{ panel: !wizard }" aria-label="网络与代理">
    <div v-if="loadError" class="notice warn row split" role="alert">
      <span>{{ loadError }}</span>
      <button type="button" :disabled="loading" @click="reloadAll">重试</button>
    </div>
    <small v-if="!status && !loadError" role="status">正在读取代理状态…</small>
    <template v-if="status">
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
          {{ busy ? '正在应用…' : wizard ? '使用直连并下一步' : '切换为直连' }}
          <ArrowRight v-if="wizard" />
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
  </section>
</template>
