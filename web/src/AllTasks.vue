<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import {
  ArrowUpRight, Cloud, CloudDownload, Copy, HardDrive, RefreshCw, Search, User,
} from 'lucide-vue-next'
import {
  bytes, bytesFixed, duration, notify, percent, profileBase, profileId,
  profiles, rate, refreshProfiles, repeat, RequestError, run, signOut, when,
  type TelegramProfile,
} from './api'
import { reasons, statuses, type Dashboard, type Page, type Task } from './models'
import TaskCover from './TaskCover.vue'
import Pager from './Pager.vue'
import { videoName, videoStorage } from './videoStorage'

type Scope = 'active' | 'history'

interface ProfileMeta {
  counts?: Record<string, number>
  sources?: Dashboard['sources']
  source_titles?: Record<string, string>
  storage?: Dashboard['storage']
}

interface StorageInfo {
  label: string
  cloud: boolean
  direct: boolean
  path: string
  volume?: NonNullable<Dashboard['storage']>[number]
}

interface UnifiedTask extends Task {
  uid: string
  profile: TelegramProfile
  sourceTitle: string
  storage: StorageInfo
}

const PAGE_SIZE = 15
const router = useRouter()

// 筛选与分页状态
const selectedProfile = ref('')
const scope = ref<Scope>('active')
const statusFilter = ref('')
const keyword = ref('')
const debouncedKeyword = ref('')

const page = ref(1)
const total = ref(0)
const pages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const loading = ref(false)
const rows = ref<UnifiedTask[]>([])
const expandedUid = ref<string>()
const profileMetas = ref<Record<string, ProfileMeta>>({})
const profileErrors = ref<{ id: string; name: string; message: string }[]>([])

const activeFilters = ['', 'downloading', 'moving', 'pending', 'paused', 'failed']
const historyFilters = ['', 'completed', 'cancelled']
const currentFilters = computed(() => (scope.value === 'active' ? activeFilters : historyFilters))
const runningProfiles = computed(() => profiles.value.filter(p => p.running))

let requestSeq = 0
let kwTimer: number | undefined

// 面向指定账号发起 API 请求，避免受当前标签页 appBase 限制
async function profileApi<T>(id: string, path: string): Promise<T> {
  const response = await fetch(profileBase(id) + 'api/' + path.replace(/^\/+/, ''), {
    method: 'GET',
    credentials: 'same-origin',
    cache: 'no-store',
  })
  const text = await response.text()
  let data: unknown = text
  if (text) {
    try { data = JSON.parse(text) } catch { /* 兼容服务端纯文本错误 */ }
  }
  if (!response.ok) {
    if (response.status === 401) void signOut()
    const message = (data as { error?: string })?.error || (typeof data === 'string' && data.trim()) || '请求失败，请重试'
    throw new RequestError(message, response.status, Number(response.headers.get('Retry-After')))
  }
  if (typeof data === 'string' && data.startsWith('<!')) {
    throw new Error('未找到管理接口，请检查反向代理')
  }
  return data as T
}

function buildTaskQuery(targetPage: number, pageSize: number) {
  const params = new URLSearchParams()
  params.set('scope', scope.value)
  if (statusFilter.value) params.set('status', statusFilter.value)
  if (debouncedKeyword.value) params.set('q', debouncedKeyword.value)
  params.set('page', String(targetPage))
  params.set('page_size', String(pageSize))
  return 'tasks?' + params.toString()
}

// 结合对应账号的存储卷信息解析任务保存位置
function resolveTaskStorage(t: Task, meta?: ProfileMeta): StorageInfo {
  const dest = t.destination
  const path = t.final_path || dest?.path || (dest ? '' : t.resolved_target_dir) || ''
  const base = videoStorage(path, dest?.provider)
  if (base.direct || !path || !meta?.storage?.length) return base

  const volume = meta.storage
    .filter(v => path === v.path || path.startsWith(v.path + '/'))
    .sort((a, b) => b.path.length - a.path.length)[0]
  if (!volume) return base

  const disk = path.match(/^\/(vol(?:ume)?\d+)(?:\/|$)/)?.[1] || path.match(/^[a-z]:/i)?.[0]
  const label = volume.cloud
    ? '挂载盘 · ' + volume.path.split('/').pop()
    : disk ? 'NAS · ' + disk : '本地存储'
  return { label, cloud: !!volume.cloud, direct: false, path, volume }
}

function resolveSourceTitle(t: Task, meta?: ProfileMeta): string {
  return meta?.source_titles?.[String(t.source_id)]
    || meta?.sources?.find(s => s.id === t.source_id)?.title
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

const isGracefulPausing = (t: Task) => t.status === 'downloading' && t.pause_reason === 'user'

// 聚合当前筛选范围内账号的各状态任务数量
const targetProfiles = computed(() => {
  if (selectedProfile.value) {
    return runningProfiles.value.filter(p => p.id === selectedProfile.value)
  }
  return runningProfiles.value
})

const aggregatedCounts = computed(() => {
  const sum: Record<string, number> = {}
  for (const p of targetProfiles.value) {
    const counts = profileMetas.value[p.id]?.counts
    if (!counts) continue
    for (const [k, v] of Object.entries(counts)) {
      sum[k] = (sum[k] || 0) + (v || 0)
    }
  }
  return sum
})

const activeTotal = computed(() => {
  const c = aggregatedCounts.value
  return (c.downloading || 0) + (c.moving || 0) + (c.pending || 0) + (c.paused || 0) + (c.failed || 0)
})

const historyTotal = computed(() => {
  const c = aggregatedCounts.value
  return (c.completed || 0) + (c.cancelled || 0)
})

function statusCount(s: string) {
  if (!s) return scope.value === 'active' ? activeTotal.value : historyTotal.value
  return aggregatedCounts.value[s] || 0
}

function switchScope(next: Scope) {
  if (scope.value === next) return
  scope.value = next
  statusFilter.value = ''
}

// 拉取所有目标账号的概览元数据（来源标题、存储卷、状态统计）
async function loadProfileMetas(targets: TelegramProfile[]) {
  const results = await Promise.allSettled(
    targets.map(async p => ({
      id: p.id,
      data: await profileApi<Dashboard>(p.id, 'dashboard'),
    })),
  )
  const next: Record<string, ProfileMeta> = { ...profileMetas.value }
  for (const res of results) {
    if (res.status === 'fulfilled') {
      next[res.value.id] = {
        counts: res.value.data.counts,
        sources: res.value.data.sources,
        source_titles: res.value.data.source_titles,
        storage: res.value.data.storage,
      }
    }
  }
  profileMetas.value = next
}

// 加载统一队列数据（单账号直连分页，多账号聚合排序后分页切片）
async function load(targetPage = page.value, withProfiles = false) {
  const seq = ++requestSeq
  loading.value = true
  try {
    if (withProfiles || !profiles.value.length) {
      await run(refreshProfiles)
    }
    if (seq !== requestSeq) return

    const targets = targetProfiles.value
    if (!targets.length) {
      rows.value = []
      total.value = 0
      page.value = 1
      profileErrors.value = []
      return
    }

    // 同步刷新各账号元数据（来源名与存储挂载点）
    await loadProfileMetas(targets)
    if (seq !== requestSeq) return

    const singleMode = targets.length === 1
    const fetchPage = singleMode ? targetPage : 1
    const taskResults = await Promise.allSettled(
      targets.map(p => profileApi<Page<Task>>(p.id, buildTaskQuery(fetchPage, PAGE_SIZE))),
    )
    if (seq !== requestSeq) return

    // 多账号按各自队列顺序轮流取一条，二分定位当前页首行，避免深分页拉取全部历史。
    const totals = taskResults.map(r => r.status === 'fulfilled' ? r.value.total : 0)
    const start = singleMode ? 0 : (targetPage - 1) * PAGE_SIZE
    const before = (round: number) => totals.reduce((sum, n) => sum + Math.min(n, round), 0)
    let low = 0, high = start
    while (low < high) {
      const mid = Math.ceil((low + high) / 2)
      if (before(mid) <= start) low = mid
      else high = mid - 1
    }
    const skip = start - before(low)
    const windows = await Promise.allSettled(taskResults.map(async (res, i) => {
      if (res.status === 'rejected') throw res.reason
      if (!low || totals[i] <= low) return low ? [] : res.value.items || []
      const path = buildTaskQuery(1, PAGE_SIZE + targets.length) + '&offset=' + low
      return (await profileApi<Page<Task>>(targets[i].id, path)).items || []
    }))
    if (seq !== requestSeq) return
    const merged: UnifiedTask[] = []
    const errs: { id: string; name: string; message: string }[] = []
    const sumTotal = totals.reduce((sum, n) => sum + n, 0)
    const order = new Map<string, number>()

    for (let i = 0; i < taskResults.length; i++) {
      const res = windows[i]
      const p = targets[i]
      if (res.status === 'fulfilled') {
        const meta = profileMetas.value[p.id]
        for (const [index, item] of res.value.entries()) {
          order.set(`${p.id}:${item.id}`, index * targets.length + i)
          merged.push({
            ...item,
            uid: `${p.id}:${item.id}`,
            profile: p,
            sourceTitle: resolveSourceTitle(item, meta),
            storage: resolveTaskStorage(item, meta),
          })
        }
      } else {
        const msg = res.reason instanceof Error ? res.reason.message : '读取失败'
        errs.push({ id: p.id, name: p.name, message: msg })
      }
    }

    profileErrors.value = errs
    total.value = sumTotal

    const maxPages = Math.max(1, Math.ceil(sumTotal / PAGE_SIZE))
    if (targetPage > maxPages) {
      page.value = maxPages
      await load(maxPages)
      return
    }
    page.value = targetPage

    if (singleMode) {
      rows.value = merged
    } else {
      merged.sort((a, b) => order.get(a.uid)! - order.get(b.uid)!)
      rows.value = merged.slice(skip, skip + PAGE_SIZE)
    }
  } finally {
    if (seq === requestSeq) loading.value = false
  }
}

// 跳转到对应账号的任务队列页执行操作
function accountTaskPath(t: UnifiedTask) {
  const basePath = ['completed', 'cancelled'].includes(t.status) ? 'tasks/history' : 'tasks'
  return `${basePath}?status=${encodeURIComponent(t.status)}&q=${t.msg_id}`
}

function accountTaskUrl(t: UnifiedTask) {
  return profileBase(t.profile.id) + accountTaskPath(t)
}

function goToAccountTask(event: MouseEvent, t: UnifiedTask) {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  if (t.profile.id === profileId) {
    event.preventDefault()
    const path = ['completed', 'cancelled'].includes(t.status) ? '/tasks/history' : '/tasks'
    void router.push({ path, query: { status: t.status, q: String(t.msg_id) } })
  }
}

function openSelectedProfileUrl(p: TelegramProfile) {
  const path = scope.value === 'history' ? 'tasks/history' : 'tasks'
  return profileBase(p.id) + path
}

function taskProgressText(t: (typeof rows.value)[number]) {
  const base = t.status === 'completed'
    ? bytes(t.file_size)
    : `${bytesFixed(t.downloaded_bytes)} / ${bytes(t.file_size)} · ${percent(t.downloaded_bytes, t.file_size)}%`
  if (t.status === 'downloading') {
    const eta = t.eta_sec && t.eta_sec > 0 ? `剩余 ${duration(t.eta_sec)}` : '估算中…'
    return `${base} · ${rate(t.speed_bps)} · ${eta}`
  }
  if (t.status === 'moving') return `${base} · 校验归档中…`
  if (t.status === 'completed' && !t.storage.direct) {
    return `${base} · ${t.nfo_generated ? '已生成 NFO' : '无 NFO'} · ${t.poster_generated ? '已生成封面' : '无封面'}`
  }
  return base
}

async function copyPath(p: string) {
  try {
    await navigator.clipboard.writeText(p)
    notify('归档路径已复制')
  } catch {
    notify(p)
  }
}

watch(keyword, val => {
  window.clearTimeout(kwTimer)
  kwTimer = window.setTimeout(() => { debouncedKeyword.value = val }, 280)
})
onUnmounted(() => window.clearTimeout(kwTimer))

watch([selectedProfile, scope, statusFilter, debouncedKeyword], () => {
  expandedUid.value = undefined
  void load(1)
})

onMounted(() => { void load(1, true) })

repeat(() => {
  if (!loading.value && !document.hidden) void load(page.value)
}, 5000)
</script>

<template>
  <div class="stack page-view">
    <div class="filter-bar">
      <span class="muted"><strong class="fg-strong">运行中账号 {{ runningProfiles.length }}</strong> · 按账号轮流展示</span>
      <div class="hub-actions">
        <a
          v-if="selectedProfile && targetProfiles[0]"
          class="button"
          :href="openSelectedProfileUrl(targetProfiles[0])"
        >
          <ArrowUpRight />前往「{{ targetProfiles[0].name }}」队列
        </a>
        <button type="button" :disabled="loading" @click="load(page, true)">
          <RefreshCw />刷新
        </button>
      </div>
    </div>

    <div v-if="profileErrors.length" class="notice warn stack tight">
      <strong>部分账号队列读取失败：</strong>
      <small v-for="err in profileErrors" :key="err.id">
        {{ err.name }}：{{ err.message }}
      </small>
    </div>

    <section class="panel queue-panel">
      <!-- 视图切换与账号/关键词筛选 -->
      <div class="filter-bar panel-subbar">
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
          <label class="search">
            <Search />
            <input v-model.trim="keyword" placeholder="搜索文件名、#标签或消息号">
          </label>
          <select v-model="selectedProfile" aria-label="按账号筛选">
            <option value="">全部运行中账号 ({{ runningProfiles.length }})</option>
            <option v-for="p in profiles" :key="p.id" :value="p.id" :disabled="!p.running">
              {{ p.name }} · {{ p.online ? '在线' : p.running ? '待登录' : '未运行' }}
            </option>
          </select>
        </div>
      </div>

      <!-- 状态筛选栏 -->
      <div class="toolbar">
        <nav class="tabs queue-tabs" aria-label="按任务状态筛选">
          <button
            v-for="s in currentFilters"
            :key="s"
            type="button"
            :class="{ chosen: statusFilter === s }"
            @click="statusFilter = s"
          >
            <span>{{ s ? statuses[s] : (scope === 'active' ? '全部' : '全部历史') }}</span>
            <span v-if="statusCount(s)" class="tab-count">{{ statusCount(s) }}</span>
          </button>
        </nav>
        <select v-model="statusFilter" class="queue-select" aria-label="任务状态">
          <option v-for="s in currentFilters" :key="s" :value="s">
            {{ s ? statuses[s] : '所有状态' }}
          </option>
        </select>
      </div>

      <!-- 统一任务列表 -->
      <article v-for="t in rows" :key="t.uid" class="task">
        <TaskCover v-if="scope === 'history'" :account="t.profile.id" :task-id="t.id" :status="t.status" :final-path="t.final_path" :is-direct="t.storage.direct" :duration-sec="t.duration_sec" />
        <div class="grow task-body">
          <div class="row split task-heading">
            <div class="row grow gap-6">
              <span class="pill account-pill" :title="t.profile.online ? '账号在线' : '账号未在线'">
                <User />{{ t.profile.name }}
              </span>
              <strong>{{ t.file_name || videoName(t) }}</strong>
              <button
                type="button"
                class="location-chip"
                :class="{ cloud: t.storage.cloud }"
                :aria-expanded="expandedUid === t.uid"
                :title="t.destination?.issue || t.storage.path || '查看存储与视频信息'"
                @click="expandedUid = expandedUid === t.uid ? undefined : t.uid"
              >
                <Cloud v-if="t.storage.cloud" /><HardDrive v-else />
                <span class="clip">{{ t.status === 'pending' ? '预计 ' : '' }}{{ t.storage.label }}</span>
              </button>
              <span v-if="(t.priority || 0) > 0 && t.status === 'pending'" class="pill vip">优先</span>
              <span v-if="t.stall_retry_count && t.status === 'downloading'" class="pill warn" :title="'传输超时已自动重连 ' + t.stall_retry_count + ' 次'">重连 {{ t.stall_retry_count }} 次</span>
              <span v-if="t.resolved_category" class="pill completed">#{{ t.resolved_category }}</span>
              <span v-for="tag in parsedTags(t).filter(x => x !== t.resolved_category).slice(0, 3)" :key="tag" class="pill">
                #{{ tag }}
              </span>
            </div>
            <span class="pill" :class="t.status">
              {{ isGracefulPausing(t) ? '本文件完成后暂停' : statuses[t.status] || t.status }}
            </span>
          </div>

          <small class="task-meta">
            #{{ t.id }} · {{ t.sourceTitle }} · 消息 #{{ t.msg_id }} · {{ when(t.completed_at || t.created_at) }}
            <template v-if="t.matched_rule_name"> · 命中规则「{{ t.matched_rule_name }}」</template>
          </small>

          <progress
            v-if="['downloading', 'moving', 'paused'].includes(t.status)"
            :value="percent(t.downloaded_bytes, t.file_size)"
            max="100"
          />

          <div class="row split task-footer">
            <small class="tabular" :title="taskProgressText(t)">{{ taskProgressText(t) }}</small>

            <div class="row task-controls">
              <button
                v-if="t.final_path"
                type="button"
                @click="copyPath(t.final_path)"
              >
                <Copy />复制
              </button>
              <a
                class="button plain link"
                :href="accountTaskUrl(t)"
                @click="goToAccountTask($event, t)"
              >
                <ArrowUpRight />查看任务
              </a>
            </div>
          </div>

          <!-- 展开的存储与视频详情 -->
          <div v-if="expandedUid === t.uid" class="inset task-details">
            <div class="row">
              <strong>所属账号</strong>
              <span>{{ t.profile.name }}（{{ t.profile.online ? '在线' : '未在线' }}）</span>
            </div>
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
              <span v-if="t.storage.volume?.total" :class="{ danger: t.storage.volume.warning }">
                可用 {{ bytes(t.storage.volume.free) }} / {{ bytes(t.storage.volume.total) }}
              </span>
            </div>
            <span v-if="t.destination?.issue" class="warning">{{ t.destination.issue }}</span>
            <div v-if="t.storage.path" class="row">
              <span class="path-line grow">{{ t.storage.path }}</span>
              <button type="button" class="plain link" @click="copyPath(t.storage.path)">
                <Copy />复制
              </button>
            </div>
          </div>


          <div v-if="t.status === 'paused'" class="row task-subrow">
            <span class="pill" :class="t.pause_reason === 'user' ? 'paused' : 'failed'">
              {{ reasons[t.pause_reason] || t.pause_reason || '已暂停' }}
            </span>
          </div>
          <details v-if="t.error_code || t.error_msg" class="danger task-error">
            <summary>错误详情 · 已自动重试 {{ t.retry_count }} 次</summary>
            <p class="mono">{{ t.error_code }} {{ t.error_msg }}</p>
          </details>
        </div>
      </article>

      <div v-if="!rows.length" class="empty">
        <CloudDownload />
        <span>
          {{
            loading
              ? '正在读取各账号队列…'
              : profileErrors.length
                ? '账号队列读取失败，请点击右上角「刷新」重试'
                : (scope === 'active' ? '所选账号当前没有正在运行或等待的任务' : '所选账号暂无已完成或已取消的历史记录')
          }}
        </span>
      </div>

      <Pager :page="page" :pages="pages" :total="total" @change="load" />
    </section>
  </div>
</template>

<style scoped src="./queue-layout.css"></style>
<style scoped>
.fg-strong { color: var(--fg) }
.panel-subbar { margin-bottom: 12px }
.task-controls a, .task-controls button { font-size: 12.5px; padding: 4px 8px; min-height: 30px }
.account-pill {
  max-width: 130px;
  overflow: hidden;
  white-space: nowrap;
  background: var(--soft);
  color: var(--fg-2);
}
@container queue (max-width: 580px) {
  .toolbar .queue-select { max-width: 100% }
}
</style>
