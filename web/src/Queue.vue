<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, ref, watch } from 'vue'
import {
  ArrowUpToLine, CloudDownload, Copy, Film, FolderSync, MoreHorizontal,
  Pause, Play, RefreshCw, RotateCcw, Search, Square, Trash2, X,
} from 'lucide-vue-next'
import { api, bytes, bytesFixed, dashboard, duration, live, notify, onPush, percent, post, query, rate, refresh, repeat, run, usePage, when } from './api'
import { reasons, statuses, type ReorgSummary, type Task } from './models'
import Pager from './Pager.vue'
import ReorgDialog from './ReorgDialog.vue'

type Scope = 'active' | 'history'
const initStatus = new URLSearchParams(location.search).get('status') || ''
const scope = ref<Scope>(['completed', 'cancelled'].includes(initStatus) ? 'history' : 'active')
const filter = ref(initStatus)
const source = ref('')
const keyword = ref('')
const debouncedKeyword = ref('')

const activeFilters = ['', 'downloading', 'moving', 'pending', 'paused', 'failed']
const historyFilters = ['', 'completed', 'cancelled']
const currentFilters = computed(() => (scope.value === 'active' ? activeFilters : historyFilters))

const { rows, page, pages, total, load, loading } = usePage<Task>(() =>
  'tasks' + query({ scope: scope.value, status: filter.value, source_id: source.value, q: debouncedKeyword.value }),
)
const tasks = computed(() => rows.value.map(row => ({ ...row, ...live.value.get(row.id) })))
const selected = ref<number[]>([])
const busy = ref(false)
const openMenuId = ref<number | null>(null)
const reorgPreview = ref<ReorgSummary>()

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
    const res = await post<ReorgSummary>('archive/reorg', { dry_run: false, source_id: sid })
    reorgPreview.value = res
    await load()
    await refresh()
    notify(`已完成整理：移动 ${res.renamed} 项，刷新 ${res.refreshed} 项，跳过 ${res.skipped} 项`)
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

let kwTimer: number
watch(keyword, val => {
  clearTimeout(kwTimer)
  kwTimer = window.setTimeout(() => { debouncedKeyword.value = val }, 280)
})

function toggleAll() {
  selected.value = all.value ? [] : rows.value.map(t => t.id)
}
watch(rows, list => { selected.value = selected.value.filter(id => list.some(row => row.id === id)) })
watch([scope, source, filter, debouncedKeyword], () => { selected.value = []; openMenuId.value = null; void load(1) })
onMounted(() => load())
onPush(({ type }) => { if (type === 'task_status' && !loading.value) void load() })
repeat(() => {
  nowSec.value = Date.now() / 1000
  if (!loading.value && !busy.value && !document.hidden) void load()
}, 4500)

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
      const res = await post<{ affected: number }>('tasks/batch', { ids, action: 'redownload', strategy })
      notify(`已将 ${res.affected} 个任务重新加入下载队列`)
    }
    selected.value = []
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
      const res = await post<{ affected: number }>('tasks/batch', {
        ids: redownloadTargets.value,
        action: 'redownload',
        strategy: redownloadStrategy.value,
      })
      notify(`已将 ${res.affected} 个任务重新加入下载队列`)
      selected.value = []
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
    await post('tasks/batch', { ids: targets.map(t => t.id), action: 'cancel' })
    selected.value = []
    await Promise.all([load(), refresh()])
  }, '任务已取消')
  busy.value = false
}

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
    if (ids.length === 1) {
      await api(`tasks/${ids[0]}`, 'DELETE', { delete_files: deleteWithFiles.value, clear_dedup: deleteClearDedup.value })
    } else {
      await post('tasks/batch', {
        ids,
        action: 'delete_records',
        delete_files: deleteWithFiles.value,
        clear_dedup: deleteClearDedup.value,
      })
    }
    selected.value = []
    await Promise.all([load(), refresh()])
  }, deleteWithFiles.value ? '已删除记录及对应本地归档文件' : '已清理任务记录（保留已下载视频）')
  busy.value = false
}

async function clearAllCompletedRecords() {
  if (busy.value) return
  if (!await ask('确定清空所有已完成任务列表记录？（仅清理列表记录，不会删除已归档到飞牛影视的视频文件）')) return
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

async function batchPause() {
  if (busy.value || !canBatchPause.value.length) return
  busy.value = true
  await run(async () => {
    await post('tasks/batch', { ids: canBatchPause.value.map(t => t.id), action: 'pause', immediate: false })
    selected.value = []
    await Promise.all([load(), refresh()])
  }, '已暂停选中任务（进行中的文件将在本文件完成后停下）')
  busy.value = false
}

async function batchResume() {
  if (busy.value || !canBatchResume.value.length) return
  busy.value = true
  await run(async () => {
    await post('tasks/batch', { ids: canBatchResume.value.map(t => t.id), action: 'resume' })
    selected.value = []
    await Promise.all([load(), refresh()])
  }, '已恢复选中任务')
  busy.value = false
}

async function batchRetry() {
  if (busy.value || !canBatchRetry.value.length) return
  busy.value = true
  await run(async () => {
    await post('tasks/batch', { ids: canBatchRetry.value.map(t => t.id), action: 'retry' })
    selected.value = []
    await Promise.all([load(), refresh()])
  }, '已触发选中失败任务智能重试')
  busy.value = false
}
function closeModalOnBackdrop(e: MouseEvent, dlg?: HTMLDialogElement) {
  if (!dlg || e.target !== dlg) return
  const rect = dlg.getBoundingClientRect()
  if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
    dlg.close()
  }
}
</script>
<template>
  <div class="stack page-view" @click="openMenuId = null">
    <div class="page-head">
      <div>
        <span class="eyebrow">飞牛应用 · 任务调度</span>
        <h2>下载队列</h2>
      </div>
      <div class="row" style="flex-wrap:wrap">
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

    <section class="panel">
      <!-- 一级视图切换：活跃队列 vs 已完成与历史 -->
      <div class="row split" style="margin-bottom:12px;flex-wrap:wrap;gap:10px">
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

        <div class="row" style="gap:8px;flex:1;justify-content:flex-end;min-width:240px">
          <label class="search" style="max-width:260px">
            <Search />
            <input v-model.trim="keyword" placeholder="搜索文件名、#标签或消息号">
          </label>
          <select v-model="source" aria-label="订阅源">
            <option value="">全部来源</option>
            <option v-for="s in dashboard?.sources" :key="s.id" :value="s.id">{{ s.title }}</option>
          </select>
        </div>
      </div>

      <!-- 二级子状态胶囊筛选 -->
      <div class="toolbar">
        <nav class="tabs queue-tabs" aria-label="按任务状态筛选">
          <button v-for="s in currentFilters" :key="s" type="button" :class="{ chosen: filter === s }" @click="filter = s">
            <span>{{ s ? statuses[s] : (scope === 'active' ? '全部活跃' : '全部历史') }}</span>
            <span v-if="statusCount(s)" class="tab-count">{{ statusCount(s) }}</span>
          </button>
        </nav>
        <select v-model="filter" class="queue-select" aria-label="任务状态">
          <option v-for="s in currentFilters" :key="s" :value="s">{{ s ? statuses[s] : '所有状态' }}</option>
        </select>
      </div>

      <!-- 批量选择工具栏 -->
      <div class="row selection" :class="{ active: selected.length > 0 }">
        <label class="check check-select">
          <input type="checkbox" :checked="all" :indeterminate="!!selected.length && !all" :disabled="!rows.length" @change="toggleAll">
          {{ selected.length ? '已选 ' + selected.length + ' 项' : '本页全选' }}
        </label>
        <template v-if="selected.length">
          <button v-if="canBatchPause.length" type="button" :disabled="busy" @click="batchPause"><Pause />暂停 ({{ canBatchPause.length }})</button>
          <button v-if="canBatchResume.length" type="button" :disabled="busy" @click="batchResume"><Play />继续 ({{ canBatchResume.length }})</button>
          <button v-if="canBatchRetry.length" type="button" :disabled="busy" @click="batchRetry"><RotateCcw />重试 ({{ canBatchRetry.length }})</button>
          <button v-if="canBatchRedownload.length" type="button" :disabled="busy" @click="openRedownloadDialog(canBatchRedownload)"><RotateCcw />重新下载 ({{ canBatchRedownload.length }})</button>
          <button v-if="canBatchCancel.length" type="button" :disabled="busy" @click="cancelTasks(canBatchCancel)"><X />取消 ({{ canBatchCancel.length }})</button>
          <button v-if="canBatchDelete.length" type="button" class="btn-danger" :disabled="busy" @click="openDeleteDialog(canBatchDelete)"><Trash2 />删除 ({{ canBatchDelete.length }})</button>
        </template>
        <small v-else>
          {{ scope === 'active' ? '一态一主操作：点击「暂停」默认等当前文件完成后安全停下，次要操作位于右侧 ⋯ 菜单。' : '历史记录支持重新下载（覆盖原文件或另存）以及按需连同本地文件一起清理。' }}
        </small>
      </div>

      <!-- 任务卡片列表 -->
      <article v-for="t in tasks" :key="t.id" class="task">
        <input v-model="selected" type="checkbox" :aria-label="'选择任务 ' + t.id" :value="t.id">
        <div class="grow">
          <div class="row split">
            <div class="row grow" style="gap:6px;flex-wrap:wrap">
              <strong>{{ t.file_name || t.caption || '视频 #' + t.msg_id }}</strong>
              <span v-if="(t.priority || 0) > 0 && t.status === 'pending'" class="pill vip">优先</span>
              <span v-if="t.resolved_category" class="pill completed">#{{ t.resolved_category }}</span>
              <span v-for="tag in parsedTags(t).filter(x => x !== t.resolved_category).slice(0, 3)" :key="tag" class="pill">#{{ tag }}</span>
            </div>
            <span class="pill" :class="t.status">
              {{ isGracefulPausing(t) ? '本文件完成后暂停' : statuses[t.status] || t.status }}
            </span>
          </div>

          <small>
            #{{ t.id }} · {{ sourceTitle(t) }} · 消息 #{{ t.msg_id }} · {{ when(t.completed_at || t.created_at) }}
            <template v-if="t.matched_rule_name"> · 命中规则「{{ t.matched_rule_name }}」</template>
          </small>

          <progress v-if="['downloading', 'moving', 'paused'].includes(t.status)" :value="percent(t.downloaded_bytes, t.file_size)" max="100" />

          <div class="row split" style="margin-top:6px">
            <small class="tabular">
              {{ t.status === 'completed' ? bytes(t.file_size) : bytesFixed(t.downloaded_bytes) + ' / ' + bytes(t.file_size) + ' · ' + percent(t.downloaded_bytes, t.file_size) + '%' }}
              <template v-if="t.status === 'downloading'">
                · {{ rate(t.speed_bps) }} · {{ t.eta_sec && t.eta_sec > 0 ? '剩余 ' + duration(t.eta_sec) : '估算中…' }}
                <template v-if="t.stall_retry_count"> · 自动重连 {{ t.stall_retry_count }} 次</template>
              </template>
              <template v-if="t.status === 'moving'"> · 正在校验完整性并写入归档目录与 NFO…</template>
              <template v-if="t.status === 'completed'">
                · {{ t.nfo_generated ? '已生成 NFO' : '无 NFO' }} · {{ t.poster_generated ? '已生成封面' : '无封面' }}
              </template>
            </small>

            <!-- 一态一主按钮 + ⋯ 更多菜单 -->
            <div class="row" style="gap:6px" @click.stop>
              <!-- 主按钮 -->
              <button v-if="t.status === 'pending'" type="button" :disabled="busy" @click="boostPriority(t.id)">
                <ArrowUpToLine />优先下载
              </button>
              <button v-else-if="t.status === 'downloading' && !isGracefulPausing(t)" type="button" :disabled="busy" @click="pauseSingle(t, false)">
                <Pause />暂停
              </button>
              <button v-else-if="isGracefulPausing(t)" type="button" class="primary" :disabled="busy" @click="resumeSingle(t)">
                <Play />撤销暂停
              </button>
              <button v-else-if="t.status === 'paused'" type="button" class="primary" :disabled="busy" @click="resumeSingle(t)">
                <Play />{{ t.pause_reason === 'disk_low' || t.pause_reason === 'storage_unavailable' ? '检测并继续' : '继续' }}
              </button>
              <button v-else-if="t.status === 'failed'" type="button" class="primary" :disabled="busy" @click="smartRetry(t)">
                <RotateCcw />重试
              </button>
              <button v-else-if="t.status === 'completed' && t.final_path" type="button" @click="copyPath(t.final_path)">
                <Copy />复制路径
              </button>
              <button v-else-if="t.status === 'cancelled'" type="button" :disabled="busy" @click="openRedownloadDialog([t])">
                <RotateCcw />恢复队列
              </button>

              <!-- ⋯ 次要操作下拉菜单 -->
              <div v-if="t.status !== 'moving'" class="dropdown">
                <button
                  type="button"
                  class="icon"
                  aria-label="更多操作"
                  :aria-expanded="openMenuId === t.id"
                  @click="openMenuId = openMenuId === t.id ? null : t.id"
                >
                  <MoreHorizontal />
                </button>
                <div v-if="openMenuId === t.id" class="popup" style="min-width:176px">
                  <template v-if="t.status === 'pending'">
                    <button type="button" @click="pauseSingle(t, true)"><Pause />暂缓下载（暂停）</button>
                    <button type="button" class="danger" @click="cancelTasks([t])"><X />取消任务</button>
                  </template>
                  <template v-else-if="t.status === 'downloading'">
                    <button type="button" @click="pauseSingle(t, true)"><Square />立即中断传输</button>
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />卡顿重连下载</button>
                    <button type="button" class="danger" @click="cancelTasks([t])"><X />取消任务</button>
                  </template>
                  <template v-else-if="t.status === 'paused'">
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />丢弃进度从头重下</button>
                    <button type="button" class="danger" @click="cancelTasks([t])"><X />取消任务</button>
                  </template>
                  <template v-else-if="t.status === 'failed'">
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />全新从头重下</button>
                    <button type="button" class="danger" @click="openDeleteDialog([t])"><Trash2 />删除记录</button>
                  </template>
                  <template v-else-if="t.status === 'completed'">
                    <button type="button" @click="openRedownloadDialog([t])"><RotateCcw />重新下载…</button>
                    <button type="button" @click="regenerateMedia(t.id)"><Film />重生成封面与 NFO</button>
                    <button type="button" class="danger" @click="openDeleteDialog([t])"><Trash2 />删除记录 / 本地文件…</button>
                  </template>
                  <template v-else-if="t.status === 'cancelled'">
                    <button type="button" class="danger" @click="openDeleteDialog([t])"><Trash2 />彻底删除记录</button>
                  </template>
                </div>
              </div>
            </div>
          </div>

          <small v-if="t.final_path" class="path-line">{{ t.final_path }}</small>
          <div v-if="t.status === 'paused'" class="row" style="margin-top:6px;gap:8px">
            <span class="pill" :class="t.pause_reason === 'user' ? 'paused' : 'failed'">
              {{ reasons[t.pause_reason] || t.pause_reason || '已暂停' }}
            </span>
            <RouterLink v-if="t.pause_reason === 'auth_expired' || t.pause_reason === 'account_mismatch'" class="link" to="/settings/account">
              前往检查账号会话 →
            </RouterLink>
          </div>
          <details v-if="t.error_code || t.error_msg" class="danger" style="margin-top:8px">
            <summary>错误详情 · 已自动重试 {{ t.retry_count }} 次</summary>
            <p class="mono">{{ t.error_code }} {{ t.error_msg }}</p>
          </details>
        </div>
      </article>

      <div v-if="!tasks.length" class="empty">
        <CloudDownload />
        <span>{{ loading ? '正在读取队列…' : (scope === 'active' ? '当前没有正在运行或等待的任务' : '暂无已完成或已取消的历史记录') }}</span>
        <RouterLink v-if="scope === 'active'" class="button primary" to="/scans">扫描历史消息</RouterLink>
      </div>
      <Pager :page :pages :total @change="load" />
    </section>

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

        <div class="row end">
          <button type="button" @click="pauseModal?.close()">取消</button>
          <button class="primary">确认暂停</button>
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

        <div class="row end">
          <button type="button" @click="redownloadModal?.close()">取消</button>
          <button class="primary">加入下载队列</button>
        </div>
      </form>
    </dialog>

    <!-- 模态框 3：删除记录与物理文件分级 -->
    <dialog ref="deleteModal" class="two-factor" aria-label="删除任务记录" @cancel.prevent="deleteModal?.close()" @click="closeModalOnBackdrop($event, deleteModal)">
      <form class="stack" @submit.prevent="confirmDeleteRecords">
        <h2>删除 {{ deleteTargets.length }} 条任务记录</h2>
        <small>默认仅清理队列列表记录，您可以按需选择是否一并清理 NAS 上的本地归档文件：</small>

        <label v-if="deleteTargets.some(t => t.final_path)" class="check">
          <input v-model="deleteWithFiles" type="checkbox">
          <strong class="danger">同时删除 NAS 共享目录中对应的本地视频、封面与 .nfo 文件</strong>
        </label>
        <label v-if="deleteTargets.some(t => t.status === 'completed')" class="check">
          <input v-model="deleteClearDedup" type="checkbox">
          同时清除永久去重记录（允许日后扫描或轮询时重新下载该视频）
        </label>

        <div v-if="deleteWithFiles && deleteTargets.length <= 3" class="inset stack tight">
          <small>即将物理删除以下归档文件：</small>
          <code v-for="t in deleteTargets.filter(x => x.final_path)" :key="t.id" class="path-line">{{ t.final_path }}</code>
        </div>

        <div class="row end">
          <button type="button" @click="deleteModal?.close()">取消</button>
          <button :class="deleteWithFiles ? 'btn-danger danger' : 'primary'">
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
<style scoped>
.queue-select { display: none }
@media (max-width: 1080px) {
  .queue-tabs { display: none }
  .queue-select { display: block }
}
</style>
