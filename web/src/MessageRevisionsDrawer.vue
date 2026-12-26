<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { CheckCircle2, EyeOff, FileDiff, RefreshCw, Split, XCircle } from 'lucide-vue-next'
import { api, notify, post, query, run, when } from './api'
import type { MessageRevisionView } from './models'
import Drawer from './Drawer.vue'

const props = defineProps<{ sourceId: number; sourceTitle?: string }>()
const emit = defineEmits<{ close: [] }>()

const items = ref<MessageRevisionView[]>([])
const total = ref(0)
const statusFilter = ref('pending')
const loading = ref(false)
const busy = ref(false)
const actingId = ref(0)
const recent = ref(100)
const lookbackHours = ref(24)
const mode = ref<'recent' | 'hours'>('recent')

onMounted(() => { void load() })

async function load() {
  loading.value = true
  await run(async () => {
    const res = await api<{ items: MessageRevisionView[]; total: number }>('message-revisions' + query({
      source_id: props.sourceId,
      status: statusFilter.value === 'all' ? '' : statusFilter.value,
    }))
    items.value = res.items || []
    total.value = res.total ?? items.value.length
  })
  loading.value = false
}

async function recheck() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const body = mode.value === 'recent'
      ? { recent: recent.value }
      : { lookback_hours: lookbackHours.value }
    const res = await post<{ scanned: number; changed: number; items: MessageRevisionView[] }>('sources/' + props.sourceId + '/recheck', body)
    if (statusFilter.value !== 'all' && statusFilter.value !== 'pending') statusFilter.value = 'all'
    await load()
    notify(`回查完成：检查 ${res.scanned} 条消息，发现 ${res.changed} 处内容变更`)
  })
  busy.value = false
}

async function apply(item: MessageRevisionView, action: 'update_pending' | 'redownload_keep_both' | 'ignore') {
  if (actingId.value) return
  actingId.value = item.id
  await run(async () => {
    const res = await post<{ ok: boolean; task_id?: number }>('message-revisions/' + item.id + '/apply', { action })
    await load()
    notify(action === 'ignore' ? '已忽略该变更' : action === 'update_pending' ? '已更新待下载任务路由' : `已保留原片并创建另存重下任务${res.task_id ? ' #' + res.task_id : ''}`)
  })
  actingId.value = 0
}

function kindLabel(item: MessageRevisionView) {
  const kind = item.change_kind || item.kind || ''
  const map: Record<string, string> = {
    caption: '文案变更', tags: '标签变更', tag: '标签变更', video: '视频替换', document: '文件替换',
    media: '媒体替换', caption_and_video: '文案与视频变更', both: '文案与媒体变更',
  }
  if (map[kind]) return map[kind]
  if (item.old_caption !== undefined && item.new_caption !== undefined && item.old_caption !== item.new_caption && item.document_id) return '文案/视频变更'
  if (item.old_caption !== undefined && item.new_caption !== undefined && item.old_caption !== item.new_caption) return '文案变更'
  return '内容变更'
}

function statusLabel(status: string) {
  const map: Record<string, string> = { pending: '待处理', applied: '已处理', ignored: '已忽略', auto_applied: '已自动应用', resolved: '已处理' }
  return map[status] || status || '待处理'
}

function statusClass(status: string) {
  if (status === 'pending' || !status) return 'warn'
  if (status === 'ignored') return ''
  return 'completed'
}

function extractTags(text?: string) {
  return text ? [...new Set(text.match(/#[^\s#，。！？,!?]+/g) || [])] : []
}

const tagDiff = computed(() => (item: MessageRevisionView) => {
  const oldTags = new Set(extractTags(item.old_caption))
  const newTags = new Set(extractTags(item.new_caption))
  const added = [...newTags].filter(t => !oldTags.has(t))
  const removed = [...oldTags].filter(t => !newTags.has(t))
  return { added, removed }
})

function isOpen(status: string) {
  return !status || status === 'pending'
}
</script>

<template>
  <Drawer :title="'回查编辑变更 · ' + (sourceTitle || '订阅 #' + sourceId)" @close="emit('close')">
    <section class="inset stack tight">
      <strong>回查最近消息</strong>
      <div class="row mode-row">
        <button type="button" :class="{ primary: mode === 'recent' }" @click="mode = 'recent'">按最近条数</button>
        <button type="button" :class="{ primary: mode === 'hours' }" @click="mode = 'hours'">按回看时长</button>
      </div>
      <div class="grid2">
        <label v-if="mode === 'recent'">最近消息条数
          <input v-model.number="recent" type="number" min="1" max="5000">
        </label>
        <label v-else>回查最近小时数
          <input v-model.number="lookbackHours" type="number" min="1" max="720">
        </label>
        <div class="recheck-btn-wrap">
          <button type="button" class="primary" :disabled="busy" @click="recheck"><RefreshCw />{{ busy ? '回查中…' : '开始回查' }}</button>
        </div>
      </div>
      <small class="muted">回查不会推进订阅监听水位，也不会自动移动或覆盖已完成的文件；仅浏览量变化不计为内容变更。</small>
    </section>

    <div class="toolbar">
      <select v-model="statusFilter" aria-label="变更处理状态" @change="load">
        <option value="pending">仅待处理</option>
        <option value="all">全部状态</option>
        <option value="applied">已处理</option>
        <option value="ignored">已忽略</option>
      </select>
      <span class="pill push">共 {{ total }} 条</span>
    </div>

    <div class="revision-list stack">
      <article v-for="item in items" :key="item.id" class="revision-card panel">
        <div class="row split">
          <div class="row gap-8">
            <strong>消息 #{{ item.msg_id }}</strong>
            <span class="pill vip">{{ kindLabel(item) }}</span>
          </div>
          <span class="pill" :class="statusClass(item.status)">{{ statusLabel(item.status) }}</span>
        </div>
        <small class="muted">
          版本 v{{ item.revision }}<template v-if="item.edit_date"> · 编辑于 {{ when(item.edit_date) }}</template><template v-else-if="item.created_at"> · 记录于 {{ when(item.created_at) }}</template>
        </small>

        <div v-if="item.old_caption !== undefined || item.new_caption !== undefined" class="caption-diff stack tight">
          <div v-if="item.old_caption" class="diff-block old">
            <small class="muted">原文案</small>
            <p>{{ item.old_caption.slice(0, 260) }}</p>
          </div>
          <div v-if="item.new_caption" class="diff-block new">
            <small class="muted">新文案</small>
            <p>{{ item.new_caption.slice(0, 260) }}</p>
          </div>
          <div v-if="tagDiff(item).added.length || tagDiff(item).removed.length" class="row tag-changes">
            <span v-for="tag in tagDiff(item).added" :key="'add-' + tag" class="pill completed">+ {{ tag }}</span>
            <span v-for="tag in tagDiff(item).removed" :key="'rm-' + tag" class="pill failed">− {{ tag }}</span>
          </div>
        </div>

        <div v-if="item.file_name || item.document_id" class="row file-change muted">
          <FileDiff />
          <span class="clip">{{ item.file_name || ('文档 ' + item.document_id) }}</span>
        </div>

        <div v-if="isOpen(item.status)" class="row rev-actions">
          <button type="button" :disabled="actingId === item.id" title="更新尚未领取的待下载任务路由与规则" @click="apply(item, 'update_pending')">
            <CheckCircle2 />更新待下载路由
          </button>
          <button type="button" class="keep-btn" :disabled="actingId === item.id" title="保留已下载的原片，用新视频版本另存重下" @click="apply(item, 'redownload_keep_both')">
            <Split />保留原片并另存重下
          </button>
          <button type="button" class="plain danger" :disabled="actingId === item.id" @click="apply(item, 'ignore')">
            <EyeOff />忽略
          </button>
        </div>
      </article>

      <div v-if="!items.length" class="empty">
        <XCircle />
        <strong>{{ loading ? '正在读取变更记录…' : '暂无符合条件的消息变更' }}</strong>
        <small>点击上方「开始回查」主动检查最近消息的文案、标签或视频替换情况。</small>
      </div>
    </div>

    <template #footer>
      <button type="button" @click="emit('close')">关闭</button>
    </template>
  </Drawer>
</template>

<style scoped>
.mode-row { gap: 6px; }
.mode-row button { min-height: 32px; padding: 4px 12px; font-size: 12.5px; }
.recheck-btn-wrap { display: flex; align-items: flex-end; height: 100%; }
.revision-list { max-height: 100%; }
.revision-card { padding: 12px; display: grid; gap: 8px; }
.caption-diff { gap: 6px; }
.diff-block { padding: 7px 10px; border-radius: var(--radius-xs); font-size: 12.5px; }
.diff-block p { margin: 2px 0 0; white-space: pre-wrap; word-break: break-word; }
.diff-block.old { background: color-mix(in srgb, var(--rose) 55%, transparent); }
.diff-block.new { background: color-mix(in srgb, var(--mint) 65%, transparent); }
.tag-changes { flex-wrap: wrap; gap: 5px; }
.file-change { font-size: 12px; gap: 6px; }
.file-change svg { width: 14px; height: 14px; flex: none; }
.rev-actions { flex-wrap: wrap; gap: 6px; padding-top: 4px; border-top: 0.5px solid var(--edge); }
.keep-btn { border-color: color-mix(in srgb, var(--solid) 40%, var(--edge)); color: var(--blue); font-weight: 540; }
</style>
