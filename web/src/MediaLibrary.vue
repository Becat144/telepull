<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  CheckSquare, ChevronDown, ChevronRight, Film, Grid2X2, Heart, LayoutGrid, List,
  Play, RefreshCw, Search, Shield, ShieldCheck, Square, Star, Wrench, X,
} from 'lucide-vue-next'
import { api, appUrl, bytes, duration, errorText, notify, patch, post, put, query, run, when } from './api'
import { profileId } from './api'
import type {
  AssetCardView, AssetCheckState, AssetCheckView, RepairPolicy, RepairView,
} from './models'
import Pager from './Pager.vue'
import AssetDetailDrawer from './AssetDetailDrawer.vue'

function mmss(sec = 0) {
  const s = Math.floor(sec || 0)
  if (s <= 0) return ''
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const r = s % 60
  const pad = (n: number) => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(r)}` : `${m}:${pad(r)}`
}

type LayoutMode = 'grid' | 'compact' | 'list'
const layoutKey = 'tg_media_library_layout_' + profileId
const layout = ref<LayoutMode>('grid')
try {
  const saved = localStorage.getItem(layoutKey)
  if (saved === 'grid' || saved === 'compact' || saved === 'list') layout.value = saved
} catch { /* 隐私模式 */ }
watch(layout, v => {
  try { localStorage.setItem(layoutKey, v) } catch { /* 隐私模式 */ }
})

const items = ref<AssetCardView[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = 24
const pages = computed(() => Math.max(1, Math.ceil(total.value / pageSize)))
const nextCursor = ref('')
const cursor = ref('')
const loading = ref(false)
const busy = ref(false)
const keyword = ref('')
const debouncedKeyword = ref('')
const sourceId = ref('')
const kind = ref('all')
const filtersOpen = ref(false)
const days = ref(0)
const sizeRange = ref('')
const tag = ref('')
const debouncedTag = ref('')
const filtersActive = computed(() => Boolean(keyword.value || sourceId.value || kind.value !== 'all' || days.value || sizeRange.value || tag.value))
function resetFilters() {
  keyword.value = debouncedKeyword.value = tag.value = debouncedTag.value = sourceId.value = sizeRange.value = ''
  days.value = 0
  kind.value = 'all'
}
let latestRequest = 0
const sources = ref<{ id: number; title: string }[]>([])

const selected = ref<number[]>([])
const selecting = ref(false)
function toggleSelectionMode() {
  selecting.value = !selecting.value
  if (!selecting.value) selected.value = []
}
const openAssetId = ref<number>()
const openAssetInitial = ref<Partial<AssetCardView>>()
const failedCovers = ref<Set<number>>(new Set())
const loadedCovers = ref<Set<number>>(new Set())
function onCoverLoad(id: number) {
  const next = new Set(loadedCovers.value)
  next.add(id)
  loadedCovers.value = next
}
const favoriteIds = ref<Set<number>>(new Set())
const protectedIds = ref<Set<number>>(new Set())

function coverSrc(a: AssetCardView) {
  return appUrl('api/assets/' + a.id + '/cover?size=medium')
}
function onCoverError(id: number) {
  const s = new Set(failedCovers.value)
  s.add(id)
  failedCovers.value = s
  const l = new Set(loadedCovers.value)
  l.delete(id)
  loadedCovers.value = l
}
function hasFav(a: AssetCardView) {
  return favoriteIds.value.has(a.id) || Boolean(a.favorite)
}
function isProtected(a: AssetCardView) {
  return protectedIds.value.has(a.id) || Boolean(a.protected)
}

async function loadAssets(targetPage = page.value, useCursor = false) {
  const request = ++latestRequest
  loading.value = true
  try {
    const params: Record<string, string | number> = {
      view: layout.value,
      q: debouncedKeyword.value,
      source_id: sourceId.value || 0,
      kind: kind.value,
      tag: debouncedTag.value,
      created_from: days.value ? Math.floor(Date.now() / 1000) - days.value * 86400 : '',
      min_size: sizeRange.value === 'large' ? 1024 ** 3 : sizeRange.value === 'medium' ? 100 * 1024 ** 2 : '',
      max_size: sizeRange.value === 'small' ? 100 * 1024 ** 2 : sizeRange.value === 'medium' ? 1024 ** 3 : '',
      page: targetPage,
      page_size: pageSize,
    }
    if (useCursor && cursor.value) params.cursor = cursor.value
    const res = await api<{ items?: AssetCardView[]; total?: number; next_cursor?: string }>('assets' + query(params))
    if (request !== latestRequest) return
    items.value = res.items || []
    total.value = res.total ?? items.value.length
    nextCursor.value = res.next_cursor || ''
    page.value = targetPage
    selected.value = selected.value.filter(id => items.value.some(a => a.id === id))
    loadedCovers.value = new Set([...loadedCovers.value].filter(id => items.value.some(a => a.id === id)))
    failedCovers.value = new Set()
  } catch (e) {
    if (request === latestRequest) notify(errorText(e), true)
  } finally {
    if (request === latestRequest) loading.value = false
  }
}

function toggleSelect(id: number) {
  selected.value = selected.value.includes(id) ? selected.value.filter(x => x !== id) : [...selected.value, id]
}
const allOnPageSelected = computed(() => items.value.length > 0 && items.value.every(a => selected.value.includes(a.id)))
function toggleSelectPage() {
  if (allOnPageSelected.value) selected.value = selected.value.filter(id => !items.value.some(a => a.id === id))
  else selected.value = [...new Set([...selected.value, ...items.value.map(a => a.id)])]
}

function openAsset(a: AssetCardView) {
  openAssetInitial.value = a
  openAssetId.value = a.id
}
function onAssetUpdated(updated: AssetCardView) {
  const idx = items.value.findIndex(x => x.id === updated.id)
  if (idx >= 0) items.value[idx] = { ...items.value[idx], ...updated }
}

async function batchFlag(field: 'favorite' | 'protected', value: boolean) {
  if (busy.value || !selected.value.length) return
  busy.value = true
  let okCount = 0
  for (const id of selected.value) {
    try {
      await patch('assets/' + id, { [field]: value })
      okCount++
      const target = items.value.find(a => a.id === id)
      if (target) target[field] = value
      if (field === 'favorite') {
        const s = new Set(favoriteIds.value)
        if (value) s.add(id); else s.delete(id)
        favoriteIds.value = s
      } else {
        const s = new Set(protectedIds.value)
        if (value) s.add(id); else s.delete(id)
        protectedIds.value = s
      }
    } catch { /* 单项失败汇总提示 */ }
  }
  notify(`${field === 'favorite' ? '收藏' : '保护'}设置：成功 ${okCount} / ${selected.value.length} 项`, okCount === 0)
  busy.value = false
}

let kwTimer: number | undefined
watch([keyword, tag], ([v, t]) => {
  window.clearTimeout(kwTimer)
  kwTimer = window.setTimeout(() => { debouncedKeyword.value = v; debouncedTag.value = t.trim() }, 250)
})
onUnmounted(() => window.clearTimeout(kwTimer))
watch([debouncedKeyword, debouncedTag, sourceId, kind, days, sizeRange], () => { cursor.value = ''; void loadAssets(1) })

// #44 定期文件完整性检查
const healthPanelOpen = ref(false)
const healthTab = ref<'checks' | 'repairs'>('checks')
const checkRunning = ref<'' | 'quick' | 'full'>('')
const checkFilter = ref('')
const checkPage = ref(1)
const checkTotal = ref(0)
const checkResults = ref<AssetCheckView[]>([])
const checkSummary = ref<Record<string, number>>({})
const checkLoading = ref(false)
const repairPolicy = ref<RepairPolicy>({ mode: 'notify_only', daily_limit: 5 })
const repairs = ref<RepairView[]>([])
const repairsLoading = ref(false)

const checkStates: { key: string; label: string; cls: string }[] = [
  { key: 'healthy', label: '健康', cls: 'completed' },
  { key: 'missing', label: '缺失', cls: 'failed' },
  { key: 'size_mismatch', label: '大小异常', cls: 'failed' },
  { key: 'hash_mismatch', label: '摘要异常', cls: 'failed' },
  { key: 'inaccessible', label: '无法访问', cls: 'warn' },
  { key: 'no_baseline', label: '无基线', cls: 'paused' },
]
const repairModeLabels: Record<string, string> = {
  notify_only: '仅通知提醒（默认）',
  missing_only: '仅自动补回缺失文件',
  missing_and_corrupt: '补回缺失并修复损坏',
}

function checkStateLabel(s: string) {
  if (s === 'unreadable') s = 'inaccessible'
  return checkStates.find(x => x.key === s)?.label || s
}
function checkStateClass(s: string) {
  if (s === 'unreadable') s = 'inaccessible'
  return checkStates.find(x => x.key === s)?.cls || ''
}
function checkStateCount(s: string) {
  if (s === 'inaccessible') return (checkSummary.value.inaccessible || 0) + (checkSummary.value.unreadable || 0)
  return checkSummary.value[s] || 0
}

async function loadCheckResults(p = checkPage.value) {
  checkLoading.value = true
  try {
    const res = await api<{ items?: AssetCheckView[]; total?: number; summary?: Record<string, number> }>(
      'integrity/results' + query({ state: checkFilter.value, page: p, page_size: 30 }),
    )
    checkResults.value = res.items || []
    checkTotal.value = res.total || 0
    checkSummary.value = res.summary || checkSummary.value
    checkPage.value = p
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    checkLoading.value = false
  }
}

async function startIntegrity(mode: 'quick' | 'full') {
  if (checkRunning.value) return
  checkRunning.value = mode
  healthPanelOpen.value = true
  healthTab.value = 'checks'
  try {
    const res = await post<{ run_id: string; checked: number; summary: Record<string, number> }>('integrity/runs', { mode })
    if (res.summary) checkSummary.value = res.summary
    notify(`${mode === 'quick' ? '快速完整性检查' : '完整哈希校验'}完成：共检查 ${res.checked} 项`)
    await loadCheckResults(1)
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    checkRunning.value = ''
  }
}

watch(checkFilter, () => { void loadCheckResults(1) })

async function loadRepairPolicy() {
  try {
    const res = await api<RepairPolicy>('repair-policy')
    if (res?.mode) repairPolicy.value = res
  } catch { /* 使用默认策略 */ }
}
async function saveRepairPolicy() {
  await run(async () => {
    repairPolicy.value = await put<RepairPolicy>('repair-policy', repairPolicy.value)
  }, '自动补档策略已保存')
}
async function loadRepairs() {
  repairsLoading.value = true
  try {
    const res = await api<{ items?: RepairView[] }>('repairs')
    repairs.value = res.items || []
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    repairsLoading.value = false
  }
}

async function startRepair(onlySelected = false) {
  if (busy.value) return
  busy.value = true
  try {
    let assetIds: number[] | undefined
    if (onlySelected && selected.value.length) {
      assetIds = [...selected.value]
    } else {
      const abnormalStates = ['missing', 'size_mismatch', 'hash_mismatch']
      const idsFromList = checkResults.value
        .filter(r => abnormalStates.includes(r.state))
        .map(r => r.asset_id)
      if (idsFromList.length) assetIds = [...new Set(idsFromList)]
    }
    const res = await post<{ created: number; local_restored: number; excluded_skipped: number }>('repairs', { asset_ids: assetIds })
    notify(`补档已提交：新建 ${res.created} 项，本地副本直接恢复 ${res.local_restored} 项${res.excluded_skipped ? `，跳过已排除 ${res.excluded_skipped} 项` : ''}`)
    await Promise.all([loadRepairs(), loadCheckResults()])
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    busy.value = false
  }
}

function toggleHealthPanel() {
  healthPanelOpen.value = !healthPanelOpen.value
  if (healthPanelOpen.value) {
    void loadCheckResults(1)
    void loadRepairPolicy()
    void loadRepairs()
  }
}

watch(healthTab, tab => {
  if (tab === 'repairs') void loadRepairs()
})

onMounted(async () => {
  void loadAssets(1)
  try {
    const res = await api<{ items?: { id: number; title: string }[]; sources?: { id: number; title: string }[] }>('sources')
    const list = Array.isArray(res) ? res : (res.items || res.sources || [])
    sources.value = list.map(s => ({ id: s.id, title: s.title }))
  } catch { /* 来源下拉可留空 */ }
})

function formatSize(a: AssetCardView) {
  return bytes(a.file_size ?? a.size ?? 0)
}
function formatRes(a: AssetCardView) {
  return a.width && a.height ? `${a.width}×${a.height}` : ''
}
const AssetCheckStateRef = ref<AssetCheckState>('healthy')
void AssetCheckStateRef
</script>

<template>
  <section class="media-library panel stack">
    <!-- 顶部工具栏 -->
    <div class="lib-toolbar stack tight">
      <div class="row split flex-wrap gap-8">
        <div class="row gap-8 flex-wrap">
          <nav class="tabs" aria-label="媒体库布局">
            <button type="button" :aria-pressed="layout === 'grid'" :class="{ chosen: layout === 'grid' }" title="海报墙" @click="layout = 'grid'">
              <LayoutGrid />海报墙
            </button>
            <button type="button" :aria-pressed="layout === 'compact'" :class="{ chosen: layout === 'compact' }" title="紧凑网格" @click="layout = 'compact'">
              <Grid2X2 />紧凑网格
            </button>
            <button type="button" :aria-pressed="layout === 'list'" :class="{ chosen: layout === 'list' }" title="列表" @click="layout = 'list'">
              <List />列表
            </button>
          </nav>
        </div>
        <div class="row gap-8 flex-wrap">
          <button type="button" @click="toggleHealthPanel">
            <ShieldCheck />{{ healthPanelOpen ? '收起健康与补档' : '完整性检查与自动补档' }}
            <ChevronDown v-if="healthPanelOpen" /><ChevronRight v-else />
          </button>
          <button type="button" class="icon" title="刷新媒体库" aria-label="刷新媒体库" :disabled="loading" @click="loadAssets()">
            <RefreshCw />
          </button>
        </div>
      </div>

      <div class="row gap-8 flex-wrap filter-row">
        <label class="search lib-search">
          <Search />
          <input v-model="keyword" placeholder="搜索标题或文案" aria-label="搜索媒体库">
          <button v-if="keyword" type="button" class="plain clear-btn" aria-label="清空搜索" @click="keyword = ''"><X /></button>
        </label>
        <button type="button" class="filter-toggle" :aria-expanded="filtersOpen" @click="filtersOpen = !filtersOpen">
          筛选 <ChevronDown />
        </button>
        <div class="library-filters" :class="{ expanded: filtersOpen }">
          <select v-model="sourceId" aria-label="按来源筛选">
            <option value="">全部订阅源</option>
            <option v-for="s in sources" :key="s.id" :value="s.id">{{ s.title }}</option>
          </select>
          <select v-model="kind" aria-label="按资产类型筛选">
            <option value="all">全部类型</option>
            <option value="telegram">Telegram 下载</option>
            <option value="external">外部导入</option>
            <option value="derivative">衍生视频</option>
          </select>
          <select v-model="days" aria-label="按入库时间筛选">
            <option :value="0">全部时间</option>
            <option v-for="n in [1, 7, 30, 90]" :key="n" :value="n">近 {{ n }} 天入库</option>
          </select>
          <select v-model="sizeRange" aria-label="按文件大小筛选">
            <option value="">全部大小</option>
            <option value="small">小于 100 MiB</option>
            <option value="medium">100 MiB 至不足 1 GiB</option>
            <option value="large">至少 1 GiB</option>
          </select>
          <input v-model="tag" type="search" aria-label="按标签关键词筛选" placeholder="标签关键词">
        </div>
        <button v-if="filtersActive" type="button" class="plain link" @click="resetFilters">清除筛选</button>
      </div>
    </div>

    <!-- #44 / #45 完整性检查与自动补档折叠面板 -->
    <div v-if="healthPanelOpen" class="inset stack tight health-box">
      <div class="row split flex-wrap gap-8">
        <nav class="tabs">
          <button type="button" :class="{ chosen: healthTab === 'checks' }" @click="healthTab = 'checks'">完整性检查</button>
          <button type="button" :class="{ chosen: healthTab === 'repairs' }" @click="healthTab = 'repairs'">自动补档</button>
        </nav>
        <div v-if="healthTab === 'checks'" class="row gap-8 flex-wrap">
          <button type="button" :disabled="!!checkRunning" @click="startIntegrity('quick')">
            <ShieldCheck />{{ checkRunning === 'quick' ? '检查中…' : '快速完整性检查' }}
          </button>
          <button type="button" :disabled="!!checkRunning" @click="startIntegrity('full')">
            <Shield />{{ checkRunning === 'full' ? '哈希校验中…' : '完整哈希校验' }}
          </button>
        </div>
      </div>

      <template v-if="healthTab === 'checks'">
        <div class="check-summary-grid">
          <button
            v-for="cs in checkStates"
            :key="cs.key"
            type="button"
            class="check-stat"
            :class="{ active: checkFilter === cs.key }"
            @click="checkFilter = checkFilter === cs.key ? '' : cs.key"
          >
            <small>{{ cs.label }}</small>
            <b>{{ checkStateCount(cs.key) }}</b>
          </button>
        </div>
        <div v-if="checkResults.length" class="check-list stack tight">
          <div v-for="r in checkResults" :key="r.asset_id + '-' + (r.run_id || '')" class="row split check-item">
            <div class="grow">
              <strong class="clip">{{ r.file_name || r.path || ('资产 #' + r.asset_id) }}</strong>
              <small class="muted">
                #{{ r.asset_id }} · {{ when(r.checked_at) }}
                <template v-if="r.reason"> · {{ r.reason }}</template>
              </small>
            </div>
            <span class="pill" :class="checkStateClass(r.state)">{{ checkStateLabel(r.state) }}</span>
            <button
              v-if="['missing', 'size_mismatch', 'hash_mismatch'].includes(r.state)"
              type="button"
              class="small-btn"
              :disabled="busy"
              @click="openAsset({ id: r.asset_id, file_name: r.file_name || ('#' + r.asset_id) } as AssetCardView)"
            >查看</button>
          </div>
          <div class="pager">
            <span class="muted">共 {{ checkTotal }} 条</span>
            <button type="button" :disabled="checkPage <= 1 || checkLoading" @click="loadCheckResults(checkPage - 1)">上一页</button>
            <span>{{ checkPage }}</span>
            <button type="button" :disabled="checkPage * 30 >= checkTotal || checkLoading" @click="loadCheckResults(checkPage + 1)">下一页</button>
          </div>
        </div>
        <p v-else class="muted">暂无异常或匹配的检查记录。可点击上方按钮立即执行检查。</p>
      </template>

      <template v-else>
        <div class="row gap-8 flex-wrap repair-policy-row">
          <label>补档策略
            <select v-model="repairPolicy.mode">
              <option v-for="(label, m) in repairModeLabels" :key="m" :value="m">{{ label }}</option>
            </select>
          </label>
          <label>每日补档上限（个）
            <input v-model.number="repairPolicy.daily_limit" type="number" min="0" max="500">
          </label>
          <button type="button" class="primary" @click="saveRepairPolicy">保存策略</button>
          <button type="button" :disabled="busy" @click="startRepair(false)"><Wrench />一键补档异常</button>
          <button v-if="selected.length" type="button" :disabled="busy" @click="startRepair(true)">补档已选 ({{ selected.length }})</button>
        </div>
        <small class="muted">提示：用户主动清理或已排除删除的文件不会被自动补回；同内容本地副本优先直接恢复。</small>
        <div v-if="repairs.length" class="check-list stack tight">
          <div v-for="rp in repairs.slice(0, 20)" :key="rp.id" class="row split check-item">
            <div class="grow">
              <strong>补档 #{{ rp.id }} · 资产 #{{ rp.asset_id }}</strong>
              <small class="muted">
                尝试 {{ rp.attempt || 0 }} 次 · {{ when(rp.updated_at || rp.created_at) }}
                <template v-if="rp.error_msg || rp.reason"> · {{ rp.error_msg || rp.reason }}</template>
              </small>
            </div>
            <span class="pill" :class="['done', 'completed', 'restored'].includes(rp.state || rp.status || '') ? 'completed' : 'warn'">
              {{ rp.state || rp.status || '待处理' }}
            </span>
          </div>
        </div>
        <p v-else-if="!repairsLoading" class="muted">当前没有进行中的补档任务。</p>
      </template>
    </div>

    <!-- 多选操作条 -->
    <div class="row split flex-wrap gap-8 lib-select-bar">
      <button type="button" class="plain link" :aria-pressed="selecting" :disabled="busy || (!items.length && !selecting)" @click="toggleSelectionMode">
        <CheckSquare />{{ selecting ? '取消选择' : '选择视频' }}
      </button>
      <label v-if="selecting" class="check check-select">
        <input type="checkbox" :checked="allOnPageSelected" @change="toggleSelectPage">
        本页全选
      </label>
      <template v-if="selected.length">
        <span class="muted">已选 {{ selected.length }} 项</span>
        <button type="button" class="small-btn" :disabled="busy" @click="batchFlag('favorite', true)"><Star />批量收藏</button>
        <button type="button" class="small-btn" :disabled="busy" @click="batchFlag('protected', true)"><Shield />批量保护</button>
        <button type="button" class="small-btn" :disabled="busy" @click="startRepair(true)"><Wrench />补档选中</button>
      </template>
      <span class="push muted">共 {{ total }} 个视频资产</span>
    </div>

    <!-- 海报墙 / 紧凑网格 -->
    <div v-if="loading && !items.length" class="asset-wall" :class="layout === 'compact' ? 'compact' : 'grid'" role="status" aria-label="正在加载媒体库">
      <div v-for="n in 6" :key="n" class="skeleton asset-cover" />
    </div>
    <div v-else-if="layout !== 'list'" class="asset-wall" :class="layout">
      <article
        v-for="a in items"
        :key="a.id"
        class="asset-card"
        :class="{ selected: selected.includes(a.id), compact: layout === 'compact' }"
        @click="selecting ? toggleSelect(a.id) : openAsset(a)"
      >
        <div class="asset-cover">
          <div v-if="!loadedCovers.has(a.id) || failedCovers.has(a.id)" class="cover-fallback">
            <span v-if="failedCovers.has(a.id)" class="no-cover-label">无图片</span>
          </div>
          <img
            v-if="!failedCovers.has(a.id)"
            class="asset-real-cover"
            :src="coverSrc(a)"
            :alt="a.title || a.file_name"
            loading="lazy"
            decoding="async"
            @load="onCoverLoad(a.id)"
            @error="onCoverError(a.id)"
          >
          <div class="cover-badges">
            <span v-if="formatRes(a)" class="res-badge">{{ formatRes(a) }}</span>
            <span v-if="a.duration_sec" class="duration-badge">{{ mmss(a.duration_sec) }}</span>
          </div>
          <div class="flag-badges">
            <Heart v-if="hasFav(a)" class="fav-icon" />
            <Shield v-if="isProtected(a)" class="prot-icon" />
          </div>
          <button
            type="button"
            v-if="selecting"
            class="card-check"
            :class="{ checked: selected.includes(a.id) }"
            :aria-pressed="selected.includes(a.id)"
            :aria-label="'选择 ' + (a.title || a.file_name)"
            @click.stop="toggleSelect(a.id)"
          >
            <CheckSquare v-if="selected.includes(a.id)" /><Square v-else />
          </button>
          <div v-if="!selecting" class="play-overlay"><Play /></div>
        </div>
        <div class="asset-meta stack tight">
          <button type="button" class="plain asset-title clip" :aria-pressed="selecting ? selected.includes(a.id) : undefined" :title="a.title || a.file_name">{{ a.title || a.file_name }}</button>
          <small class="muted clip" :title="a.source_title">
            {{ a.source_title || (a.kind === 'external' ? '外部导入' : 'Telegram') }} · {{ formatSize(a) }}
          </small>
        </div>
      </article>
    </div>

    <!-- 列表模式 -->
    <div v-else class="asset-list">
      <div v-for="a in items" :key="a.id" class="asset-list-row" @click="selecting ? toggleSelect(a.id) : openAsset(a)">
        <input v-if="selecting" v-model="selected" type="checkbox" :value="a.id" :aria-label="'选择 ' + (a.title || a.file_name)" @click.stop>
        <div class="list-thumb">
          <span v-if="failedCovers.has(a.id)" class="no-cover-label">无图片</span>
          <img
            v-else
            :src="coverSrc(a)"
            alt=""
            loading="lazy"
            @error="onCoverError(a.id)"
          >
        </div>
        <div class="grow list-main">
          <div class="row gap-6">
            <button type="button" class="plain asset-title clip" :aria-pressed="selecting ? selected.includes(a.id) : undefined">{{ a.title || a.file_name }}</button>
            <Heart v-if="hasFav(a)" class="fav-icon" />
            <Shield v-if="isProtected(a)" class="prot-icon" />
          </div>
          <small class="muted clip">
            {{ a.source_title || '外部导入' }} · {{ formatSize(a) }}
            <template v-if="formatRes(a)"> · {{ formatRes(a) }}</template>
            <template v-if="a.duration_sec"> · {{ duration(a.duration_sec) }}</template>
          </small>
        </div>
        <span class="muted list-date">{{ when(a.completed_at || a.created_at) }}</span>
        <Play class="list-play" />
      </div>
    </div>

    <div v-if="!items.length && !loading" class="empty">
      <Film />
      <span>{{ filtersActive ? '没有符合筛选条件的视频资产' : '媒体库暂无已索引视频' }}</span>
    </div>

    <div class="row split pager-row">
      <Pager :page="page" :pages="pages" :total="total" @change="p => { cursor = ''; loadAssets(p) }" />
      <button
        v-if="nextCursor"
        type="button"
        class="plain link"
        @click="cursor = nextCursor; loadAssets(page + 1, true)"
      >游标下一页 →</button>
    </div>

    <AssetDetailDrawer
      v-if="openAssetId"
      :asset-id="openAssetId"
      :initial="openAssetInitial"
      @close="openAssetId = undefined"
      @updated="onAssetUpdated"
    />
  </section>
</template>

<style scoped>
.media-library { gap: 12px }
.lib-search { flex: 1 1 240px; max-width: 420px; position: relative }
.clear-btn { padding: 0; min-height: 0 }
.clear-btn :deep(svg) { width: 14px; height: 14px }
.lib-select-bar { padding: 4px 0 }
.asset-wall { display: grid; gap: 14px }
.asset-wall.grid { grid-template-columns: repeat(auto-fill, minmax(min(100%, 230px), 1fr)) }
.asset-wall.compact { grid-template-columns: repeat(auto-fill, minmax(132px, 1fr)); gap: 10px }
.asset-card {
  min-width: 0;
  background: var(--panel);
  border: 1px solid var(--edge);
  border-radius: var(--radius-md);
  overflow: hidden;
  cursor: pointer;
  transition: transform 0.18s var(--spring-snappy), box-shadow 0.18s ease, border-color 0.18s ease;
}
.asset-title.plain { display: block; padding: 0; min-height: 0; max-width: 100%; text-align: left; font: inherit; font-weight: 600; }
.asset-card:focus-within, .asset-list-row:focus-within { outline: 2px solid var(--blue); outline-offset: 2px; }
.asset-card:hover { transform: translateY(-2px); box-shadow: var(--shadow-hover); border-color: var(--edge-strong) }
.asset-card.selected { border-color: var(--solid); box-shadow: 0 0 0 2px var(--ring) }
.asset-cover { position: relative; aspect-ratio: 16 / 9; background: var(--soft); overflow: hidden }
.asset-card.compact .asset-cover { aspect-ratio: 16 / 9 }
.asset-cover img { width: 100%; height: 100%; object-fit: cover; display: block }
.asset-cover .asset-art-bg,
.list-thumb .asset-art-bg { position: absolute; inset: 0; }
.asset-cover .asset-real-cover { position: relative; z-index: 1; transition: transform 0.3s ease; }
.asset-card:hover .asset-real-cover { transform: scale(1.04); }
.asset-card .card-check { z-index: 3; }
.cover-fallback {
  position: absolute; inset: 0; display: flex; flex-direction: column; align-items: center; justify-content: center;
  gap: 4px; color: var(--muted); background: var(--soft);
}
.cover-fallback svg { width: 28px; height: 28px; opacity: 0.65 }
.cover-badges { position: absolute; left: 6px; right: 6px; bottom: 6px; z-index: 2; display: flex; justify-content: flex-end; gap: 4px; pointer-events: none }
.duration-badge, .res-badge {
  background: rgba(0, 0, 0, 0.7); color: #fff; font-size: 10.5px; line-height: 1.3; padding: 1px 5px; border-radius: 4px;
}
.flag-badges { position: absolute; z-index: 2; top: 6px; right: 6px; display: flex; gap: 4px }
.fav-icon { width: 15px; height: 15px; color: #ff9500; fill: #ff9500 }
.prot-icon { width: 15px; height: 15px; color: #34c759 }
.asset-cover .flag-badges .fav-icon, .asset-cover .flag-badges .prot-icon {
  background: rgba(0, 0, 0, 0.55); border-radius: 4px; padding: 2px; box-sizing: content-box; width: 13px; height: 13px;
}
.card-check {
  position: absolute; top: 6px; left: 6px; min-height: 0; padding: 2px; border: none; border-radius: 6px;
  background: var(--panel); color: var(--blue); width: 28px; height: 28px; box-shadow: var(--shadow-xs);
}
.card-check.checked { background: var(--solid); color: #fff }
.card-check svg { width: 16px; height: 16px; display: block }
.play-overlay {
  z-index: 2; position: absolute; inset: 0; display: flex; align-items: center; justify-content: center;
  background: rgba(0, 0, 0, 0.2); opacity: 0; transition: opacity 0.15s ease; pointer-events: none; color: #fff;
}
.asset-card:hover .play-overlay { opacity: 1 }
.play-overlay svg { width: 34px; height: 34px; fill: rgba(255,255,255,0.85); filter: drop-shadow(0 2px 8px rgba(0,0,0,0.4)) }
.asset-meta { padding: 8px 10px; font-size: 14px }
.asset-meta small { font-size: 12px }
.asset-card.compact .asset-meta { padding: 6px 8px; font-size: 12px }
.asset-list { display: flex; flex-direction: column }
.asset-list-row {
  display: flex; align-items: center; gap: 10px; padding: 8px 6px; border-bottom: 0.5px solid var(--edge); cursor: pointer; border-radius: 8px;
}
.asset-list-row:hover { background: var(--soft) }
.list-thumb { position: relative; width: 88px; aspect-ratio: 16 / 9; border-radius: 6px; overflow: hidden; background: var(--soft); flex: none; display: flex; align-items: center; justify-content: center }
.list-thumb img { width: 100%; height: 100%; object-fit: cover }
.list-thumb svg { width: 22px; height: 22px; color: var(--muted) }
.list-main { display: flex; flex-direction: column; gap: 2px; font-size: 13px }
.list-date { font-size: 12px; flex: none }
.list-play { width: 16px; height: 16px; color: var(--muted) }
.small-empty { padding: 10px }
.health-box { background: var(--soft) }
.check-summary-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(92px, 1fr)); gap: 8px }
.check-stat {
  background: var(--panel); border: 0.5px solid var(--edge); border-radius: var(--radius-sm); padding: 8px 10px;
  display: flex; flex-direction: column; align-items: flex-start; gap: 2px; box-shadow: none;
}
.check-stat b { font-size: 18px }
.check-stat.active { outline: 2px solid var(--solid); border-color: var(--solid) }
.check-item { padding: 6px 0; border-bottom: 0.5px solid var(--edge); gap: 8px }
.check-item small { display: block }
.repair-policy-row label { display: flex; flex-direction: column; gap: 4px; font-size: 12px }
.small-btn { min-height: 28px; padding: 3px 9px; font-size: 12px }
.filter-toggle { display: none }
.library-filters { display: contents }
.library-filters > * { min-width: 0; width: 100% }
.filter-row { display: grid; grid-template-columns: repeat(auto-fit, minmax(130px, 1fr)); gap: 8px }
.filter-row > * { min-width: 0; width: 100%; max-width: none }
.filter-row .lib-search { grid-column: span 2 }
@media (max-width: 660px) {
  .filter-row .lib-search { grid-column: auto }
  .filter-row { grid-template-columns: minmax(0, 1fr) 80px }
  .filter-toggle { display: inline-flex; padding-inline: 6px }
  .filter-toggle[aria-expanded=true] { color: var(--blue); background: var(--pale) }
  .library-filters { display: none }
  .library-filters.expanded { grid-column: 1/-1; display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px }
  .library-filters input { grid-column: 1/-1 }
  .lib-toolbar :is(button, select, input), .lib-select-bar button { min-height: 44px }
  .lib-toolbar .icon { width: 44px }
  .asset-card .card-check::after { content: ''; position: absolute; inset: -8px }
  .asset-card.compact .res-badge { display: none }
  .asset-card.compact .card-check { width: 24px; height: 24px; top: 3px; left: 3px }
  .asset-card.compact .card-check::after { inset: -10px }
  .asset-card.compact .cover-badges { bottom: 2px; right: 2px }
  .asset-meta { padding: 7px; font-size: 13px }
  .asset-wall.grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px }
  .asset-wall.compact { grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px }
  .list-date { display: none }
}
</style>
