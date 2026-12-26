<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { CheckSquare, Download, Eraser, Film, RefreshCw, Search, Square, SquarePlay, Tags } from 'lucide-vue-next'
import { api, bytes, dashboard, del, duration, notify, post, query, run, when } from './api'
import { ask } from './confirm'
import type { CatalogItemView } from './models'
import SelectionPlanDrawer from './SelectionPlanDrawer.vue'

const items = ref<CatalogItemView[]>([])
const nextCursor = ref('')
const cursorHistory = ref<string[]>([])
const currentCursor = ref('')
const total = ref(0)
const indexedSources = ref(0)
const totalSources = ref(0)
const ftsEnabled = ref(true)
const loading = ref(false)
const busy = ref(false)
const clearing = ref(false)

const searchInput = ref('')
const activeQuery = ref('')
const selectedSources = ref<number[]>([])
const tagFilter = ref('')
const statusFilter = ref<'all' | 'downloaded' | 'undownloaded'>('all')
const minDuration = ref('')
const maxDuration = ref('')
const minSizeMb = ref('')
const maxSizeMb = ref('')
const fromDate = ref('')
const toDate = ref('')
const syncRecent = ref(200)
const showFilters = ref(false)
const selectedIds = ref<Set<number>>(new Set())
const planId = ref('')
let searchTimer: number | undefined
let requestSeq = 0

const sources = computed(() => dashboard.value?.sources || [])
const useSearchApi = computed(() => Boolean(activeQuery.value || tagFilter.value.trim() || selectedSources.value.length > 1))
const undownloadedOnly = computed(() => statusFilter.value === 'undownloaded')
const allPageSelected = computed(() => items.value.length > 0 && items.value.every(item => selectedIds.value.has(item.id)))

const coverageText = computed(() => {
  const indexed = indexedSources.value || 0
  const totalCount = totalSources.value || sources.value.length || 0
  return `已索引 ${indexed} / ${totalCount} 个频道`
})

function toggleSource(id: number) {
  selectedSources.value = selectedSources.value.includes(id)
    ? selectedSources.value.filter(item => item !== id)
    : [...selectedSources.value, id]
}

function toUnixStart(date: string) {
  return date ? Math.floor(new Date(date + 'T00:00:00').getTime() / 1000) : 0
}
function toUnixEnd(date: string) {
  return date ? Math.floor(new Date(date + 'T23:59:59').getTime() / 1000) : 0
}

async function load(cursor = '', append = false) {
  const seq = ++requestSeq
  loading.value = true
  await run(async () => {
    const baseParams: Record<string, string | number> = {
      min_duration: Number(minDuration.value || 0),
      max_duration: Number(maxDuration.value || 0),
      from_date: toUnixStart(fromDate.value),
      to_date: toUnixEnd(toDate.value),
      cursor,
      limit: 40,
    }
    if (useSearchApi.value) {
      const tag = tagFilter.value.trim().replace(/^#/, '') || extractTag(activeQuery.value)
      const res = await api<{
        items: CatalogItemView[]
        next_cursor: string
        total: number
        coverage?: { indexed_sources: number; total_sources: number; fts_enabled: boolean }
      }>('catalog/search' + query({
        ...baseParams,
        q: activeQuery.value,
        source_ids: selectedSources.value.join(','),
        tag,
        undownloaded_only: undownloadedOnly.value ? 'true' : 'false',
      }))
      if (seq !== requestSeq) return
      items.value = append ? mergeUnique([...items.value], res.items || []) : (res.items || [])
      nextCursor.value = res.next_cursor || ''
      total.value = res.total ?? items.value.length
      if (res.coverage) {
        indexedSources.value = res.coverage.indexed_sources ?? 0
        totalSources.value = res.coverage.total_sources ?? sources.value.length
        ftsEnabled.value = res.coverage.fts_enabled !== false
      } else {
        indexedSources.value = indexedSources.value || sources.value.length
        totalSources.value = sources.value.length
      }
    } else {
      const singleSource = selectedSources.value.length === 1 ? selectedSources.value[0] : 0
      const res = await api<{ items: CatalogItemView[]; next_cursor: string; total: number; indexed_sources?: number }>(
        'catalog/items' + query({
          ...baseParams,
          source_id: singleSource,
          status: statusFilter.value,
          min_size: Number(minSizeMb.value || 0) * 1024 * 1024,
          max_size: Number(maxSizeMb.value || 0) * 1024 * 1024,
        }),
      )
      if (seq !== requestSeq) return
      items.value = append ? mergeUnique([...items.value], res.items || []) : (res.items || [])
      nextCursor.value = res.next_cursor || ''
      total.value = res.total ?? items.value.length
      indexedSources.value = res.indexed_sources ?? (singleSource ? 1 : 0)
      if (!singleSource && indexedSources.value === 0 && items.value.length) {
        indexedSources.value = new Set(items.value.map(i => i.source_id)).size
      }
      totalSources.value = sources.value.length
    }
    currentCursor.value = cursor
  })
  if (seq === requestSeq) loading.value = false
}

function mergeUnique(list: CatalogItemView[], incoming: CatalogItemView[]) {
  const seen = new Set(list.map(i => i.id))
  for (const item of incoming) if (!seen.has(item.id)) list.push(item)
  return list
}

function extractTag(q: string) {
  const match = q.match(/(?:^|\s)#([^\s#]+)/)
  return match ? match[1] : ''
}

function applySearch() {
  activeQuery.value = searchInput.value.trim()
  cursorHistory.value = []
  nextCursor.value = ''
  selectedIds.value = new Set()
  void load('')
}

watch(searchInput, () => {
  window.clearTimeout(searchTimer)
  searchTimer = window.setTimeout(applySearch, 350)
})

watch([selectedSources, tagFilter, statusFilter, minDuration, maxDuration, minSizeMb, maxSizeMb, fromDate, toDate], () => {
  cursorHistory.value = []
  nextCursor.value = ''
  void load('')
}, { deep: true })

onMounted(() => {
  totalSources.value = sources.value.length
  void load('')
})
onUnmounted(() => window.clearTimeout(searchTimer))

async function syncCatalog() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{ job_id?: string; synced_sources?: number; indexed_items?: number }>('catalog/sync', {
      ...(selectedSources.value.length ? { source_ids: selectedSources.value } : {}),
      recent: syncRecent.value,
    })
    if (res.indexed_items !== undefined) {
      notify(`索引同步完成：${res.synced_sources ?? '-'} 个频道，新增/更新 ${res.indexed_items} 条候选`)
    } else {
      notify('索引同步任务已提交，正在后台更新候选…')
    }
    await pollJobBriefly(res.job_id)
    await load(currentCursor.value)
  })
  busy.value = false
}

async function pollJobBriefly(jobId?: string) {
  if (!jobId) return
  for (let i = 0; i < 12; i++) {
    await new Promise(resolve => window.setTimeout(resolve, 2000))
    try {
      const job = await api<{ state?: string; status?: string }>('jobs/' + jobId)
      const state = job.state || job.status || ''
      if (['completed', 'done', 'succeeded', 'failed', 'cancelled'].includes(state)) break
    } catch {
      break
    }
  }
}

async function clearCache() {
  if (clearing.value || !await ask('确定清空本地资源候选缓存？已归档的下载记录与文件不会被删除，之后可重新同步频道索引。')) return
  clearing.value = true
  await run(async () => {
    const res = await del<{ deleted: number }>('catalog/cache')
    notify(`已清空候选缓存（删除 ${res.deleted ?? 0} 条），已下载索引不受影响`)
    selectedIds.value = new Set()
    await load('')
  })
  clearing.value = false
}

function toggleItem(id: number) {
  const next = new Set(selectedIds.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selectedIds.value = next
}

function toggleAllOnPage() {
  const next = new Set(selectedIds.value)
  if (allPageSelected.value) for (const item of items.value) next.delete(item.id)
  else for (const item of items.value) next.add(item.id)
  selectedIds.value = next
}

function goNext() {
  if (!nextCursor.value || loading.value) return
  cursorHistory.value = [...cursorHistory.value, currentCursor.value]
  void load(nextCursor.value, true)
}

function resetFilters() {
  searchInput.value = ''
  activeQuery.value = ''
  selectedSources.value = []
  tagFilter.value = ''
  statusFilter.value = 'all'
  minDuration.value = ''
  maxDuration.value = ''
  minSizeMb.value = ''
  maxSizeMb.value = ''
  fromDate.value = ''
  toDate.value = ''
}

async function createPlan() {
  const ids = [...selectedIds.value]
  if (!ids.length || busy.value) return
  busy.value = true
  await run(async () => {
    const firstItem = items.value.find(i => i.id === ids[0])
    const sid = selectedSources.value.length === 1 ? selectedSources.value[0] : (firstItem?.source_id || 0)
    const res = await post<{ plan_id: string }>('selection-plans', {
      source_id: sid,
      mode: 'catalog',
      catalog_item_ids: ids,
    })
    planId.value = res.plan_id
  })
  busy.value = false
}

function itemSize(item: CatalogItemView) {
  return item.size || item.file_size || 0
}
function itemDuration(item: CatalogItemView) {
  return item.duration_sec || item.duration || 0
}
function itemTitle(item: CatalogItemView) {
  return item.file_name || item.caption_excerpt || item.caption || `消息 #${item.msg_id}`
}
function itemLink(item: CatalogItemView) {
  return item.message_link || item.link || ''
}
</script>

<template>
  <div class="stack catalog-browser">
    <section class="panel catalog-toolbar-panel stack tight">
      <div class="catalog-main-bar row">
        <label class="search catalog-search">
          <Search />
          <input v-model="searchInput" aria-label="联合搜索频道资源" placeholder="搜索文件名、文案、#标签 或 「精确短语」…">
        </label>
        <button type="button" class="primary" :disabled="busy || !sources.length" @click="syncCatalog">
          <RefreshCw />{{ busy ? '同步中…' : '同步频道索引' }}
        </button>
        <button type="button" :disabled="clearing || busy" @click="clearCache">
          <Eraser />{{ clearing ? '清空中…' : '清空候选缓存' }}
        </button>
        <button type="button" class="plain" @click="showFilters = !showFilters">{{ showFilters ? '收起筛选' : '更多筛选' }}</button>
      </div>

      <div class="coverage-row row split">
        <div class="row coverage-info">
          <span class="pill" :class="indexedSources > 0 ? 'completed' : ''">{{ coverageText }}</span>
          <span v-if="useSearchApi" class="muted small-text">{{ ftsEnabled ? '本地全文索引检索' : '兼容模式检索' }} · 共 {{ total }} 项匹配</span>
          <span v-else class="muted small-text">共 {{ total }} 项本地候选</span>
        </div>
        <label class="inline-number muted small-text">每源索引最近
          <input v-model.number="syncRecent" type="number" min="1" max="5000"> 条
        </label>
      </div>

      <div v-if="sources.length" class="source-pills row">
        <button type="button" class="source-pill" :class="{ active: selectedSources.length === 0 }" @click="selectedSources = []">全部订阅</button>
        <button
          v-for="src in sources"
          :key="src.id"
          type="button"
          class="source-pill"
          :class="{ active: selectedSources.includes(src.id) }"
          @click="toggleSource(src.id)"
        >{{ src.title }}</button>
      </div>

      <div class="quick-filters row">
        <div class="row status-tabs">
          <button v-for="tab in ([['all', '全部状态'], ['undownloaded', '仅未下载'], ['downloaded', '已下载']] as const)" :key="tab[0]" type="button" :class="{ primary: statusFilter === tab[0] }" @click="statusFilter = tab[0]">{{ tab[1] }}</button>
        </div>
        <label class="mini-filter">标签
          <input v-model.trim="tagFilter" placeholder="#标签（可选）">
        </label>
      </div>

      <div v-if="showFilters" class="filter-grid">
        <label>最短时长 (秒)<input v-model="minDuration" type="number" min="0" placeholder="不限"></label>
        <label>最长时长 (秒)<input v-model="maxDuration" type="number" min="0" placeholder="不限"></label>
        <label>最小体积 (MB)<input v-model="minSizeMb" type="number" min="0" placeholder="不限"></label>
        <label>最大体积 (MB)<input v-model="maxSizeMb" type="number" min="0" placeholder="不限"></label>
        <label>开始日期<input v-model="fromDate" type="date"></label>
        <label>结束日期<input v-model="toDate" type="date" :min="fromDate"></label>
        <div class="filter-reset row end"><button type="button" class="plain" @click="resetFilters">重置全部筛选</button></div>
      </div>
    </section>

    <div class="selection-bar row split panel-like">
      <div class="row left-actions">
        <button type="button" :disabled="!items.length" @click="toggleAllOnPage">
          <CheckSquare />{{ allPageSelected ? '取消本页全选' : '选择已加载项' }}
        </button>
        <span class="muted">已选 <strong>{{ selectedIds.size }}</strong> 项</span>
        <button v-if="selectedIds.size" type="button" class="plain link" @click="selectedIds = new Set()">清空选择</button>
      </div>
      <button type="button" class="primary" :disabled="!selectedIds.size || busy" @click="createPlan">
        <Download />选入下载计划<template v-if="selectedIds.size">（{{ selectedIds.size }}）</template>
      </button>
    </div>

    <div v-if="items.length" class="catalog-grid">
      <article v-for="item in items" :key="item.id" class="catalog-card panel" :class="{ picked: selectedIds.has(item.id) }">
        <div class="card-top row split">
          <label class="check card-check">
            <input type="checkbox" :checked="selectedIds.has(item.id)" :aria-label="'选择 ' + itemTitle(item)" @change="toggleItem(item.id)">
            <span class="channel-name clip">{{ item.source_title || '来源 #' + item.source_id }}</span>
          </label>
          <span v-if="item.downloaded" class="pill completed">已下载</span>
          <span v-else-if="item.task_id" class="pill downloading">已在队列</span>
          <span v-else class="pill">未下载</span>
        </div>
        <div class="thumb-placeholder">
          <Film v-if="!item.downloaded" />
          <SquarePlay v-else />
          <span class="duration-badge">{{ duration(itemDuration(item)) }}</span>
        </div>
        <div class="card-body stack tight">
          <strong class="item-name" :title="itemTitle(item)">{{ itemTitle(item) }}</strong>
          <p v-if="item.caption_excerpt || item.caption" class="caption muted">{{ (item.caption_excerpt || item.caption || '').slice(0, 96) }}</p>
          <div class="meta-line row">
            <span>{{ bytes(itemSize(item)) }}</span>
            <span v-if="item.width && item.height">{{ item.width }}×{{ item.height }}</span>
            <span>{{ when(item.msg_date).slice(0, 10) }}</span>
          </div>
          <div v-if="item.tags?.length" class="tag-row row">
            <span v-for="tag in (item.tags || []).slice(0, 4)" :key="tag" class="pill tag-pill"><Tags />{{ String(tag).replace(/^#/, '') }}</span>
          </div>
        </div>
        <div class="card-foot row split">
          <a v-if="itemLink(item)" :href="itemLink(item)" target="_blank" rel="noopener" class="link">原消息 #{{ item.msg_id }}</a>
          <span v-else class="muted msg-id">消息 #{{ item.msg_id }}</span>
          <button type="button" class="plain card-toggle" :class="{ chosen: selectedIds.has(item.id) }" @click="toggleItem(item.id)">
            <CheckSquare v-if="selectedIds.has(item.id)" /> <Square v-else />{{ selectedIds.has(item.id) ? '已选' : '选择' }}
          </button>
        </div>
      </article>
    </div>

    <section v-if="!items.length" class="panel empty">
      <SquarePlay />
      <strong>{{ loading ? '正在读取频道资源索引…' : '暂无匹配的候选资源' }}</strong>
      <small>{{ indexedSources ? '可调整搜索词或筛选条件，或点击「同步频道索引」拉取最新历史消息。' : '点击「同步频道索引」为已订阅频道建立本地资源索引（不会自动下载视频）。' }}</small>
      <button type="button" class="primary" :disabled="busy || !sources.length" @click="syncCatalog"><RefreshCw />同步频道索引</button>
    </section>

    <div class="pager-row row split">
      <button type="button" :disabled="!items.length || loading" @click="cursorHistory = []; load('')">回到最新一页</button>
      <small class="muted">{{ loading ? '加载中…' : `当前已展示 ${items.length} / ${total} 项` }}</small>
      <button type="button" :disabled="!nextCursor || loading" @click="goNext">{{ loading ? '加载中…' : '加载更多' }}</button>
    </div>

    <SelectionPlanDrawer v-if="planId" :plan-id="planId" @close="planId = ''" />
  </div>
</template>

<style scoped>
.catalog-toolbar-panel { padding: 14px 16px; gap: 12px; }
.catalog-main-bar { flex-wrap: wrap; gap: 8px; }
.catalog-search { flex: 1 1 300px; width: auto; max-width: none; }
.coverage-row { flex-wrap: wrap; gap: 8px; }
.coverage-info { flex-wrap: wrap; gap: 8px; }
.small-text { font-size: 12px; }
.inline-number { display: inline-flex; align-items: center; gap: 6px; font-size: 12px; }
.inline-number input { width: 74px; min-height: 30px; padding: 3px 8px; }
.source-pills { flex-wrap: wrap; gap: 6px; }
.source-pill {
  font-size: 12.5px;
  padding: 4px 11px;
  border-radius: 999px;
  background: var(--soft);
  border: 1px solid var(--edge);
  min-height: 30px;
}
.source-pill.active {
  background: var(--pale);
  border-color: var(--solid);
  color: var(--blue);
  font-weight: 560;
}
.quick-filters { flex-wrap: wrap; gap: 10px; justify-content: space-between; }
.status-tabs { gap: 5px; }
.status-tabs button { min-height: 32px; padding: 4px 11px; font-size: 12.5px; }
.mini-filter { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; }
.mini-filter input { width: 150px; min-height: 32px; padding: 4px 9px; }
.filter-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 10px; align-items: end; padding-top: 8px; border-top: 0.5px solid var(--edge); }
.filter-reset { align-self: end; }
.panel-like { padding: 8px 14px; border-radius: var(--radius-md); background: var(--panel); border: 0.5px solid var(--edge); flex-wrap: wrap; }
.left-actions { flex-wrap: wrap; gap: 8px; }
.catalog-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 12px; }
.catalog-card { display: flex; flex-direction: column; padding: 12px; gap: 10px; border: 1px solid transparent; transition: border-color 0.16s ease, box-shadow 0.16s ease; }
.catalog-card.picked { border-color: var(--solid); box-shadow: 0 0 0 3px var(--ring); }
.card-check { min-width: 0; display: flex; align-items: center; gap: 7px; font-size: 12.5px; color: var(--muted); }
.channel-name { max-width: 170px; }
.thumb-placeholder { position: relative; height: 96px; border-radius: var(--radius-sm); background: linear-gradient(135deg, var(--soft), var(--subtle)); display: flex; align-items: center; justify-content: center; color: var(--muted); }
.thumb-placeholder > svg { width: 32px; height: 32px; opacity: 0.65; }
.duration-badge { position: absolute; right: 8px; bottom: 6px; background: rgba(0, 0, 0, 0.66); color: #fff; border-radius: 6px; padding: 1px 6px; font-size: 11px; font-weight: 600; }
.card-body { gap: 6px; }
.item-name { font-size: 13.5px; line-height: 1.35; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; word-break: break-all; }
.caption { margin: 0; font-size: 12px; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
.meta-line { flex-wrap: wrap; gap: 5px 10px; font-size: 11.5px; color: var(--muted); }
.tag-row { flex-wrap: wrap; gap: 4px; }
.tag-pill { font-size: 11px; padding: 1px 7px; min-height: 22px; }
.card-foot { margin-top: auto; padding-top: 4px; border-top: 0.5px solid var(--edge); font-size: 12px; }
.msg-id { font-size: 11.5px; }
.card-toggle { display: inline-flex; align-items: center; gap: 4px; font-size: 12px; padding: 3px 7px; }
.card-toggle svg { width: 13px; height: 13px; }

@media (max-width: 680px) {
  .catalog-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
  .catalog-card { padding: 9px; gap: 7px; }
  .thumb-placeholder { height: 72px; }
  .channel-name { max-width: 100px; font-size: 11px; }
  .item-name { font-size: 12.5px; }
  .caption { display: none; }
}
</style>
