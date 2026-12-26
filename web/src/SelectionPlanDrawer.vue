<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { ArrowUpDown, AlertTriangle, CheckSquare, Clock, FileVideo, Layers, RefreshCw, Sparkles } from 'lucide-vue-next'
import { api, bytes, duration, notify, post, query, RequestError, run, when } from './api'
import { reasons, type SelectionPlanItem } from './models'
import Drawer from './Drawer.vue'

const props = defineProps<{ planId: string }>()
const emit = defineEmits<{ close: [] }>()

type PlanHeader = {
  plan_id: string
  revision: number
  state: string
  scanned?: number
  total_items: number
  selected_count: number
  expires_at?: number
}

type CommitReceipt = {
  added: number
  duplicate: number
  stale: number
  failed?: number
  items?: { id: string; result: string; task_id?: number; reason?: string }[]
}

const header = ref<PlanHeader>()
const items = ref<SelectionPlanItem[]>([])
const total = ref(0)
const nextCursor = ref('')
const cursorHistory = ref<string[]>([])
const currentCursor = ref('')
const filter = ref<'all' | 'matched' | 'skipped' | 'selected'>('all')
const loading = ref(false)
const busy = ref(false)
const committing = ref(false)
const receipt = ref<CommitReceipt>()
const loadError = ref('')
const expired = ref(false)
const togglingIds = ref<Set<string>>(new Set())
const pageSize = 50
let pollTimer: number | undefined
let headerSeq = 0
let itemsSeq = 0

const building = computed(() => header.value?.state === 'building')
const canCommit = computed(() => header.value?.state === 'ready' && !committing.value && !receipt.value && !expired.value && header.value.selected_count > 0)
const expiresText = computed(() => header.value?.expires_at ? when(header.value.expires_at) : '')

onMounted(() => { void refreshAll() })
onUnmounted(() => window.clearTimeout(pollTimer))

function schedulePoll() {
  window.clearTimeout(pollTimer)
  if (building.value) pollTimer = window.setTimeout(() => void refreshAll(false), 1500)
}

async function refreshAll(reloadItems = true) {
  const seq = ++headerSeq
  try {
    const info = await api<PlanHeader>('selection-plans/' + props.planId)
    if (seq !== headerSeq) return
    header.value = info
    expired.value = false
    if (reloadItems || info.state === 'ready') await loadItems(currentCursor.value)
    schedulePoll()
  } catch (e) {
    if (e instanceof RequestError && e.status === 410) expired.value = true
    loadError.value = e instanceof Error ? e.message : '读取选择计划失败'
  }
}

async function loadItems(cursor: string) {
  const seq = ++itemsSeq
  loading.value = true
  await run(async () => {
    const res = await api<{ items: SelectionPlanItem[]; next_cursor: string; total: number }>(
      'selection-plans/' + props.planId + '/items' + query({ cursor, limit: pageSize, filter: filter.value }),
    )
    if (seq !== itemsSeq) return
    items.value = res.items || []
    nextCursor.value = res.next_cursor || ''
    total.value = res.total ?? items.value.length
    currentCursor.value = cursor
  })
  if (seq === itemsSeq) loading.value = false
}

function setFilter(value: typeof filter.value) {
  if (filter.value === value) return
  filter.value = value
  cursorHistory.value = []
  nextCursor.value = ''
  void loadItems('')
}

function goNext() {
  if (!nextCursor.value || loading.value) return
  cursorHistory.value = [...cursorHistory.value, currentCursor.value]
  void loadItems(nextCursor.value)
}

function goPrev() {
  if (!cursorHistory.value.length || loading.value) return
  const history = [...cursorHistory.value]
  const prev = history.pop() || ''
  cursorHistory.value = history
  void loadItems(prev)
}

async function selectPayload(body: Record<string, unknown>) {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{ revision: number; selected_count: number }>('selection-plans/' + props.planId + '/select', body)
    if (header.value) {
      header.value.revision = res.revision
      header.value.selected_count = res.selected_count
    }
    await loadItems(currentCursor.value)
  })
  busy.value = false
}

async function toggleItem(item: SelectionPlanItem) {
  if (togglingIds.value.has(item.id)) return
  togglingIds.value = new Set([...togglingIds.value, item.id])
  const previous = item.selected
  item.selected = !previous
  if (header.value) header.value.selected_count = Math.max(0, header.value.selected_count + (item.selected ? 1 : -1))
  try {
    const res = await post<{ revision: number; selected_count: number }>('selection-plans/' + props.planId + '/select', {
      item_ids: [item.id],
      selected: item.selected,
    })
    if (header.value) {
      header.value.revision = res.revision
      header.value.selected_count = res.selected_count
    }
  } catch (e) {
    item.selected = previous
    if (header.value) header.value.selected_count = Math.max(0, header.value.selected_count + (previous ? 1 : -1))
    notify(e instanceof Error ? e.message : '更新勾选状态失败', true)
  } finally {
    const next = new Set(togglingIds.value)
    next.delete(item.id)
    togglingIds.value = next
  }
}

function reasonLabel(item: SelectionPlanItem) {
  const key = item.skip_reason || (item.matched === false || item.action === 'skip' ? item.reason : '')
  return key ? (reasons[key] || key) : ''
}

function statusLabel(item: SelectionPlanItem) {
  if (item.already_downloaded) return '已下载'
  if (item.stale) return '已变更'
  if (item.matched === false || item.action === 'skip') return '未匹配规则'
  return '符合规则'
}

function requestId() {
  return typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `plan-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`
}

async function commit() {
  if (!canCommit.value || !header.value) return
  committing.value = true
  await run(async () => {
    try {
      receipt.value = await post<CommitReceipt>('selection-plans/' + props.planId + '/commit', {
        request_id: requestId(),
        revision: header.value!.revision,
      })
      window.clearTimeout(pollTimer)
    } catch (e) {
      if (e instanceof RequestError && e.status === 410) expired.value = true
      if (e instanceof RequestError && e.status === 409) await refreshAll()
      throw e
    }
  }, '选择计划已提交，下载任务已入队')
  committing.value = false
}

function resultText(item: { result: string; reason?: string }) {
  const map: Record<string, string> = { added: '已新增', duplicate: '重复跳过', stale: '消息已变更', failed: '入队失败' }
  return map[item.result] || item.result
}
</script>

<template>
  <Drawer title="选择要下载的文件" @close="emit('close')">
    <div v-if="expired" class="notice error">
      <AlertTriangle />该选择计划已过期（默认有效期 30 分钟），请关闭后重新创建。
    </div>
    <div v-else-if="loadError && !header" class="notice error">
      <AlertTriangle />{{ loadError }}
      <button type="button" @click="refreshAll()">重试</button>
    </div>

    <template v-if="header">
      <div class="plan-summary inset stack tight">
        <div class="row split">
          <strong>{{ building ? '正在构建完整候选明细…' : '计划已就绪' }}</strong>
          <span class="pill" :class="building ? 'running' : 'completed'">{{ header.state }}</span>
        </div>
        <progress v-if="building" max="100" :value="header.total_items ? (header.scanned || 0) / Math.max(1, header.total_items) * 100 : 20" />
        <div class="row gap-8 summary-pills">
          <span class="pill">候选 {{ header.total_items }}</span>
          <span class="pill completed">已勾选 {{ header.selected_count }}</span>
          <span v-if="header.scanned !== undefined" class="pill">已扫描 {{ header.scanned }}</span>
        </div>
        <small class="muted">跨页勾选会自动保留，媒体组选中后按实际文件展开。{{ expiresText ? `计划有效期至 ${expiresText}。` : '' }}</small>
      </div>

      <div v-if="receipt" class="notice ok receipt-box stack tight">
        <strong>入队回执：新增 {{ receipt.added }} 项 / 重复 {{ receipt.duplicate }} 项 / 消息已变更 {{ receipt.stale }} 项<template v-if="receipt.failed"> / 失败 {{ receipt.failed }} 项</template></strong>
        <div v-if="receipt.items?.length" class="receipt-list">
          <div v-for="entry in receipt.items" :key="entry.id" class="receipt-item row split">
            <span class="mono">#{{ entry.id }}</span>
            <span>
              {{ resultText(entry) }}<template v-if="entry.task_id"> · 任务 #{{ entry.task_id }}</template>
              <small v-if="entry.reason" class="muted">（{{ reasons[entry.reason] || entry.reason }}）</small>
            </span>
          </div>
        </div>
      </div>

      <template v-if="!receipt">
        <div class="filter-tabs row">
          <button v-for="tab in ([['all', '全部'], ['matched', '匹配'], ['skipped', '跳过'], ['selected', '已选']] as const)" :key="tab[0]" type="button" class="ext-btn" :class="{ primary: filter === tab[0] }" @click="setFilter(tab[0])">{{ tab[1] }}</button>
          <button type="button" class="plain icon push" title="刷新列表" aria-label="刷新列表" :disabled="loading" @click="refreshAll()"><RefreshCw /></button>
        </div>
        <div class="row selection-actions">
          <button type="button" :disabled="busy || building || header.state !== 'ready'" @click="selectPayload({ select_all_matched: true })"><CheckSquare />全选匹配项</button>
          <button type="button" :disabled="busy || building || header.state !== 'ready'" @click="selectPayload({ invert: true })"><ArrowUpDown />反选</button>
          <span class="muted push">共 {{ total }} 条</span>
        </div>

        <div v-if="building" class="empty">
          <Clock />
          <strong>正在扫描消息窗口并评估规则</strong>
          <small>完整选择模式会遍历全部匹配窗口，不会只采样前一万条；完成后即可逐页勾选。</small>
        </div>
        <div v-else class="plan-items stack tight">
          <label v-for="item in items" :key="item.id" class="plan-item check-row" :class="{ selected: item.selected }">
            <input type="checkbox" :checked="item.selected" :disabled="building || togglingIds.has(item.id)" @change="toggleItem(item)">
            <div class="grow stack tight item-body">
              <div class="row split">
                <strong class="clip item-title">{{ item.title || item.file_name }}</strong>
                <span class="pill" :class="item.stale ? 'warn' : item.already_downloaded ? 'pending' : item.matched === false ? '' : 'completed'">{{ statusLabel(item) }}</span>
              </div>
              <small v-if="item.title && item.file_name !== item.title" class="mono clip muted">{{ item.file_name }}</small>
              <div class="row gap-8 item-meta">
                <span><FileVideo />{{ bytes(item.file_size) }}</span>
                <span v-if="item.duration_sec"><Clock />{{ duration(item.duration_sec) }}</span>
                <span v-if="item.width && item.height">{{ item.width }}×{{ item.height }}</span>
                <span>消息 #{{ item.msg_id }}</span>
                <span v-if="item.msg_date">{{ when(item.msg_date) }}</span>
              </div>
              <div class="row gap-8 group-tags">
                <span v-if="item.grouped_id" class="pill vip"><Layers />媒体组 {{ item.grouped_id }}</span>
                <span v-for="tag in item.tags || []" :key="tag" class="pill">#{{ tag.replace(/^#/, '') }}</span>
              </div>
              <small v-if="reasonLabel(item)" class="warn-text">过滤原因：{{ reasonLabel(item) }}</small>
              <small v-if="item.target_dir" class="mono clip muted">目标目录：{{ item.target_dir }}</small>
            </div>
          </label>
          <div v-if="!items.length && !loading" class="empty">
            <Sparkles />
            <strong>当前筛选条件下没有候选文件</strong>
          </div>
        </div>

        <div class="pager-row row split">
          <button type="button" :disabled="!cursorHistory.length || loading" @click="goPrev">上一页</button>
          <small class="muted">每页 {{ pageSize }} 项 · 游标分页</small>
          <button type="button" :disabled="!nextCursor || loading" @click="goNext">下一页</button>
        </div>
      </template>
    </template>

    <template #footer>
      <button type="button" @click="emit('close')">{{ receipt ? '完成' : '关闭' }}</button>
      <button v-if="!receipt" type="button" class="primary" :disabled="!canCommit" @click="commit">
        {{ committing ? '正在提交入队…' : `提交勾选下载 (${header?.selected_count || 0})` }}
      </button>
    </template>
  </Drawer>
</template>

<style scoped>
.summary-pills, .group-tags, .selection-actions { flex-wrap: wrap; }
.item-meta { flex-wrap: wrap; font-size: 12px; color: var(--muted); }
.item-meta span { display: inline-flex; align-items: center; gap: 4px; }
.item-meta svg { width: 13px; height: 13px; }
.item-title { max-width: 72%; font-size: 13.5px; }
.check-row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 11px 12px;
  border: 1px solid var(--edge);
  border-radius: var(--radius-md);
  background: var(--panel);
  cursor: pointer;
  transition: border-color 0.15s ease, background-color 0.15s ease;
}
.check-row.selected { border-color: color-mix(in srgb, var(--solid) 50%, var(--edge)); background: color-mix(in srgb, var(--pale) 45%, var(--panel)); }
.check-row > input { margin-top: 4px; flex: none; }
.item-body { gap: 5px; }
.warn-text { color: var(--amber); }
.filter-tabs { flex-wrap: wrap; gap: 6px; }
.ext-btn { padding: 5px 12px; font-size: 12.5px; }
.receipt-list { max-height: 220px; overflow-y: auto; display: grid; gap: 4px; }
.receipt-item { font-size: 12.5px; padding: 4px 0; border-bottom: 0.5px solid var(--edge); }
</style>
