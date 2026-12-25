<script setup lang="ts">
import { reactive, ref, useId } from 'vue'
import { Eye, EyeOff, RefreshCw, Rss, Trash2, X } from 'lucide-vue-next'
import Drawer from './Drawer.vue'
import { ask } from './confirm'
import { bytes, notify, percent, run, when } from './api'
import type {
  ProxyCreateSubscriptionResponse, ProxyFetchChannel, ProxyRefreshSubscriptionResponse,
} from './models'
import {
  createProxySubscription, deleteProxySubscription, fetchChannelLabel, formatExpireDate, refreshProxySubscription,
  type ProxySubscriptionItem,
} from './proxyApi'

const props = defineProps<{
  subscriptions: ProxySubscriptionItem[]
  visible: boolean
  loading: boolean
  locked: boolean
  activeSource?: string
}>()
const adding = defineModel<boolean>('adding', { required: true })
const emit = defineEmits<{
  refresh: [revision?: number]
  busy: [value: boolean]
  showNodes: [source: string]
  showSubs: []
}>()

const formId = useId()
const name = ref('')
const url = ref('')
const revealUrl = ref(false)
const fetchChannel = ref<ProxyFetchChannel>('auto')
const updateIntervalHour = ref<number | ''>(24)
const fetchNow = ref(true)
const creating = ref(false)
const refreshing = ref('')
const rowChannels = reactive<Record<string, ProxyFetchChannel>>({})
const channels = ['auto', 'direct', 'proxy'] as const
const feedback = ref<ProxyCreateSubscriptionResponse | ProxyRefreshSubscriptionResponse>()

function getRowChannel(sub: ProxySubscriptionItem): ProxyFetchChannel {
  if (rowChannels[sub.id]) return rowChannels[sub.id]
  if (sub.fetch_mode === 'current_proxy' || sub.fetch_mode === 'proxy') return 'proxy'
  return sub.fetch_mode === 'direct' ? 'direct' : 'auto'
}

function closeForm() {
  if (creating.value) return
  adding.value = false
  name.value = url.value = ''
  revealUrl.value = false
  fetchChannel.value = 'auto'
  updateIntervalHour.value = 24
  fetchNow.value = true
}

async function handleCreate() {
  if (creating.value || props.locked) return
  if (!/^https?:\/\//i.test(url.value.trim())) return notify('请填写 HTTP 或 HTTPS 订阅地址', true)
  creating.value = true
  feedback.value = undefined
  await run(async () => {
    const res = await createProxySubscription({
      name: name.value.trim(),
      url: url.value.trim(),
      fetch_channel: fetchChannel.value,
      update_interval_hour: updateIntervalHour.value === '' ? 24 : updateIntervalHour.value,
      fetch_now: fetchNow.value,
    })
    creating.value = false
    closeForm()
    emit('refresh', res.revision)
    if (res.fetched && res.imported && !res.rejected && !res.issues?.length && !res.active_node_removed) {
      emit('showNodes', res.subscription.id)
      notify(`已同步 ${res.imported} 个节点，可测试并启用`)
    } else {
      feedback.value = res
      emit('showSubs')
    }
  })
  creating.value = false
}

async function handleRefresh(sub: ProxySubscriptionItem) {
  if (props.locked) return
  refreshing.value = sub.id
  emit('busy', true)
  feedback.value = undefined
  const ok = await run(async () => {
    const result = await refreshProxySubscription(sub.id, { fetch_channel: getRowChannel(sub) })
    feedback.value = result
    emit('refresh', result.revision)
  })
  // 拉取失败也可能写入最近尝试时间和新的配置版本。
  if (!ok) emit('refresh')
  refreshing.value = ''
  emit('busy', false)
}

async function handleDelete(sub: ProxySubscriptionItem) {
  if (props.locked || sub.id === props.activeSource) return
  if (!await ask(`确定删除订阅「${sub.name}」？关联的 ${sub.node_count} 个同步节点将一并移除。`)) return
  emit('busy', true)
  await run(async () => {
    const res = await deleteProxySubscription(sub.id)
    delete rowChannels[sub.id]
    feedback.value = undefined
    notify(`已删除订阅并移除 ${res.removed_nodes} 个节点`)
    emit('refresh', res.revision)
  })
  emit('busy', false)
}
</script>
<template>
  <Drawer v-if="adding" title="添加订阅" @close="closeForm">
    <form :id="formId" class="stack proxy-sub-form" @submit.prevent="handleCreate">
      <div class="stack tight">
        <label>订阅地址
          <div class="secret">
            <input
              v-model.trim="url" :type="revealUrl ? 'url' : 'password'"
              placeholder="https://example.com/sub/…" required autofocus
              autocomplete="off" autocapitalize="off" spellcheck="false" :disabled="creating"
            >
            <button type="button" class="icon" :aria-label="revealUrl ? '隐藏订阅链接' : '显示订阅链接'" @click="revealUrl = !revealUrl">
              <EyeOff v-if="revealUrl" /><Eye v-else />
            </button>
          </div>
        </label>
        <small>支持 HTTP / HTTPS 链接，自动识别 Mihomo / Clash YAML 和 Base64。保存后仅显示域名。</small>
        <small v-if="/^http:\/\//i.test(url)" class="warning">HTTP 会明文传输订阅内容，建议使用 HTTPS。</small>
      </div>
      <label>订阅名称
        <input v-model.trim="name" placeholder="选填，默认使用域名" autocomplete="off" :disabled="creating">
      </label>
      <div class="grid2">
        <label>拉取通道
          <select v-model="fetchChannel" :disabled="creating">
            <option v-for="channel in channels" :key="channel" :value="channel">{{ fetchChannelLabel(channel) }}</option>
          </select>
        </label>
        <label>更新间隔（小时）
          <input v-model.number="updateIntervalHour" type="number" min="0" max="720" placeholder="24" :disabled="creating">
        </label>
      </div>
      <small v-if="fetchChannel === 'auto'">自动模式优先使用可用代理，失败时尝试直连。</small>
      <label class="check">
        <input v-model="fetchNow" type="checkbox" :disabled="creating">保存后立即拉取节点
      </label>
    </form>
    <template #footer>
      <button type="button" :disabled="creating" @click="closeForm">取消</button>
      <button type="submit" :form="formId" class="primary" :disabled="creating || !url.trim()">
        {{ creating ? '正在保存…' : fetchNow ? '保存并拉取' : '保存订阅' }}
      </button>
    </template>
  </Drawer>

  <div v-if="visible" class="stack tight">
    <div v-if="feedback" class="proxy-result" role="status">
      <div>
        <strong>{{ feedback.subscription.name }}</strong>
        <template v-if="'fetched' in feedback && !feedback.fetched">
          已保存
          <span v-if="feedback.fetch_error_message || feedback.fetch_error_code" class="danger">
            · 拉取失败 {{ feedback.fetch_error_message }} {{ feedback.fetch_error_code }}
          </span>
          <span v-else> · 尚未拉取</span>
        </template>
        <template v-else>
          · 已同步 {{ feedback.imported }} 个节点
          <span v-if="feedback.rejected" class="warning"> · 拒绝 {{ feedback.rejected }} 条</span>
        </template>
        <small v-if="feedback.active_node_removed" class="warning">当前节点已移出订阅，请切换节点。</small>
      </div>
      <button type="button" class="icon" aria-label="关闭拉取结果" @click="feedback = undefined"><X /></button>
      <details v-if="feedback.issues?.length">
        <summary>查看 {{ feedback.issues.length }} 条解析提示</summary>
        <div class="issue-list stack tight">
          <div v-for="(issue, idx) in feedback.issues" :key="idx" class="issue-row">
            <span v-if="issue.line">第 {{ issue.line }} 行</span>
            <code>{{ issue.code }}</code>{{ issue.message }}
          </div>
        </div>
      </details>
    </div>
    <div v-if="loading && !subscriptions.length" class="proxy-empty" role="status">
      <Rss /><strong>正在加载订阅…</strong>
    </div>
    <div v-else-if="!subscriptions.length" class="proxy-empty">
      <Rss /><strong>尚未添加订阅</strong>
      <small>使用 HTTP / HTTPS 链接同步 Mihomo / Clash YAML 或 Base64 节点列表。</small>
    </div>
    <div v-else class="proxy-list">
      <div class="proxy-sub proxy-columns" aria-hidden="true">
        <span>订阅 / 域名</span><span>最近同步</span><span>拉取通道 / 操作</span>
      </div>
      <article v-for="sub in subscriptions" :key="sub.id" class="proxy-sub proxy-item" :aria-label="sub.name">
        <div class="proxy-identity">
          <strong>{{ sub.name }}</strong>
          <button type="button" class="link" :disabled="!sub.node_count" @click="emit('showNodes', sub.id)">
            {{ sub.node_count }} 个节点
          </button>
          <small>{{ sub.host }} · {{ sub.enabled ? '已启用' : '已停用' }}<template v-if="sub.update_interval_hour"> · 每 {{ sub.update_interval_hour }} 小时</template></small>
        </div>
        <div>
          <small>成功 {{ when(sub.last_success_at) }}</small>
          <small v-if="sub.last_attempt_at && sub.last_attempt_at !== sub.last_success_at">尝试 {{ when(sub.last_attempt_at) }}</small>
          <small v-if="sub.last_error_code" class="danger">{{ sub.last_error_code }}</small>
          <div v-if="sub.user_info" class="px-sub-quota">
            <div class="px-sub-quota-text">
              <span>已用 {{ bytes((sub.user_info.upload || 0) + (sub.user_info.download || 0)) }}<template v-if="sub.user_info.total > 0"> / {{ bytes(sub.user_info.total) }}</template></span>
              <span v-if="sub.user_info.expire">{{ formatExpireDate(sub.user_info.expire) }}</span>
            </div>
            <div v-if="sub.user_info.total > 0" class="px-sub-quota-bar">
              <i :style="{ width: percent((sub.user_info.upload || 0) + (sub.user_info.download || 0), sub.user_info.total) + '%' }" />
            </div>
          </div>
        </div>
        <div class="proxy-actions">
          <select
            :value="getRowChannel(sub)" :aria-label="`${sub.name} 本次拉取通道`" :disabled="locked"
            @change="rowChannels[sub.id] = ($event.target as HTMLSelectElement).value as ProxyFetchChannel"
          >
            <option v-for="channel in channels" :key="channel" :value="channel">{{ fetchChannelLabel(channel) }}</option>
          </select>
          <button type="button" :disabled="locked" @click="handleRefresh(sub)">
            <RefreshCw :class="{ 'proxy-spin': refreshing === sub.id }" />{{ refreshing === sub.id ? '同步中' : '同步' }}
          </button>
          <button
            type="button" class="icon danger" :disabled="locked || activeSource === sub.id"
            :aria-label="`删除订阅 ${sub.name}`" :title="activeSource === sub.id ? '请先切换节点或连接方式' : '删除订阅及其同步节点'"
            @click="handleDelete(sub)"
          ><Trash2 /></button>
        </div>
      </article>
    </div>
  </div>
</template>
