<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import {
  ArrowDown, ArrowUp, ArrowUpToLine, ChevronDown, ChevronRight, Cloud, CloudDownload, Copy, Download,
  Film, FolderSync, GripVertical, HardDrive, Layers, MoreHorizontal, Pause, Play, RefreshCw, RotateCcw,
  Search, ShieldCheck, Square, Timer, Trash2, Wand2, X,
} from 'lucide-vue-next'
import { api, appUrl, bytes, bytesFixed, dashboard, duration, errorText, live, notify, onPush, percent, post, put, query, rate, refresh, repeat, RequestError, run, usePage, when } from './api'
import { appEyebrow, currentMediaServerLabel, currentPlatform } from './platform'
import type {
  CompletionActionKind, CompletionActionRule, CompletionTrigger, QueueEstimate, QueueOrderConfig,
  QueueOrderMode, ReorgSummary, RecoveryStateView, Task, TaskGroupSummary,
} from './models'
import { reasons, statuses } from './models'
import TaskCover from './TaskCover.vue'
import Pager from './Pager.vue'
import ReorgDialog from './ReorgDialog.vue'
import AssetDetailDrawer from './AssetDetailDrawer.vue'
import { taskStorage, videoName } from './videoStorage'

type Scope = 'active' | 'history'
const props = defineProps<{
  embedded?: boolean
  forcedScope?: Scope
}>()
const route = useRoute()
const showCovers = ref(true)
try { showCovers.value = localStorage.getItem('tg_queue_show_covers') !== '0' } catch { /* 隐私模式 */ }
watch(showCovers, value => {
  try { localStorage.setItem('tg_queue_show_covers', value ? '1' : '0') } catch { /* 隐私模式 */ }
})

function statusFromQuery() {
  return typeof route.query.status === 'string' ? route.query.status : ''
}

const initStatus = statusFromQuery()
const scope = ref<Scope>(props.forcedScope || (['completed', 'cancelled'].includes(initStatus) ? 'history' : 'active'))
const filter = ref(initStatus)
const source = ref('')
const keyword = ref(typeof route.query.q === 'string' ? route.query.q : '')
const debouncedKeyword = ref(keyword.value)

const activeFilters = ['', 'downloading', 'moving', 'pending', 'paused', 'failed']
const historyFilters = ['', 'completed', 'cancelled']
const currentFilters = computed(() => (scope.value === 'active' ? activeFilters : historyFilters))

watch(
  () => props.forcedScope,
  next => {
    if (!next || next === scope.value) return
    scope.value = next
    const qStatus = statusFromQuery()
    const allowed = next === 'active' ? activeFilters : historyFilters
    filter.value = allowed.includes(qStatus) ? qStatus : ''
  },
)

watch(
  () => route.query.status,
  val => {
    const next = typeof val === 'string' ? val : ''
    const allowed = scope.value === 'active' ? activeFilters : historyFilters
    if (allowed.includes(next)) filter.value = next
  },
)

const { rows, page, pages, total, load, loading } = usePage<Task>(() =>
  'tasks' + query({ scope: scope.value, status: filter.value, source_id: source.value, q: debouncedKeyword.value }),
)
const tasks = computed(() => rows.value.map(row => ({ ...row, ...live.value.get(row.id), storage: taskStorage(row) })))
const groupTaskRows = ref<Record<string, Task[]>>({})
const groupLoading = ref<Record<string, boolean>>({})
const expandedTask = ref<number>()
const selected = ref<number[]>([])
const busy = ref(false)
const openMenuId = ref<number | null>(null)
const reorgPreview = ref<ReorgSummary>()
const batchFeedback = ref<{ label: string; affected: number; failed: { id: number; message: string }[] }>()

type DriveAccount = { id: string; provider: string; email?: string; folder?: string }
const driveAccounts = ref<DriveAccount[]>([])

async function loadDriveAccounts() {
  try {
    const res = await api<{ accounts?: DriveAccount[] }>('drive')
    driveAccounts.value = res.accounts || []
  } catch { /* 未配置网盘或离线时忽略 */ }
}

function driveLabel(acc: DriveAccount) {
  const base = acc.provider === 'onedrive' ? 'OneDrive' : 'Google Drive'
  return driveAccounts.value.length > 1 && acc.email ? `${base} (${acc.email})` : base
}

function canSwitchDestination(t: (typeof tasks.value)[number]) {
  if (t.status === 'pending') return true
  return (t.status === 'paused' || t.status === 'failed') && !t.downloaded_bytes
}

function isAccountSelected(t: (typeof tasks.value)[number], acc: DriveAccount) {
  if (!t.storage.direct) return false
  if (t.destination?.provider !== acc.provider) return false
  if (t.destination?.account && acc.email) return t.destination.account === acc.email
  return driveAccounts.value.filter(a => a.provider === acc.provider).length <= 1
}

async function switchTaskDestination(t: Task, destination: string, label: string) {
  openMenuId.value = null
  if (busy.value) return
  busy.value = true
  await run(async () => {
    await post(`tasks/${t.id}/destination`, { destination })
    await load()
  }, `已切换为${label}`)
  busy.value = false
}

type BatchResponse = {
  affected: number
  succeeded_ids?: number[]
  errors?: Record<string, string>
  failed?: { id: number; message: string }[]
  warnings?: Record<string, string[]>
}

function applyBatchReceipt(label: string, res: BatchResponse) {
  const succeeded = new Set(res.succeeded_ids || [])
  const failedItems = res.failed?.length
    ? res.failed
    : Object.entries(res.errors || {}).map(([k, v]) => ({ id: Number(k), message: v }))
  if (failedItems.length) {
    batchFeedback.value = { label, affected: res.affected, failed: failedItems }
    selected.value = failedItems.map(f => f.id).filter(n => !Number.isNaN(n))
    notify(`${label}：成功 ${res.affected} 项，失败 ${failedItems.length} 项`, true)
  } else {
    batchFeedback.value = undefined
    selected.value = succeeded.size ? selected.value.filter(id => !succeeded.has(id)) : []
    notify(`${label}：已处理 ${res.affected} 项`)
  }
}

async function previewReorg() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const sid = source.value ? Number(source.value) : 0
    reorgPreview.value = await post<ReorgSummary>('archive/reorg', { dry_run: true, source_id: sid })
  })
  busy.value = false
}

async function executeReorg() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const sid = source.value ? Number(source.value) : 0
    const res = await post<ReorgSummary>('archive/reorg', {
      dry_run: false,
      source_id: sid,
      plan_hash: reorgPreview.value?.plan_hash || '',
    })
    reorgPreview.value = res
    await load()
    await refresh()
    notify(`已完成整理：移动 ${res.renamed} 项，刷新 ${res.refreshed} 项，跳过 ${res.skipped} 项${res.conflicts ? `，冲突 ${res.conflicts} 项` : ''}`)
  })
  busy.value = false
}
const nowSec = ref(Date.now() / 1000)

// 模态框状态：全局暂停、已完成任务重新下载策略、删除记录/本地文件分级
const pauseModal = ref<HTMLDialogElement>()
const pauseMode = ref<'graceful' | 'immediate'>('graceful')
const pauseDuration = ref<'manual' | '1h' | 'tonight'>('manual')

const redownloadModal = ref<HTMLDialogElement>()
const redownloadTargets = ref<number[]>([])
const redownloadStrategy = ref<'overwrite' | 'keep_both'>('overwrite')

const deleteModal = ref<HTMLDialogElement>()
const deleteTargets = ref<Task[]>([])
const deleteWithFiles = ref(false)
const deleteClearDedup = ref(false)

const all = computed(() => !!rows.value.length && selected.value.length === rows.value.length)
const activeTotal = computed(() => {
  const c = dashboard.value?.counts || {}
  return (c.downloading || 0) + (c.moving || 0) + (c.pending || 0) + (c.paused || 0) + (c.failed || 0)
})
const historyTotal = computed(() => {
  const c = dashboard.value?.counts || {}
  return (c.completed || 0) + (c.cancelled || 0)
})
const resumeCountdown = computed(() => Math.max(0, (dashboard.value?.download_resume_at || 0) - nowSec.value))

function statusCount(s: string) {
  const counts = dashboard.value?.counts
  if (!counts) return 0
  if (!s) return scope.value === 'active' ? activeTotal.value : historyTotal.value
  return counts[s] || 0
}

function sourceTitle(t: Task) {
  return dashboard.value?.source_titles?.[String(t.source_id)]
    || dashboard.value?.sources?.find(s => s.id === t.source_id)?.title
    || t.peer_key
}

function parsedTags(t: Task): string[] {
  if (!t.matched_tags_json) return []
  try {
    const arr = JSON.parse(t.matched_tags_json)
    return Array.isArray(arr) ? arr.map(String).filter(Boolean) : []
  } catch {
    return []
  }
}

function switchScope(next: Scope) {
  if (scope.value === next) return
  scope.value = next
  filter.value = ''
}

let kwTimer: number | undefined
watch(keyword, val => {
  window.clearTimeout(kwTimer)
  kwTimer = window.setTimeout(() => { debouncedKeyword.value = val }, 280)
})
onUnmounted(() => window.clearTimeout(kwTimer))

function toggleAll() {
  selected.value = all.value ? [] : rows.value.map(t => t.id)
}
watch(rows, list => { selected.value = selected.value.filter(id => list.some(row => row.id === id)) })
watch([scope, source, filter, debouncedKeyword], () => { selected.value = []; openMenuId.value = null; void load(1) })
onMounted(() => { void load(); void loadDriveAccounts() })
onPush(({ type }) => { if (type === 'task_status' && !loading.value) void load() })

const isGracefulPausing = (t: Task) => t.status === 'downloading' && t.pause_reason === 'user'

// 全局暂停与恢复
async function clickGlobalPause() {
  if (busy.value) return
  if (dashboard.value?.download_paused) {
    busy.value = true
    await run(async () => {
      await post('downloader/resume')
      await Promise.all([load(), refresh()])
    }, '已恢复下载队列')
    busy.value = false
    return
  }
  const activeCount = dashboard.value?.counts?.downloading || 0
  if (activeCount === 0) {
    busy.value = true
    await run(async () => {
      await post('downloader/pause', { mode: 'graceful' })
      await Promise.all([load(), refresh()])
    }, '已暂停下载队列')
    busy.value = false
    return
  }
  pauseMode.value = 'graceful'
  pauseDuration.value = 'manual'
  pauseModal.value?.showModal()
}

function computeResumeAt(): number {
  const now = Math.floor(Date.now() / 1000)
  if (pauseDuration.value === '1h') return now + 3600
  if (pauseDuration.value === 'tonight') {
    const d = new Date()
    d.setHours(23, 0, 0, 0)
    if (d.getTime() <= Date.now()) d.setDate(d.getDate() + 1)
    return Math.floor(d.getTime() / 1000)
  }
  return 0
}

async function confirmGlobalPause() {
  pauseModal.value?.close()
  busy.value = true
  const resumeAt = computeResumeAt()
  await run(async () => {
    await post('downloader/pause', { mode: pauseMode.value, resume_at: resumeAt })
    await Promise.all([load(), refresh()])
  }, pauseMode.value === 'graceful' ? '将在当前文件下载完成后自动暂停队列' : '已立即停止并暂停下载队列')
  busy.value = false
}

// 兄弟批次连坐检测与提醒
async function confirmBatchImpact(taskId: number, actionLabel: string): Promise<boolean> {
  try {
    const res = await api<{ items: Task[] }>(`tasks/${taskId}/siblings`)
    if (res.items?.length) {
      const names = res.items.slice(0, 3).map(s => s.file_name || `视频 #${s.msg_id}`).join('、')
      const more = res.items.length > 3 ? ` 等 ${res.items.length} 个任务` : ''
      return ask(`执行「${actionLabel}」将中断当前批次，同批正在传输的 ${names}${more} 也会重新排队下载。确定继续？`)
    }
  } catch { /* 忽略探测失败，回退常规确认 */ }
  return ask(`确定对此任务执行「${actionLabel}」？当前未完成的文件进度将重新开始。`)
}

// 单任务主操作与菜单操作
async function boostPriority(id: number) {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    await post(`tasks/${id}/priority`)
    await load()
  }, '已置顶优先下载')
  busy.value = false
}

async function pauseSingle(t: Task, immediate = false) {
  openMenuId.value = null
  if (busy.value) return
  if (t.status === 'downloading' && immediate) {
    if (!await confirmBatchImpact(t.id, '立即中断')) return
  }
  busy.value = true
  const msg = t.status === 'downloading' && !immediate ? '已设为本文件完成后暂停（可随时撤销）' : '任务已暂停'
  await run(async () => {
    await post(`tasks/${t.id}/pause`, { immediate })
    await Promise.all([load(), refresh()])
  }, msg)
  busy.value = false
}

async function resumeSingle(t: Task) {
  openMenuId.value = null
  if (busy.value) return
  busy.value = true
  const msg = isGracefulPausing(t) ? '已撤销暂停，继续保持下载' : '已恢复下载任务'
  await run(async () => {
    await post(`tasks/${t.id}/resume`)
    await Promise.all([load(), refresh()])
  }, msg)
  busy.value = false
}

async function smartRetry(t: Task) {
  openMenuId.value = null
  if (busy.value) return
  busy.value = true
  await run(async () => {
    await post(`tasks/${t.id}/retry`)
    await Promise.all([load(), refresh()])
  }, '已开始智能重试（若临时文件已校验将直接归档）')
  busy.value = false
}

async function retryAllFailed() {
  if (busy.value) return
  const sourceId = Number(source.value) || 0
  const count = statusCount('failed')
  if (!await ask(sourceId ? '确定智能重试当前订阅源下的所有失败任务？' : `确定智能重试全部 ${count} 个失败任务？`)) return
  busy.value = true
  await run(async () => {
    const res = await post<{ affected: number }>('tasks/batch', { action: 'retry_failed', source_id: sourceId })
    notify(`已触发 ${res.affected} 个失败任务智能重试`)
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}

function openRedownloadDialog(targets: Task[]) {
  openMenuId.value = null
  if (!targets.length) return
  if (targets.some(t => t.status === 'completed')) {
    redownloadTargets.value = targets.map(t => t.id)
    redownloadStrategy.value = 'overwrite'
    redownloadModal.value?.showModal()
    return
  }
  void executeRedownload(targets, 'keep_both')
}

async function executeRedownload(targets: Task[], strategy: 'overwrite' | 'keep_both') {
  if (busy.value) return
  if (targets.length === 1 && targets[0].status === 'downloading') {
    if (!await confirmBatchImpact(targets[0].id, '重连下载')) return
  } else if (targets.some(t => t.status === 'downloading')) {
    if (!await ask('选中的任务包含正在下载项，重连将中断当前传输并从头开始，确定继续？')) return
  }
  busy.value = true
  await run(async () => {
    const ids = targets.map(t => t.id)
    if (ids.length === 1) {
      await post(`tasks/${ids[0]}/redownload`, { strategy })
      notify('已重新加入下载队列')
    } else {
      const res = await post<BatchResponse>('tasks/batch', { ids, action: 'redownload', strategy })
      applyBatchReceipt('重新加入队列', res)
    }
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}

async function confirmCompletedRedownload() {
  redownloadModal.value?.close()
  const targets = tasks.value.filter(t => redownloadTargets.value.includes(t.id))
  if (!targets.length && redownloadTargets.value.length) {
    busy.value = true
    await run(async () => {
      const res = await post<BatchResponse>('tasks/batch', {
        ids: redownloadTargets.value,
        action: 'redownload',
        strategy: redownloadStrategy.value,
      })
      applyBatchReceipt('重新加入队列', res)
      await Promise.all([load(), refresh()])
    })
    busy.value = false
    return
  }
  await executeRedownload(targets, redownloadStrategy.value)
}

async function cancelTasks(targets: Task[]) {
  openMenuId.value = null
  if (busy.value || !targets.length) return
  if (targets.length === 1 && targets[0].status === 'downloading') {
    if (!await confirmBatchImpact(targets[0].id, '取消任务')) return
  } else if (!await ask(`确定取消选中的 ${targets.length} 个任务？`)) {
    return
  }
  busy.value = true
  await run(async () => {
    const res = await post<BatchResponse>('tasks/batch', { ids: targets.map(t => t.id), action: 'cancel' })
    applyBatchReceipt('取消任务', res)
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}

const deletableFileTargets = computed(() => deleteTargets.value.filter(t => t.final_path && !t.superseded_by_task_id))
const supersededDeleteTargets = computed(() => deleteTargets.value.filter(t => Boolean(t.superseded_by_task_id)))

function openDeleteDialog(targets: Task[]) {
  openMenuId.value = null
  if (!targets.length) return
  deleteTargets.value = targets
  deleteWithFiles.value = false
  deleteClearDedup.value = false
  deleteModal.value?.showModal()
}

async function confirmDeleteRecords() {
  deleteModal.value?.close()
  if (busy.value || !deleteTargets.value.length) return
  busy.value = true
  await run(async () => {
    const ids = deleteTargets.value.map(t => t.id)
    const wantFiles = deleteWithFiles.value && deletableFileTargets.value.length > 0
    if (ids.length === 1) {
      const res = await api<{ ok?: boolean; warnings?: string[] }>(`tasks/${ids[0]}`, 'DELETE', {
        delete_files: wantFiles,
        clear_dedup: deleteClearDedup.value,
      })
      if (res.warnings?.length) {
        notify(`记录已删除，但伴生文件有警告：${res.warnings.join('；')}`, true)
      } else {
        notify(wantFiles ? '已删除记录及对应本地归档文件' : '已清理任务记录（保留已下载视频）')
      }
      selected.value = []
    } else {
      const res = await post<BatchResponse>('tasks/batch', {
        ids,
        action: 'delete_records',
        delete_files: wantFiles,
        clear_dedup: deleteClearDedup.value,
      })
      const warnCount = Object.keys(res.warnings || {}).length
      applyBatchReceipt(wantFiles ? '删除记录与文件' : '清理任务记录', res)
      if (warnCount && !(res.failed?.length)) {
        notify(`已删除 ${res.affected} 条，其中 ${warnCount} 条伴生文件清理存在警告，请查看运行日志`, true)
      }
    }
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}

async function clearAllCompletedRecords() {
  if (busy.value) return
  if (!await ask(`确定清空所有已完成任务列表记录？（仅清理列表记录，不会删除已归档到${currentMediaServerLabel.value}的视频文件）`)) return
  busy.value = true
  await run(async () => {
    const res = await post<{ affected: number }>('tasks/batch', { action: 'clear_completed', ids: [] })
    notify(`已清理 ${res.affected} 条已完成记录`)
    selected.value = []
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}

async function regenerateMedia(id: number) {
  openMenuId.value = null
  if (busy.value) return
  busy.value = true
  await run(async () => {
    await post(`tasks/${id}/regenerate-media`)
    await load()
  }, '已重新生成视频封面与 NFO 元数据')
  busy.value = false
}

async function refreshMediaLibrary(id: number) {
  openMenuId.value = null
  if (busy.value) return
  busy.value = true
  await run(async () => {
    await post(`tasks/${id}/refresh-media`)
    await load()
  }, '已加入媒体库刷新队列')
  busy.value = false
}

async function copyPath(p: string) {
  try {
    await navigator.clipboard.writeText(p)
    notify('归档路径已复制')
  } catch {
    notify(p)
  }
}

// 批量选择过滤
const selectedTasks = computed(() => tasks.value.filter(t => selected.value.includes(t.id)))
const canBatchPause = computed(() => selectedTasks.value.filter(t => t.status === 'pending' || (t.status === 'downloading' && !isGracefulPausing(t))))
const canBatchResume = computed(() => selectedTasks.value.filter(t => t.status === 'paused' || isGracefulPausing(t)))
const canBatchRetry = computed(() => selectedTasks.value.filter(t => t.status === 'failed'))
const canBatchCancel = computed(() => selectedTasks.value.filter(t => ['pending', 'downloading', 'paused'].includes(t.status)))
const canBatchDelete = computed(() => selectedTasks.value.filter(t => ['completed', 'cancelled', 'failed'].includes(t.status)))
const canBatchRedownload = computed(() => selectedTasks.value.filter(t => ['completed', 'cancelled', 'failed', 'paused'].includes(t.status)))
const canBatchSwitchDest = computed(() => selectedTasks.value.filter(t => canSwitchDestination(t)))
const canBatchToNas = computed(() => canBatchSwitchDest.value.filter(t => t.storage.direct))
const canBatchToCloud = computed(() => canBatchSwitchDest.value.filter(t => !t.storage.direct))

async function batchSwitchDestination(destination: string, label: string) {
  if (busy.value || !canBatchSwitchDest.value.length) return
  busy.value = true
  await run(async () => {
    const res = await post<BatchResponse>('tasks/batch', {
      ids: canBatchSwitchDest.value.map(t => t.id),
      action: 'destination',
      destination,
    })
    applyBatchReceipt(`切换为${label}`, res)
    await load()
  })
  busy.value = false
}

async function batchPause() {
  if (busy.value || !canBatchPause.value.length) return
  busy.value = true
  await run(async () => {
    const res = await post<BatchResponse>('tasks/batch', { ids: canBatchPause.value.map(t => t.id), action: 'pause', immediate: false })
    applyBatchReceipt('批量暂停', res)
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}

async function batchResume() {
  if (busy.value || !canBatchResume.value.length) return
  busy.value = true
  await run(async () => {
    const res = await post<BatchResponse>('tasks/batch', { ids: canBatchResume.value.map(t => t.id), action: 'resume' })
    applyBatchReceipt('批量恢复', res)
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}

async function batchRetry() {
  if (busy.value || !canBatchRetry.value.length) return
  busy.value = true
  await run(async () => {
    const res = await post<BatchResponse>('tasks/batch', { ids: canBatchRetry.value.map(t => t.id), action: 'retry' })
    applyBatchReceipt('批量重试', res)
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}
function closeModalOnBackdrop(e: MouseEvent, dlg?: HTMLDialogElement) {
  if (!dlg || e.target !== dlg) return
  const rect = dlg.getBoundingClientRect()
  if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
    dlg.close()
  }
}

function taskProgressText(t: Task & { storage?: ReturnType<typeof taskStorage> }) {
  const base = t.status === 'completed'
    ? bytes(t.file_size)
    : `${bytesFixed(t.downloaded_bytes)} / ${bytes(t.file_size)} · ${percent(t.downloaded_bytes, t.file_size)}%`
  if (t.status === 'downloading') {
    const eta = t.eta_sec && t.eta_sec > 0 ? `剩余 ${duration(t.eta_sec)}` : '估算中…'
    return `${base} · ${rate(t.speed_bps)} · ${eta}`
  }
  if (t.status === 'moving') return `${base} · 校验归档中…`
  if (t.status === 'completed' && !(t.storage?.direct)) {
    return `${base} · ${t.nfo_generated ? '已生成 NFO' : '无 NFO'} · ${t.poster_generated ? '已生成封面' : '无封面'}`
  }
  return base
}

defineExpose({
  busy,
  loading,
  clickGlobalPause,
  retryAllFailed,
  previewReorg,
  clearAllCompletedRecords,
  reload: () => load(),
})

// =========================================================================
// #03 / #04 智能排序与手动拖拽排序
// =========================================================================
const orderModes: { value: QueueOrderMode; label: string; hint: string }[] = [
  { value: 'fifo', label: '先入先出', hint: '按任务加入时间先后依次下载' },
  { value: 'small_first', label: '小文件优先', hint: '小体积文件优先完成，快速清空队列' },
  { value: 'large_first', label: '大文件优先', hint: '优先安排大体积影片下载' },
  { value: 'msg_newest', label: '消息最新', hint: '优先下载 Telegram 最新消息' },
  { value: 'msg_oldest', label: '消息最旧', hint: '优先补齐历史较早的消息' },
  { value: 'manual', label: '手动排序', hint: '拖动待下载任务或使用上移/下移按钮调整顺序' },
]
const toolsOpen = ref(false)
const orderConfig = ref<QueueOrderConfig>({ mode: 'fifo', revision: 0, starvation_guard: true })
const manualList = ref<Task[]>([])
const draggingId = ref<number>()
const manualLoading = ref(false)
const canManualReorder = computed(() => scope.value === 'active' && orderConfig.value.mode === 'manual' && !keyword.value && !filter.value && !source.value)

async function loadOrder() {
  try {
    orderConfig.value = await api<QueueOrderConfig>('queue/order')
  } catch { /* 接口未就绪时保留默认 */ }
}

async function changeOrderMode(ev: Event) {
  const mode = (ev.target as HTMLSelectElement).value as QueueOrderMode
  try {
    orderConfig.value = await put<QueueOrderConfig>('queue/order', { mode, starvation_guard: orderConfig.value.starvation_guard })
    if (mode === 'manual') void loadManualList()
    await load()
    notify('队列排序已切换为「' + (orderModes.find(m => m.value === mode)?.label || mode) + '」')
  } catch (e) {
    notify(errorText(e), true)
    await loadOrder()
  }
}

async function loadManualList() {
  manualLoading.value = true
  try {
    const res = await api<{ items?: Task[] }>('tasks' + query({ scope: 'active', status: 'pending', page: 1, page_size: 300 }))
    manualList.value = (res.items || []).filter(t => t.status === 'pending')
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    manualLoading.value = false
  }
}

// 根据可视邻居计算 before_id / after_id；priority 不同时不可跨层移动
async function reorderTask(taskId: number, targetNeighborId: number, position: 'before' | 'after') {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const body: { task_id: number; before_id?: number; after_id?: number; revision: number } = {
      task_id: taskId,
      revision: orderConfig.value.revision,
    }
    if (position === 'before') body.before_id = targetNeighborId
    else body.after_id = targetNeighborId
    try {
      const res = await post<{ manual_rank: number; revision: number }>('queue/reorder', body)
      orderConfig.value.revision = res.revision
    } catch (err) {
      if (err instanceof RequestError && err.status === 409) {
        notify('队列顺序已被其他客户端修改，正在重新加载最新顺序', true)
        await loadOrder()
        await loadManualList()
        await load()
        return
      }
      throw err
    }
    await Promise.all([loadOrder(), loadManualList(), load()])
  })
  busy.value = false
}

async function movePending(id: number, dir: -1 | 1) {
  if (busy.value) return
  if (canManualReorder.value && groupBy.value === 'none') {
    // 手动模式且同优先级相邻任务可换
    const localIdx = manualList.value.findIndex(t => t.id === id)
    const neighborIdx = localIdx + dir
    if (localIdx >= 0 && neighborIdx >= 0 && neighborIdx < manualList.value.length) {
      const target = manualList.value[neighborIdx]
      await reorderTask(id, target.id, dir === -1 ? 'before' : 'after')
      return
    }
  }
  // 普通模式或组内使用置顶优先接口作为上移语义
  if (dir === -1) await boostPriority(id)
}

async function onDropPending(ev: DragEvent, target: Task) {
  ev.preventDefault()
  const draggedId = draggingId.value
  draggingId.value = undefined
  if (!draggedId || draggedId === target.id || busy.value) return
  const list = groupBy.value !== 'none' && openGroups.value.size ? pendingReorderPool.value : manualList.value
  const t = list.find(x => x.id === draggedId) || tasks.value.find(x => x.id === draggedId)
  if (t && (t.priority || 0) !== (target.priority || 0)) {
    notify('仅允许在同一置顶层内调整手动排序', true)
    return
  }
  const fromIdx = list.findIndex(x => x.id === draggedId)
  const toIdx = list.findIndex(x => x.id === target.id)
  // 若拖拽项原本在目标后面，移到目标前面；否则移到目标后面
  const position = fromIdx > toIdx ? 'before' : 'after'
  await reorderTask(draggedId, target.id, position)
}

const pendingReorderPool = computed(() => tasks.value.filter(t => t.status === 'pending'))
const manualListWithStorage = computed(() =>
  manualList.value.map(row => ({ ...row, ...live.value.get(row.id), storage: taskStorage(row) })),
)
repeat(() => {
  nowSec.value = Date.now() / 1000
  if (!loading.value && !busy.value && !document.hidden) {
    void load()
    if (canManualReorder.value && !draggingId.value) void loadManualList()
    if (groupBy.value !== 'none') {
      for (const key of openGroups.value) void loadGroupTasks(key)
    }
  }
}, 4500)
function onDragStart(ev: DragEvent, id: number) {
  draggingId.value = id
  ev.dataTransfer?.setData('text/plain', String(id))
  if (ev.dataTransfer) ev.dataTransfer.effectAllowed = 'move'
}

// =========================================================================
// #05 剩余时间预估
// =========================================================================
const queueEstimate = ref<QueueEstimate>()
async function loadEstimate() {
  try {
    queueEstimate.value = await api<QueueEstimate>('queue/estimate')
  } catch {
    queueEstimate.value = dashboard.value?.queue_estimate
  }
}
const effectiveEstimate = computed(() => queueEstimate.value || dashboard.value?.queue_estimate)
const etaText = computed(() => {
  const est = effectiveEstimate.value
  if (!est) return '正在估算剩余时间…'
  if (est.status_reason) {
    const reasonMap: Record<string, string> = {
      paused: '队列已暂停，恢复后重新估算',
      warming_up: '正在采集速率样本，稍后给出预估',
      sample_warmup: '正在采集速率样本，稍后给出预估',
      network_error: '网络异常，等待自动恢复',
      manual_paused: '手动暂停中',
    }
    if (reasonMap[est.status_reason]) return reasonMap[est.status_reason]
    if (est.eta_sec != null && est.eta_sec >= 0) return `预计还需约 ${duration(est.eta_sec)}`
    return '正在整理队列与速率样本…'
  }
  if (est.eta_sec != null && est.eta_sec > 0) return `预计剩余 ${duration(est.eta_sec)}`
  if ((est.remaining_bytes || 0) === 0 && (est.pending_count || 0) === 0) return '当前队列已全部完成'
  return '速率样本不足，估算中…'
})
const finishClock = computed(() => {
  const f = effectiveEstimate.value?.finish_at
  if (!f) return ''
  return new Date(f * 1000).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })
})

// =========================================================================
// #06 任务分组
// =========================================================================
type GroupBy = 'none' | 'source' | 'intake' | 'date' | 'category'
const groupBy = ref<GroupBy>('none')
const groups = ref<TaskGroupSummary[]>([])
const groupsLoading = ref(false)
const openGroups = ref<Set<string>>(new Set())

async function loadGroups() {
  if (groupBy.value === 'none') { groups.value = []; return }
  groupsLoading.value = true
  try {
    const res = await api<{ by: string; items?: TaskGroupSummary[] }>('queue/groups' + query({ by: groupBy.value, scope: scope.value }))
    groups.value = res.items || []
  } catch (e) {
    groups.value = []
    notify(errorText(e), true)
  } finally {
    groupsLoading.value = false
  }
}

async function onGroupByChange(ev: Event) {
  groupBy.value = (ev.target as HTMLSelectElement).value as GroupBy
  openGroups.value = new Set()
  groupTaskRows.value = {}
  await loadGroups()
}

async function toggleGroup(key: string) {
  const next = new Set(openGroups.value)
  if (next.has(key)) next.delete(key)
  else {
    next.add(key)
    await loadGroupTasks(key)
  }
  openGroups.value = next
}

async function loadGroupTasks(key: string) {
  if (groupBy.value === 'none') return
  groupLoading.value = { ...groupLoading.value, [key]: true }
  try {
    const res = await api<{ items?: Task[] }>('tasks' + query({
      group_by: groupBy.value,
      group_key: key,
      scope: scope.value,
      page: 1,
      page_size: 200,
    }))
    groupTaskRows.value = { ...groupTaskRows.value, [key]: (res.items || []).map(row => ({ ...row, ...live.value.get(row.id), storage: taskStorage(row) })) }
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    groupLoading.value = { ...groupLoading.value, [key]: false }
  }
}

async function groupAction(g: TaskGroupSummary, action: 'pause' | 'resume' | 'retry' | 'cancel') {
  if (busy.value || groupBy.value === 'none') return
  busy.value = true
  try {
    const res = await post<{ affected: number; skipped: number }>('queue/groups/action', {
      group_by: groupBy.value,
      group_key: g.group_key,
      action,
      scope: scope.value,
    })
    notify(`分组操作完成：影响 ${res.affected} 个任务${res.skipped ? `，跳过 ${res.skipped} 个` : ''}`)
    await Promise.all([loadGroups(), loadGroupTasks(g.group_key), load(), refresh()])
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    busy.value = false
  }
}

function groupProgress(g: TaskGroupSummary) {
  return g.total_bytes > 0 ? Math.min(100, Math.round((g.downloaded_bytes || 0) * 100 / g.total_bytes)) : 0
}

// =========================================================================
// #09 导出任务列表
// =========================================================================
const exportOpen = ref(false)
function exportUrl(format: 'csv' | 'json' | 'txt') {
  return appUrl('api/task-exports' + query({ format, scope: scope.value, source_id: source.value || 0, q: debouncedKeyword.value }))
}

// =========================================================================
// #10 下载完成后动作
// =========================================================================
const actionOpen = ref(false)
const rules = ref<CompletionActionRule[]>([])
const selectedActions = ref<CompletionActionKind[]>(['notify_summary'])
const actionTrigger = ref<CompletionTrigger>('all_terminal')
const actionBusy = ref(false)
const actionOptions: { value: CompletionActionKind; label: string }[] = [
  { value: 'notify_summary', label: '发送完成汇总' },
  { value: 'pause_claiming', label: '停止继续领取' },
  { value: 'reorg_preview', label: '生成整理预览' },
  { value: 'refresh_media', label: '刷新媒体库' },
]

async function loadCompletionActions() {
  try {
    const res = await api<{ items?: CompletionActionRule[] }>('completion-actions')
    rules.value = res.items || []
  } catch { rules.value = [] }
}
async function toggleActionOpen() {
  actionOpen.value = !actionOpen.value
  exportOpen.value = false
  if (actionOpen.value) await loadCompletionActions()
}
async function saveCompletionRule() {
  if (actionBusy.value || !selectedActions.value.length) return
  actionBusy.value = true
  try {
    await post('completion-actions', {
      scope: 'current_active',
      trigger: actionTrigger.value,
      actions: selectedActions.value,
    })
    notify('本批完成后动作已设置')
    await loadCompletionActions()
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    actionBusy.value = false
  }
}
async function deleteCompletionRule(id: string) {
  actionBusy.value = true
  try {
    await api('completion-actions/' + encodeURIComponent(id), 'DELETE')
    rules.value = rules.value.filter(r => r.id !== id)
    notify('已移除完成后动作规则')
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    actionBusy.value = false
  }
}

// =========================================================================
// #25 编码复核决策
// =========================================================================
const codecBusy = ref<number>()
async function codecDecision(t: Task, action: 'publish' | 'discard') {
  if (codecBusy.value || busy.value) return
  if (action === 'discard' && !await ask('确定丢弃该任务的暂存文件？文件将被删除且不会入库。')) return
  codecBusy.value = t.id
  await run(async () => {
    await post(`tasks/${t.id}/codec-decision`, { action })
    await Promise.all([load(), refresh()])
  }, action === 'publish' ? '已允许发布入库，任务继续归档流程' : '已丢弃暂存文件')
  codecBusy.value = undefined
}

// 打开已完成任务的资产详情
const detailAssetId = ref<number>()
const detailInitial = ref<{ file_name: string; source_id: number; file_size: number; duration_sec?: number; width?: number; height?: number; final_path?: string; caption?: string; source_title?: string; completed_at?: number; msg_id?: number; peer_key?: string }>()
async function openTaskAsset(t: Task) {
  try {
    const res = await api<{ items?: { id: number; task_id?: number; file_name: string }[] }>(
      'assets' + query({ q: t.file_name || '', page: 1, page_size: 30 }),
    )
    const hit = (res.items || []).find(a => a.task_id === t.id || a.file_name === t.file_name) || (res.items || [])[0]
    if (hit) {
      detailAssetId.value = hit.id
      detailInitial.value = { ...t, completed_at: t.completed_at ?? undefined }
      return
    }
  } catch { /* 继续提示 */ }
  notify('未找到该任务对应的媒体库资产索引，可直接在「媒体库」标签中浏览', true)
}

// =========================================================================
// #50 异常自愈状态条
// =========================================================================
const recovery = ref<{ states: RecoveryStateView[]; blocked_tasks: number; manual_paused: boolean; next_check_at: number | null }>()
const recoveryChecking = ref(false)
const recoveryScopeLabels: Record<string, string> = {
  network: '网络连接',
  storage: '存储挂载',
  proxy: '代理通道',
  cooldown: '冷却退避',
  telegram: 'Telegram 会话',
}
function recoveryLabel(r: RecoveryStateView) {
  const scopeName = recoveryScopeLabels[r.scope] || r.scope
  return `${scopeName}恢复中` + (r.attempt > 1 ? `（第 ${r.attempt} 次尝试）` : '')
}
function nextRecoveryCountdown() {
  const n = recovery.value?.next_check_at
  if (!n) return ''
  const sec = Math.max(0, Math.round(n - nowSec.value))
  return sec > 0 ? duration(sec) : '即将'
}
async function loadRecovery() {
  try {
    recovery.value = await api<typeof recovery.value>('recovery/status')
  } catch { /* 后端未开启或尚未返回 */ }
}
async function triggerRecoveryCheck() {
  if (recoveryChecking.value) return
  recoveryChecking.value = true
  try {
    const res = await post<{ states: RecoveryStateView[]; resumed_tasks: number; message: string }>('recovery/check')
    recovery.value = { ...(recovery.value || { states: [], blocked_tasks: 0, manual_paused: false, next_check_at: null }), states: res.states || [] }
    notify(res.message || (res.resumed_tasks ? `已恢复 ${res.resumed_tasks} 个受阻任务` : '已执行恢复检查'))
    await Promise.all([load(), loadRecovery(), refresh()])
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    recoveryChecking.value = false
  }
}

watch([scope, filter, source], () => {
  if (groupBy.value !== 'none') void loadGroups()
  if (canManualReorder.value) void loadManualList()
})
watch(() => orderConfig.value.mode, m => { if (m === 'manual' && canManualReorder.value) void loadManualList() })

onMounted(() => {
  void loadOrder()
  void loadEstimate()
  void loadCompletionActions()
  void loadRecovery()
})
onPush(({ type }) => {
  if (type === 'task_status') {
    void loadEstimate()
    if (groupBy.value !== 'none') void loadGroups()
  }
})
repeat(() => {
  if (document.hidden) return
  void loadEstimate()
  void loadRecovery()
  if (groupBy.value !== 'none') void loadGroups()
}, 6000)
</script>
<template>
  <div class="stack" :class="{ 'page-view': !embedded }" @click="openMenuId = null">
    <div v-if="!embedded" class="page-head">
      <div>
        <span class="eyebrow">{{ appEyebrow(currentPlatform) }} · 任务调度</span>
        <h2>下载队列</h2>
      </div>
      <div class="hub-actions">
        <button v-if="dashboard?.download_paused" class="primary" :disabled="busy" @click="clickGlobalPause">
          <Play />{{ dashboard.download_pausing ? '取消待暂停' : '继续下载' }}
        </button>
        <button v-else class="btn-warn" :disabled="busy" @click="clickGlobalPause">
          <Pause />暂停队列
        </button>
        <button v-if="(dashboard?.counts?.failed || 0) > 0" :disabled="busy" @click="retryAllFailed">
          <RotateCcw />重试全部失败 ({{ dashboard?.counts?.failed }})
        </button>
        <button :disabled="loading" @click="load()"><RefreshCw />刷新</button>
        <button v-if="scope === 'history' && (dashboard?.counts?.completed || 0) > 0" :disabled="busy" @click="previewReorg">
          <FolderSync />按规则整理已下载
        </button>
        <button v-if="scope === 'history' && (dashboard?.counts?.completed || 0) > 0" class="btn-danger" :disabled="busy" @click="clearAllCompletedRecords">
          <Trash2 />清空已完成记录
        </button>
      </div>
    </div>

    <div v-if="dashboard?.download_paused" class="notice warn row split">
      <span v-if="dashboard.download_pausing">
        队列已设为<strong>安全暂停</strong>：正在等待当前文件传输完成后停下，已下载进度不会白费。
        <template v-if="resumeCountdown > 0">（将在 {{ duration(resumeCountdown) }} 后自动恢复）</template>
      </span>
      <span v-else>
        下载队列已暂停，等待中的任务不会启动传输。
        <template v-if="resumeCountdown > 0">（定时恢复倒计时：<strong>{{ duration(resumeCountdown) }}</strong>）</template>
      </span>
      <button class="primary" :disabled="busy" @click="clickGlobalPause"><Play />立即继续</button>
    </div>

    <!-- #50 异常自愈状态条 -->
    <div v-if="recovery && (recovery.states?.length || recovery.blocked_tasks > 0)" class="notice recovery-bar">
      <ShieldCheck />
      <div class="grow">
        <strong>异常自愈保护中</strong>
        <span class="recovery-detail">
          <template v-if="recovery.states?.length">{{ recovery.states.map(recoveryLabel).join(' · ') }}</template>
          <template v-if="recovery.blocked_tasks"> · 受阻任务 {{ recovery.blocked_tasks }} 个</template>
          <template v-if="nextRecoveryCountdown()"> · 下次检查倒计时：{{ nextRecoveryCountdown() }}</template>
        </span>
      </div>
      <button type="button" class="small-btn" :disabled="recoveryChecking" @click="triggerRecoveryCheck">
        <RefreshCw />{{ recoveryChecking ? '检查中…' : '立即检查' }}
      </button>
    </div>

    <!-- #05 剩余时间预估 -->
    <div v-if="scope === 'active'" class="eta-bar" :class="{ paused: dashboard?.download_paused }">
      <Timer class="eta-icon" />
      <strong class="eta-title">{{ etaText }}</strong>
      <template v-if="effectiveEstimate">
        <span v-if="finishClock && effectiveEstimate.eta_sec" class="muted">预计完成 {{ finishClock }}</span>
        <span class="eta-sep">·</span>
        <span>剩余体积 <b>{{ bytes(effectiveEstimate.remaining_bytes) }}</b></span>
        <span class="eta-sep">·</span>
        <span>有效速率 <b>{{ rate(effectiveEstimate.smooth_bps) }}</b></span>
        <template v-if="effectiveEstimate.unknown_size_count">
          <span class="eta-sep">·</span>
          <span class="pill warn">未知大小 {{ effectiveEstimate.unknown_size_count }}</span>
        </template>
        <span v-if="effectiveEstimate.moving_count" class="pill active">归档移动中 {{ effectiveEstimate.moving_count }}</span>
      </template>
    </div>

    <section class="panel queue-panel" @click="exportOpen = false">
      <!-- 搜索与来源筛选（嵌入模式直接与状态胶囊同层，减少重复切换条） -->
      <div v-if="!embedded" class="filter-bar queue-filter-bar">
        <nav class="tabs" aria-label="队列主视图">
          <button type="button" :class="{ chosen: scope === 'active' }" @click="switchScope('active')">
            <span>活跃队列</span>
            <span class="tab-count">{{ activeTotal }}</span>
          </button>
          <button type="button" :class="{ chosen: scope === 'history' }" @click="switchScope('history')">
            <span>已完成与历史</span>
            <span class="tab-count">{{ historyTotal }}</span>
          </button>
        </nav>

        <div class="filter-bar-actions">
          <label class="search queue-search">
            <Search />
            <input v-model.trim="keyword" aria-label="搜索任务" placeholder="搜索文件名、#标签或消息号">
          </label>
          <select v-model="source" aria-label="订阅源">
            <option value="">全部来源</option>
            <option v-for="s in dashboard?.sources" :key="s.id" :value="s.id">{{ s.title }}</option>
          </select>
        </div>
      </div>

      <!-- #03 #04 #06 #09 #10 排序、分组、完成后动作与导出工具栏 -->
      <button class="tools-toggle plain" type="button" :aria-expanded="toolsOpen" @click="toolsOpen = !toolsOpen">
        <Layers />排序、分组与更多操作 <ChevronDown />
      </button>
      <div class="queue-tools row flex-wrap gap-8" :class="{ expanded: toolsOpen }">
        <label class="tool-select" title="队列下载顺序">
          <span class="tool-label">排序</span>
          <select :value="orderConfig.mode" aria-label="任务排序方式" @change="changeOrderMode">
            <option v-for="m in orderModes" :key="m.value" :value="m.value">{{ m.label }}</option>
          </select>
        </label>
        <label class="tool-select">
          <Layers class="tool-icon" />
          <select :value="groupBy" aria-label="任务分组方式" @change="onGroupByChange">
            <option value="none">不分组</option>
            <option value="source">按订阅源</option>
            <option value="intake">按入队批次</option>
            <option value="date">按日期</option>
            <option value="category">按分类</option>
          </select>
        </label>
        <small v-if="orderConfig.starvation_guard && orderConfig.mode !== 'fifo' && orderConfig.mode !== 'manual'" class="muted guard-hint" title="防饥饿保护已开启">
          含防饥饿轮换
        </small>

        <div v-if="scope === 'active'" class="dropdown">
          <button type="button" :class="{ primary: rules.length > 0 }" @click.stop="toggleActionOpen">
            <Wand2 />本批完成后动作<span v-if="rules.length" class="rule-count">({{ rules.length }})</span>
          </button>
          <div v-if="actionOpen" class="popup completion-popover stack tight" @click.stop>
            <strong>本批完成后动作</strong>
            <small class="muted">针对当前活跃队列中的任务批次：</small>
            <label v-for="opt in actionOptions" :key="opt.value" class="check">
              <input v-model="selectedActions" type="checkbox" :value="opt.value">
              {{ opt.label }}
            </label>
            <label class="trigger-label">触发条件
              <select v-model="actionTrigger">
                <option value="all_succeeded">全部成功时</option>
                <option value="all_terminal">全部结束时（含失败/取消）</option>
              </select>
            </label>
            <button type="button" class="primary" :disabled="actionBusy || !selectedActions.length" @click="saveCompletionRule">保存本批动作</button>
            <div v-if="rules.length" class="rule-history stack tight">
              <small class="muted">已创建规则</small>
              <div v-for="r in rules" :key="r.id" class="row split rule-item">
                <small>{{ (r.actions || []).map(a => actionOptions.find(o => o.value === a)?.label || a).join('、') }}（{{ r.trigger === 'all_succeeded' ? '全成功' : '全结束' }}）</small>
                <button type="button" class="plain link danger" :disabled="actionBusy" @click="deleteCompletionRule(r.id)">删除</button>
              </div>
            </div>
          </div>
        </div>

        <div class="dropdown push export-wrap">
          <button type="button" @click.stop="exportOpen = !exportOpen; actionOpen = false">
            <Download />导出列表<ChevronDown />
          </button>
          <div v-if="exportOpen" class="popup export-menu stack tight" @click.stop>
            <small class="muted">导出当前范围（{{ scope === 'history' ? '历史记录' : '活跃队列' }}<template v-if="source"> · 指定来源</template><template v-if="debouncedKeyword"> · 含关键词过滤</template>）</small>
            <a :href="exportUrl('csv')" download="tasks.csv" class="button" @click="exportOpen = false">导出 CSV 表格</a>
            <a :href="exportUrl('json')" download="tasks.json" class="button" @click="exportOpen = false">导出 JSON 数据</a>
            <a :href="exportUrl('txt')" download="tasks.txt" class="button" @click="exportOpen = false">导出 TXT 链接</a>
          </div>
        </div>
      </div>

      <div v-if="orderConfig.mode === 'manual' && scope === 'active'" class="manual-banner row split flex-wrap gap-8">
        <small>手动排序已开启：可拖动任务左侧手柄，或点击任务上的 <ArrowUp class="mini-icon" /><ArrowDown class="mini-icon" /> 调整同优先级的待下载任务顺序。</small>
        <button v-if="!canManualReorder" type="button" class="plain link" @click="loadManualList">加载全部待下载列表（当前有筛选）</button>
      </div>

      <!-- 状态筛选与检索工具栏 -->
      <div class="toolbar">
        <nav class="tabs queue-tabs" aria-label="按任务状态筛选">
          <button v-for="s in currentFilters" :key="s" type="button" :class="{ chosen: filter === s }" @click="filter = s">
            <span>{{ s ? statuses[s] : (scope === 'active' ? '全部' : '全部历史') }}</span>
            <span v-if="statusCount(s)" class="tab-count">{{ statusCount(s) }}</span>
          </button>
        </nav>
        <select v-model="filter" class="queue-select" aria-label="任务状态">
          <option v-for="s in currentFilters" :key="s" :value="s">{{ s ? statuses[s] : '所有状态' }}</option>
        </select>
        <template v-if="embedded">
          <label class="search push">
            <Search />
            <input v-model.trim="keyword" aria-label="搜索任务" placeholder="搜索文件名、#标签或消息号">
          </label>
          <select v-model="source" aria-label="订阅源">
            <option value="">全部来源</option>
            <option v-for="s in dashboard?.sources" :key="s.id" :value="s.id">{{ s.title }}</option>
          </select>
        </template>
      </div>

      <!-- 批量选择工具栏 -->
      <div class="row selection" :class="{ active: selected.length > 0 }">
        <label class="check"><input v-model="showCovers" type="checkbox">封面</label>
        <label class="check check-select">
          <input type="checkbox" :checked="all" :indeterminate="!!selected.length && !all" :disabled="!rows.length" @change="toggleAll">
          {{ selected.length ? '已选 ' + selected.length + ' 项' : '本页全选' }}
        </label>
        <template v-if="selected.length">
          <button v-if="canBatchPause.length" type="button" :disabled="busy" @click="batchPause"><Pause />暂停 ({{ canBatchPause.length }})</button>
          <button v-if="canBatchResume.length" type="button" :disabled="busy" @click="batchResume"><Play />继续 ({{ canBatchResume.length }})</button>
          <button v-if="canBatchRetry.length" type="button" :disabled="busy" @click="batchRetry"><RotateCcw />重试 ({{ canBatchRetry.length }})</button>
          <button v-if="canBatchToNas.length" type="button" :disabled="busy" @click="batchSwitchDestination('local', '下载到 NAS')"><HardDrive />改下 NAS ({{ canBatchSwitchDest.length }})</button>
          <template v-if="canBatchToCloud.length && driveAccounts.length === 1">
            <button type="button" :disabled="busy" @click="batchSwitchDestination(driveAccounts[0].id, '直传 ' + driveLabel(driveAccounts[0]))"><Cloud />改传 {{ driveLabel(driveAccounts[0]) }} ({{ canBatchSwitchDest.length }})</button>
          </template>
          <select
            v-else-if="canBatchSwitchDest.length && driveAccounts.length > 1"
            class="batch-dest-select"
            aria-label="批量切换下载目标"
            :disabled="busy"
            @change="e => { const el = e.target as HTMLSelectElement; const v = el.value; el.value = ''; if (v === 'local') batchSwitchDestination('local', '下载到 NAS'); else { const acc = driveAccounts.find(a => a.id === v); if (acc) batchSwitchDestination(acc.id, '直传 ' + driveLabel(acc)) } }"
          >
            <option value="">切换目标 ({{ canBatchSwitchDest.length }})…</option>
            <option value="local">下载到 NAS</option>
            <option v-for="acc in driveAccounts" :key="acc.id" :value="acc.id">直传 {{ driveLabel(acc) }}</option>
          </select>
          <button v-if="canBatchRedownload.length" type="button" :disabled="busy" @click="openRedownloadDialog(canBatchRedownload)"><RotateCcw />重新下载 ({{ canBatchRedownload.length }})</button>
          <button v-if="canBatchCancel.length" type="button" :disabled="busy" @click="cancelTasks(canBatchCancel)"><X />取消 ({{ canBatchCancel.length }})</button>
          <button v-if="canBatchDelete.length" type="button" class="btn-danger" :disabled="busy" @click="openDeleteDialog(canBatchDelete)"><Trash2 />删除 ({{ canBatchDelete.length }})</button>
        </template>
        <small v-else>
          {{ scope === 'active' ? '暂停将在当前文件下载完成后生效，更多操作见右侧 ⋯ 菜单。' : '可重新下载或清理记录，删除时可选择是否同时删除本地文件。' }}
        </small>
      </div>

      <!-- 批量操作部分失败回执 -->
      <div v-if="batchFeedback" class="notice warn stack tight batch-feedback">
        <div class="row split">
          <strong>{{ batchFeedback.label }}：成功 {{ batchFeedback.affected }} 项，失败 {{ batchFeedback.failed.length }} 项（已保留失败项勾选）</strong>
          <button type="button" class="plain" @click="batchFeedback = undefined">忽略</button>
        </div>
        <small v-for="f in batchFeedback.failed.slice(0, 6)" :key="f.id" class="mono">
          #{{ f.id }}：{{ f.message }}
        </small>
        <small v-if="batchFeedback.failed.length > 6">…其余 {{ batchFeedback.failed.length - 6 }} 项请逐条检查</small>
      </div>

      <!-- #06 分组折叠视图 -->
      <div v-if="groupBy !== 'none'" class="group-list stack tight">
        <div v-if="groupsLoading && !groups.length" class="empty small-empty"><span>正在加载分组…</span></div>
        <section v-for="g in groups" :key="g.group_key" class="group-card">
          <div class="group-head">
            <button type="button" class="group-toggle" :aria-expanded="openGroups.has(g.group_key)" @click="toggleGroup(g.group_key)">
              <ChevronDown v-if="openGroups.has(g.group_key)" /><ChevronRight v-else />
              <strong class="group-title">{{ g.label || g.group_key }}</strong>
            </button>
            <div class="group-stats row gap-8 flex-wrap">
              <span class="muted">{{ g.total_count }} 项</span>
              <span v-if="g.failed_count" class="pill failed">失败 {{ g.failed_count }}</span>
              <span v-if="g.downloading_count" class="pill downloading">{{ g.downloading_count }} 下载中</span>
              <span class="muted">{{ bytes(g.total_bytes) }} · {{ groupProgress(g) }}%</span>
              <progress :value="groupProgress(g)" max="100" class="group-progress" />
            </div>
            <div class="row gap-4 group-actions" @click.stop>
              <button type="button" class="group-act" title="整组暂停" :disabled="busy" @click="groupAction(g, 'pause')"><Pause /></button>
              <button type="button" class="group-act" title="整组恢复" :disabled="busy" @click="groupAction(g, 'resume')"><Play /></button>
              <button type="button" class="group-act" title="整组重试失败" :disabled="busy" @click="groupAction(g, 'retry')"><RotateCcw /></button>
              <button type="button" class="group-act danger" title="整组取消" :disabled="busy" @click="groupAction(g, 'cancel')"><X /></button>
            </div>
          </div>
          <div v-if="openGroups.has(g.group_key)" class="group-body">
            <div v-if="groupLoading[g.group_key]" class="small-empty muted">正在加载组内任务…</div>
            <template v-else>
              <article v-for="gt in groupTaskRows[g.group_key] || []" :key="gt.id" class="task group-task">
                <input v-model="selected" type="checkbox" :aria-label="'选择任务 ' + gt.id" :value="gt.id">
                <TaskCover v-if="showCovers" :task-id="gt.id" :status="gt.status" :final-path="gt.final_path" :is-direct="taskStorage(gt).direct" :duration-sec="gt.duration_sec" :title="videoName(gt)" />
                <div class="grow task-body">
                  <div class="row split task-heading">
                    <div class="row grow gap-6">
                      <strong>{{ gt.file_name || videoName(gt) }}</strong>
                      <span class="pill" :class="gt.status">{{ statuses[gt.status] || gt.status }}</span>
                    </div>
                  </div>
                  <small class="task-meta">#{{ gt.id }} · {{ sourceTitle(gt) }} · 消息 #{{ gt.msg_id }} · {{ taskProgressText(gt) }}</small>
                  <div class="row gap-6 flex-wrap task-ctrl-inline">
                    <button v-if="gt.status === 'paused' && gt.pause_reason === 'codec_review'" type="button" class="small-btn primary" :disabled="codecBusy === gt.id" @click="codecDecision(gt, 'publish')">允许发布入库</button>
                    <button v-if="gt.status === 'paused' && gt.pause_reason === 'codec_review'" type="button" class="small-btn btn-danger" :disabled="codecBusy === gt.id" @click="codecDecision(gt, 'discard')">丢弃暂存</button>
                    <button v-if="gt.status === 'pending'" type="button" class="small-btn" :disabled="busy" @click="pauseSingle(gt, true)"><Pause />暂停</button>
                    <button v-if="gt.status === 'paused'" type="button" class="small-btn" :disabled="busy" @click="resumeSingle(gt)"><Play />继续</button>
                    <button v-if="gt.status === 'failed'" type="button" class="small-btn" :disabled="busy" @click="smartRetry(gt)"><RotateCcw />重试</button>
                    <button v-if="gt.status === 'completed'" type="button" class="small-btn" @click="openTaskAsset(gt)"><Film />预览详情</button>
                    <button v-if="['pending', 'paused', 'failed'].includes(gt.status)" type="button" class="small-btn" :disabled="busy" @click="cancelTasks([gt])"><X />取消</button>
                  </div>
                </div>
              </article>
              <div v-if="!(groupTaskRows[g.group_key] || []).length" class="small-empty muted">该分组下暂无任务</div>
            </template>
          </div>
        </section>
        <div v-if="!groups.length && !groupsLoading" class="empty"><Layers /><span>当前筛选下暂无可分组的任务</span></div>
      </div>

      <!-- 手动排序模式下的专用待下载平铺列表（自动载入前 300 个待下载任务） -->
      <div v-if="groupBy === 'none' && canManualReorder" class="manual-list-info row split">
        <small class="muted">已显示 {{ manualListWithStorage.length }} 个待下载任务（手动拖拽仅作用于同置顶层）</small>
        <button type="button" class="plain link" :disabled="manualLoading" @click="loadManualList"><RefreshCw />刷新手动列表</button>
      </div>

      <!-- 任务卡片列表 -->
      <article
        v-for="t in (groupBy === 'none' ? (canManualReorder ? manualListWithStorage : tasks) : [])"
        :key="t.id"
        class="task"
        :class="{ 'manual-mode': orderConfig.mode === 'manual' && t.status === 'pending', 'is-dragging': draggingId === t.id }"
        :draggable="orderConfig.mode === 'manual' && t.status === 'pending' && scope === 'active'"
        @dragstart="onDragStart($event, t.id)"
        @dragend="draggingId = undefined"
        @dragover.prevent
        @drop="onDropPending($event, t)"
      >
        <div v-if="orderConfig.mode === 'manual' && t.status === 'pending' && scope === 'active'" class="drag-handle" title="拖动调整顺序" aria-label="拖动排序手柄">
          <GripVertical />
        </div>
        <input v-model="selected" type="checkbox" :aria-label="'选择任务 ' + t.id" :value="t.id">
        <TaskCover v-if="showCovers" :task-id="t.id" :status="t.status" :final-path="t.final_path" :is-direct="taskStorage(t).direct" :duration-sec="t.duration_sec" :title="videoName(t)" />
        <div class="grow task-body">
          <div class="row split task-heading">
            <div class="row grow gap-6">
              <strong>{{ t.file_name || videoName(t) }}</strong>
              <button type="button" class="location-chip" :class="{ cloud: t.storage.cloud }"
                :aria-expanded="expandedTask === t.id" :title="t.destination?.issue || t.storage.path || '查看视频信息'"
                @click="expandedTask = expandedTask === t.id ? undefined : t.id">
                <Cloud v-if="t.storage.cloud" /><HardDrive v-else />
                <span class="clip">{{ t.status === 'pending' ? '预计 ' : '' }}{{ t.storage.label }}</span>
              </button>
              <span v-if="(t.priority || 0) > 0 && t.status === 'pending'" class="pill vip">优先</span>
              <span v-if="t.stall_retry_count && t.status === 'downloading'" class="pill warn" :title="'传输超时已自动重连 ' + t.stall_retry_count + ' 次'">重连 {{ t.stall_retry_count }} 次</span>
              <span v-if="t.resolved_category" class="pill completed">#{{ t.resolved_category }}</span>
              <span v-if="t.superseded_by_task_id" class="pill">已被 #{{ t.superseded_by_task_id }} 替换</span>
              <span v-for="tag in parsedTags(t).filter(x => x !== t.resolved_category).slice(0, 3)" :key="tag" class="pill">#{{ tag }}</span>
            </div>
            <span class="pill" :class="t.status">
              {{ isGracefulPausing(t) ? '本文件完成后暂停' : statuses[t.status] || t.status }}
            </span>
          </div>

          <small class="task-meta">
            #{{ t.id }} · {{ sourceTitle(t) }} · 消息 #{{ t.msg_id }} · {{ when(t.completed_at || t.created_at) }}
            <template v-if="t.matched_rule_name"> · 命中规则「{{ t.matched_rule_name }}」</template>
          </small>

          <progress aria-label="任务进度" v-if="['downloading', 'moving', 'paused'].includes(t.status)" :value="percent(t.downloaded_bytes, t.file_size)" max="100" />

          <div class="row split task-footer">
            <small class="tabular" :title="taskProgressText(t)">{{ taskProgressText(t) }}</small>

            <!-- 一态一主按钮 + ⋯ 更多菜单 -->
            <div class="row task-controls" @click.stop>
              <template v-if="orderConfig.mode === 'manual' && t.status === 'pending' && scope === 'active'">
                <button type="button" class="icon" title="上移一位" aria-label="上移任务" :disabled="busy" @click="movePending(t.id, -1)"><ArrowUp /></button>
                <button type="button" class="icon" title="下移一位" aria-label="下移任务" :disabled="busy" @click="movePending(t.id, 1)"><ArrowDown /></button>
              </template>
              <template v-if="t.status === 'paused' && t.pause_reason === 'codec_review'">
                <button type="button" class="primary" :disabled="codecBusy === t.id || busy" @click="codecDecision(t, 'publish')">允许发布入库</button>
                <button type="button" class="btn-danger" :disabled="codecBusy === t.id || busy" @click="codecDecision(t, 'discard')">丢弃暂存</button>
              </template>
              <!-- 主按钮 -->
              <button v-else-if="t.status === 'pending'" type="button" :disabled="busy" @click="boostPriority(t.id)">
                <ArrowUpToLine />优先下载
              </button>
              <button v-else-if="t.status === 'downloading' && !isGracefulPausing(t)" type="button" :disabled="busy" @click="pauseSingle(t, false)">
                <Pause />暂停
              </button>
              <button v-else-if="isGracefulPausing(t)" type="button" class="primary" :disabled="busy" @click="resumeSingle(t)">
                <Play />撤销暂停
              </button>
              <button v-else-if="t.status === 'paused' && t.pause_reason !== 'codec_review'" type="button" class="primary" :disabled="busy" @click="resumeSingle(t)">
                <Play />{{ t.pause_reason === 'disk_low' || t.pause_reason === 'storage_unavailable' ? '检测并继续' : '继续' }}
              </button>
              <button v-else-if="t.status === 'failed'" type="button" class="primary" :disabled="busy" @click="smartRetry(t)">
                <RotateCcw />重试
              </button>
              <button v-else-if="t.status === 'completed' && t.final_path" type="button" @click="copyPath(t.final_path)">
                <Copy />{{ t.storage.direct ? '复制链接' : '复制路径' }}
              </button>
              <button v-else-if="t.status === 'cancelled'" type="button" :disabled="busy" @click="openRedownloadDialog([t])">
                <RotateCcw />恢复队列
              </button>

              <!-- ⋯ 次要操作下拉菜单 -->
              <div v-if="t.status !== 'moving'" class="dropdown">
                <button
                  type="button"
                  class="icon"
                  :aria-label="'任务 #' + t.id + ' 更多操作'"
                  :aria-expanded="openMenuId === t.id"
                  @click="openMenuId = openMenuId === t.id ? null : t.id"
                >
                  <MoreHorizontal />
                </button>
                <div v-if="openMenuId === t.id" class="popup task-menu">
                  <template v-if="t.status === 'pending'">
                    <button v-if="t.storage.direct" type="button" @click="switchTaskDestination(t, 'local', '下载到 NAS')"><HardDrive />改为下载到 NAS</button>
                    <button v-for="acc in driveAccounts.filter(a => !isAccountSelected(t, a))" :key="acc.id" type="button" @click="switchTaskDestination(t, acc.id, '直传 ' + driveLabel(acc))"><Cloud />改为直传 {{ driveLabel(acc) }}</button>
                    <button type="button" @click="pauseSingle(t, true)"><Pause />暂缓下载（暂停）</button>
                    <button type="button" class="danger" @click="cancelTasks([t])"><X />取消任务</button>
                  </template>
                  <template v-else-if="t.status === 'downloading'">
                    <button type="button" @click="pauseSingle(t, true)"><Square />立即中断传输</button>
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />卡顿重连下载</button>
                    <button type="button" class="danger" @click="cancelTasks([t])"><X />取消任务</button>
                  </template>
                  <template v-else-if="t.status === 'paused'">
                    <template v-if="canSwitchDestination(t)">
                      <button v-if="t.storage.direct" type="button" @click="switchTaskDestination(t, 'local', '下载到 NAS')"><HardDrive />改为下载到 NAS</button>
                      <button v-for="acc in driveAccounts.filter(a => !isAccountSelected(t, a))" :key="acc.id" type="button" @click="switchTaskDestination(t, acc.id, '直传 ' + driveLabel(acc))"><Cloud />改为直传 {{ driveLabel(acc) }}</button>
                    </template>
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />丢弃进度从头重下</button>
                    <button type="button" class="danger" @click="cancelTasks([t])"><X />取消任务</button>
                  </template>
                  <template v-else-if="t.status === 'failed'">
                    <template v-if="canSwitchDestination(t)">
                      <button v-if="t.storage.direct" type="button" @click="switchTaskDestination(t, 'local', '下载到 NAS')"><HardDrive />改为下载到 NAS</button>
                      <button v-for="acc in driveAccounts.filter(a => !isAccountSelected(t, a))" :key="acc.id" type="button" @click="switchTaskDestination(t, acc.id, '直传 ' + driveLabel(acc))"><Cloud />改为直传 {{ driveLabel(acc) }}</button>
                    </template>
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />全新从头重下</button>
                    <button type="button" class="danger" @click="openDeleteDialog([t])"><Trash2 />删除记录</button>
                  </template>
                  <template v-else-if="t.status === 'completed'">
                    <button type="button" @click="openTaskAsset(t)"><Film />在线预览与详情</button>
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />重新下载…</button>
                    <button type="button" @click="regenerateMedia(t.id)"><Film />重生成封面与 NFO</button>
                    <button type="button" @click="refreshMediaLibrary(t.id)"><RefreshCw />重发媒体库刷新</button>
                    <button type="button" class="danger" @click="openDeleteDialog([t])"><Trash2 />删除记录 / 本地文件…</button>
                  </template>
                  <template v-else-if="t.status === 'cancelled'">
                    <button type="button" class="danger" @click="openDeleteDialog([t])"><Trash2 />彻底删除记录</button>
                  </template>
                </div>
              </div>
            </div>
          </div>

          <div v-if="expandedTask === t.id" class="inset task-details">
            <div class="row">
              <strong>视频信息</strong>
              <span>{{ bytes(t.file_size) }}</span>
              <span v-if="t.width && t.height">{{ t.width }} × {{ t.height }}</span>
              <span v-if="t.duration_sec">{{ duration(t.duration_sec) }}</span>
              <span v-if="t.mime_type">{{ t.mime_type }}</span>
            </div>
            <div class="row">
              <strong>{{ t.final_path ? '保存位置' : '下载目标' }}</strong>
              <span>{{ t.storage.label }}{{ t.storage.direct ? ' · 直传' : '' }}</span>
              <span v-if="t.destination?.account">{{ t.destination.account }}</span>
              <span v-if="t.storage.volume?.total" :class="{ danger: t.storage.volume.warning }">可用 {{ bytes(t.storage.volume.free) }} / {{ bytes(t.storage.volume.total) }}</span>
            </div>
            <div v-if="canSwitchDestination(t) && (driveAccounts.length || t.storage.direct)" class="row gap-6 dest-switch">
              <strong>切换目标</strong>
              <button
                type="button"
                class="dest-pill"
                :class="{ active: !t.storage.direct }"
                :disabled="busy || !t.storage.direct"
                @click="switchTaskDestination(t, 'local', '下载到 NAS')"
              >
                <HardDrive />NAS 本地
              </button>
              <button
                v-for="acc in driveAccounts"
                :key="acc.id"
                type="button"
                class="dest-pill cloud"
                :class="{ active: isAccountSelected(t, acc) }"
                :disabled="busy || isAccountSelected(t, acc)"
                @click="switchTaskDestination(t, acc.id, '直传 ' + driveLabel(acc))"
              >
                <Cloud />{{ driveLabel(acc) }}
              </button>
            </div>
            <span v-if="t.destination?.issue" class="warning">{{ t.destination.issue }}</span>
            <div v-if="t.storage.path" class="row">
              <span class="path-line grow">{{ t.storage.path }}</span>
              <button type="button" class="plain link" @click="copyPath(t.storage.path)"><Copy />复制</button>
            </div>
          </div>
          <div v-if="t.status === 'completed' && !t.storage.direct" class="row task-assets">
            <span class="pill completed">视频已落盘</span>
            <span
              class="pill"
              :class="t.nfo_generated && t.poster_generated && !t.asset_warning ? 'completed' : 'warn'"
              :title="t.asset_warning || ''"
            >
              {{ t.nfo_generated && t.poster_generated ? 'NFO/封面就绪' : (t.asset_warning ? '媒体资源有警告' : '媒体资源待补全') }}
            </span>
            <button
              v-if="t.asset_warning || !t.nfo_generated || !t.poster_generated"
              type="button"
              class="plain link"
              :disabled="busy"
              @click="regenerateMedia(t.id)"
            >补生成</button>
            <span
              v-if="t.media_refresh_state && t.media_refresh_state !== 'none'"
              class="pill"
              :class="t.media_refresh_state === 'sent' ? 'completed' : t.media_refresh_state === 'failed' ? 'failed' : 'active'"
              :title="t.media_refresh_error || ''"
            >
              {{ t.media_refresh_state === 'sent' ? '已通知媒体库' : t.media_refresh_state === 'failed' ? '媒体库刷新失败' : '等待刷新媒体库' }}
            </span>
            <button
              v-if="t.media_refresh_state === 'failed'"
              type="button"
              class="plain link"
              :disabled="busy"
              @click="refreshMediaLibrary(t.id)"
            >重试刷新</button>
            <small v-if="t.final_path && expandedTask !== t.id" class="path-line">{{ t.final_path }}</small>
          </div>
          <small v-else-if="t.final_path && expandedTask !== t.id" class="path-line">{{ t.final_path }}</small>
          <div v-if="t.status === 'paused'" class="row task-subrow">
            <span class="pill" :class="t.pause_reason === 'user' ? 'paused' : 'failed'">
              {{ reasons[t.pause_reason] || t.pause_reason || '已暂停' }}
            </span>
            <RouterLink v-if="t.pause_reason === 'auth_expired' || t.pause_reason === 'account_mismatch'" class="link" to="/connect/account">
              前往检查账号会话 →
            </RouterLink>
          </div>
          <details v-if="t.error_code || t.error_msg" class="danger task-error">
            <summary>{{ t.error_msg || t.error_code }} · 已重试 {{ t.retry_count || 0 }} 次</summary>
            <p class="mono">{{ t.error_code }} {{ t.error_msg }}</p>
          </details>
        </div>
      </article>

      <div v-if="groupBy === 'none' && !(canManualReorder ? manualList.length : tasks.length)" class="empty">
        <div v-if="loading || manualLoading" class="skeleton queue-loading" role="status" aria-label="正在读取队列" />
        <template v-else>
          <CloudDownload />
          <span>{{ scope === 'active' ? '当前没有正在运行或等待的任务' : '暂无已完成或已取消的历史记录' }}</span>
          <RouterLink v-if="scope === 'active'" class="button primary" to="/sources/scans">扫描历史消息</RouterLink>
        </template>
      </div>
      <Pager v-if="groupBy === 'none' && !canManualReorder" :page :pages :total @change="load" />
    </section>

    <AssetDetailDrawer
      v-if="detailAssetId"
      :asset-id="detailAssetId"
      :initial="detailInitial"
      @close="detailAssetId = undefined"
    />

    <!-- 模态框 1：人性化全局暂停选项 -->
    <dialog ref="pauseModal" class="two-factor" aria-label="暂停下载队列" @cancel.prevent="pauseModal?.close()" @click="closeModalOnBackdrop($event, pauseModal)">
      <form class="stack" @submit.prevent="confirmGlobalPause">
        <h2>暂停下载队列</h2>
        <small>当前有 {{ dashboard?.counts?.downloading || 0 }} 个文件正在传输，请选择暂停方式：</small>

        <label class="choice-card" :class="{ chosen: pauseMode === 'graceful' }">
          <input v-model="pauseMode" type="radio" value="graceful">
          <div>
            <strong>安全暂停（推荐）</strong>
            <small>等待当前正在下载的文件完成后自动停下，不浪费已下载流量与进度。</small>
          </div>
        </label>
        <label class="choice-card" :class="{ chosen: pauseMode === 'immediate' }">
          <input v-model="pauseMode" type="radio" value="immediate">
          <div>
            <strong>立即停止全部传输</strong>
            <small>立刻中断网络连接释放带宽，未完成的文件恢复后将重新下载。</small>
          </div>
        </label>

        <label>自动恢复计划
          <select v-model="pauseDuration">
            <option value="manual">保持暂停，直到我手动点击继续</option>
            <option value="1h">暂停 1 小时后自动恢复下载</option>
            <option value="tonight">暂停至今晚 23:00 自动恢复夜间全速下载</option>
          </select>
        </label>

        <div class="modal-footer">
          <button type="button" :disabled="busy" @click="pauseModal?.close()">取消</button>
          <button class="primary" :disabled="busy">确认暂停</button>
        </div>
      </form>
    </dialog>

    <!-- 模态框 2：已完成任务重新下载策略二选一 -->
    <dialog ref="redownloadModal" class="two-factor" aria-label="重新下载方式" @cancel.prevent="redownloadModal?.close()" @click="closeModalOnBackdrop($event, redownloadModal)">
      <form class="stack" @submit.prevent="confirmCompletedRedownload">
        <h2>重新下载已归档视频</h2>
        <small>已选 {{ redownloadTargets.length }} 个已完成任务，请选择落盘处理方式：</small>

        <label class="choice-card" :class="{ chosen: redownloadStrategy === 'overwrite' }">
          <input v-model="redownloadStrategy" type="radio" value="overwrite">
          <div>
            <strong>覆盖原文件（推荐）</strong>
            <small>新文件完整下载并通过 SHA-256 校验后，原子替换旧视频与封面/NFO，不产生重复影片；若中途失败原文件完好保留。</small>
          </div>
        </label>
        <label class="choice-card" :class="{ chosen: redownloadStrategy === 'keep_both' }">
          <input v-model="redownloadStrategy" type="radio" value="keep_both">
          <div>
            <strong>保留原文件并另存副本</strong>
            <small>不动原有归档文件，新下载的文件自动附加序号另存。</small>
          </div>
        </label>

        <div class="modal-footer">
          <button type="button" :disabled="busy" @click="redownloadModal?.close()">取消</button>
          <button class="primary" :disabled="busy">加入下载队列</button>
        </div>
      </form>
    </dialog>

    <!-- 模态框 3：删除记录与物理文件分级 -->
    <dialog ref="deleteModal" class="two-factor" aria-label="删除任务记录" @cancel.prevent="deleteModal?.close()" @click="closeModalOnBackdrop($event, deleteModal)">
      <form class="stack" @submit.prevent="confirmDeleteRecords">
        <h2>删除 {{ deleteTargets.length }} 条任务记录</h2>
        <small>默认仅清理队列列表记录，您可以按需选择是否一并清理 NAS 上的本地归档文件：</small>

        <div v-if="supersededDeleteTargets.length" class="notice warn">
          其中 {{ supersededDeleteTargets.length }} 条历史记录已被新下载覆盖替换，无法删除当前有效本地文件；仅会清理记录或未替换项的文件。
        </div>

        <label v-if="deletableFileTargets.length" class="check">
          <input v-model="deleteWithFiles" type="checkbox">
          <strong class="danger">同时删除 NAS 共享目录中对应的本地视频、封面与 .nfo 文件</strong>
        </label>
        <label v-if="deleteTargets.some(t => t.status === 'completed')" class="check">
          <input v-model="deleteClearDedup" type="checkbox">
          同时清除永久去重记录（允许日后扫描或轮询时重新下载该视频）
        </label>

        <div v-if="deleteWithFiles && deletableFileTargets.length && deletableFileTargets.length <= 3" class="inset stack tight">
          <small>即将物理删除以下归档文件：</small>
          <code v-for="t in deletableFileTargets" :key="t.id" class="path-line">{{ t.final_path }}</code>
        </div>

        <div class="modal-footer">
          <button type="button" :disabled="busy" @click="deleteModal?.close()">取消</button>
          <button :class="deleteWithFiles ? 'btn-danger' : 'primary'" :disabled="busy">
            {{ deleteWithFiles ? '确认删除记录与文件' : '仅删除记录' }}
          </button>
        </div>
      </form>
    </dialog>

    <ReorgDialog
      :summary="reorgPreview"
      title="已下载文件按规则整理"
      :busy="busy"
      @confirm="executeReorg"
      @close="reorgPreview = undefined"
    />
  </div>
</template>
<style scoped src="./queue-layout.css"></style>
<style scoped>
.queue-filter-bar { margin-bottom: 12px }
.queue-search { max-width: 260px }
.batch-feedback { margin-top: 10px }
.task-menu { min-width: 176px }
.dest-switch { align-items: center }
.dest-pill {
  min-height: 26px;
  padding: 3px 10px;
  font-size: 12px;
  border-radius: 999px;
}
.dest-pill.active {
  opacity: 1;
  background: var(--pale);
  border-color: var(--solid);
  color: var(--blue);
  cursor: default;
}
.dest-pill.cloud.active {
  background: var(--mint);
  border-color: var(--switch-on);
  color: var(--green);
}
.batch-dest-select {
  min-height: 30px;
  padding: 4px 10px;
  font-size: 12.5px;
}
.tools-toggle { display: none }
@container queue (max-width: 580px) {
  .tools-toggle { display: flex; min-height: 44px; width: 100%; color: var(--blue); justify-content: flex-start; padding: 0; }
  .tools-toggle svg:last-child { margin-left: auto; }
  .queue-tools:not(.expanded) { display: none }
  .queue-tools .tool-select, .queue-tools .dropdown { width: 100% }
  .queue-tools .tool-select select { min-height: 44px; flex: 1; }
  .queue-tools .popup { width: 100%; min-width: 0; }
  .queue-tools .dropdown > button, .toolbar select, .toolbar .search, .toolbar .search input { min-height: 44px; }
  .queue-tools .dropdown > button { width: 100%; }
}
.queue-loading { width: 100%; height: 96px; }
.task-error summary { overflow-wrap: anywhere; }
.eta-bar {
  display: flex; align-items: center; flex-wrap: wrap; gap: 8px;
  background: var(--pale); border: 0.5px solid color-mix(in srgb, var(--solid) 22%, transparent);
  border-radius: var(--radius-md); padding: 8px 13px; font-size: 12.5px; color: var(--fg-2);
}
.eta-bar.paused { background: var(--cream); border-color: color-mix(in srgb, var(--amber) 25%, transparent) }
.eta-icon { width: 16px; height: 16px; color: var(--blue); flex: none }
.eta-title { color: var(--fg); font-weight: 600 }
.eta-sep { color: var(--edge-strong) }
.recovery-bar { justify-content: flex-start; flex-wrap: wrap }
.recovery-bar > svg { width: 20px; height: 20px; flex: none }
.recovery-detail { margin-left: 8px; font-size: 12.5px; font-weight: 400 }
.small-btn { min-height: 28px; padding: 3px 10px; font-size: 12px }
.queue-tools {
  display: flex; align-items: center; flex-wrap: wrap; gap: 10px;
  padding: 2px 0 12px; border-bottom: 1px solid var(--edge); margin-bottom: 10px;
}
.tool-select {
  display: inline-flex; flex-direction: row; align-items: center; gap: 7px;
  font-size: 13px; color: var(--muted); white-space: nowrap;
}
.tool-select select,
.queue-tools > .dropdown > button {
  height: 34px; min-height: 34px; font-size: 13px;
}
.tool-select select { padding: 0 28px 0 10px; width: auto !important; min-width: 0 }
.queue-tools > .dropdown > button { padding: 0 12px }
.tool-label { color: var(--muted); line-height: 1 }
.tool-icon { width: 15px; height: 15px; color: var(--muted); flex: none }
.guard-hint { font-size: 11.5px }
.rule-count { font-size: 11px; opacity: 0.85 }
.completion-popover { min-width: 260px; padding: 12px 14px; z-index: 40; right: auto; left: 0 }
.trigger-label { display: flex; flex-direction: column; gap: 4px; font-size: 12px }
.rule-history { border-top: 0.5px solid var(--edge); padding-top: 8px }
.rule-item { gap: 8px; font-size: 11.5px }
.export-wrap { position: relative }
.export-menu { min-width: 210px; padding: 10px; z-index: 40 }
.export-menu .button { justify-content: flex-start; text-decoration: none; width: 100% }
.manual-banner { font-size: 12px; color: var(--muted); padding: 4px 2px }
.mini-icon { width: 12px; height: 12px; display: inline; vertical-align: -2px }
.drag-handle { color: var(--muted); cursor: grab; padding: 2px 0; margin-top: 2px; touch-action: none }
.drag-handle svg { width: 16px; height: 16px }
.task.is-dragging { opacity: 0.5; background: var(--pale) }
.manual-list-info { font-size: 12px; padding: 2px 2px 4px }
.group-card { border: 0.5px solid var(--edge); border-radius: var(--radius-md); background: var(--soft); overflow: hidden }
.group-head {
  display: flex; align-items: center; flex-wrap: wrap; gap: 8px 14px; padding: 10px 12px; background: var(--panel);
}
.group-toggle { background: transparent; box-shadow: none; border: none; padding: 2px 4px; display: inline-flex; align-items: center; gap: 6px; min-height: 28px; flex: 1 1 180px; text-align: left; color: var(--fg) }
.group-toggle:hover { background: transparent; color: var(--blue) }
.group-toggle svg { width: 16px; height: 16px; color: var(--muted); flex: none }
.group-title { overflow-wrap: anywhere }
.group-stats { font-size: 12px; flex: 2 1 260px }
.group-progress { width: 90px; height: 6px }
.group-actions { flex: none }
.group-act { min-height: 28px; width: 28px; padding: 4px; display: inline-flex; align-items: center; justify-content: center }
.group-act svg { width: 14px; height: 14px }
.group-body { padding: 2px 10px 8px; border-top: 0.5px solid var(--edge) }
.task-ctrl-inline { margin-top: 4px }
.small-empty { padding: 14px; font-size: 12.5px }
</style>
