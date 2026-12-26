<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import type { Component } from 'vue'
import { useRouter } from 'vue-router'
import {
  Activity, ArrowRight, ArrowUpRight, Bell, CalendarDays, ChevronRight, Cloud, Copy, FileSearch,
  FileUp, Film, FolderInput, FolderSync, Folders, Gauge, History, Layers, Link2, ListFilter, Network,
  Plus, Radio, RotateCcw, ScrollText, Search, SearchX, ShieldCheck, Tags, Trash2, TriangleAlert, Users, X,
} from 'lucide-vue-next'
import { dashboard } from './api'
import { navigation } from './router'
import { bytes } from './api'
import { videoName } from './videoStorage'

const props = defineProps<{ open: boolean }>()
const emit = defineEmits<{
  close: []
  quick: [payload: { links?: string; tab?: 'link' | 'import'; autoParse?: boolean }]
}>()

const router = useRouter()
const dlg = ref<HTMLDialogElement>()
const inputRef = ref<HTMLInputElement>()
const listRef = ref<HTMLElement>()
const query = ref('')
const activeIndex = ref(0)
let lastTrigger: HTMLElement | null = null

interface PaletteItem {
  id: string
  group: string
  label: string
  desc: string
  keywords: string
  icon: Component
  run: () => void
}

function go(path: string) {
  return () => {
    closeDialog()
    void router.push(path)
  }
}

const shortcutItems = computed<PaletteItem[]>(() => {
  const failed = dashboard.value?.counts?.failed || 0
  const list: PaletteItem[] = [
    {
      id: 'act-link', group: '快捷操作', label: '链接下载与批量导入', desc: '工作台 → 快速下载', keywords: '单链接 解析 新建任务 下载',
      icon: Link2,
      run: () => { closeDialog(); emit('quick', { tab: 'link' }) },
    },
    {
      id: 'act-batch', group: '快捷操作', label: '批量文件导入', desc: '导入 TXT / CSV / JSON 链接清单', keywords: '批量 文件 txt csv json 导入',
      icon: FileUp,
      run: () => { closeDialog(); emit('quick', { tab: 'import' }) },
    },
    {
      id: 'act-sub', group: '快捷操作', label: '添加订阅', desc: '频道订阅 → 添加订阅', keywords: '频道 群组 订阅 source',
      icon: Plus,
      run: go('/sources?action=add'),
    },
  ]
  list.push({
    id: 'act-fail', group: '快捷操作', label: '查看失败任务', desc: failed ? `${failed} 个失败任务待处理` : '下载任务 → 失败', keywords: '失败 重试 重新下载 error',
    icon: failed ? TriangleAlert : RotateCcw,
    run: go('/tasks?status=failed'),
  })
  return list
})

const toolItems: PaletteItem[] = [
  { id: 't-index', group: '功能与设置直达', label: '归档查缺', desc: '检查缺失文件并补档', keywords: '查漏 补档 校验 归档查缺', icon: FileSearch, run: go('/tasks/index') },
  { id: 't-import', group: '功能与设置直达', label: '导入本地视频', desc: '把 NAS 已有视频加入媒体库', keywords: '外部导入 本地视频 存量导入', icon: FolderInput, run: go('/storage?tab=import') },
  { id: 't-unified', group: '功能与设置直达', label: '多账号统一队列', desc: '跨 Telegram 账号查看与调度任务', keywords: '多账号 统一队列 all tasks', icon: Layers, run: go('/all-tasks') },
  { id: 't-scans', group: '功能与设置直达', label: '历史扫描', desc: '扫描历史消息并补下视频', keywords: '历史扫描 扫描记录 扫描历史消息', icon: History, run: go('/sources/scans') },
  { id: 't-skips', group: '功能与设置直达', label: '已跳过的视频', desc: '查看过滤原因，选择是否补下', keywords: '跳过记录 已跳过', icon: ListFilter, run: go('/sources/skips') },
  { id: 't-routing', group: '功能与设置直达', label: '标签分流', desc: '按 #旅行 等标签分配保存目录', keywords: '标签 路由 分类规则', icon: Tags, run: go('/routing') },
  { id: 't-reorg', group: '功能与设置直达', label: '整理已有文件', desc: '先预览文件移动的目标位置', keywords: '归档 重整 存量整理', icon: FolderSync, run: go('/tasks/history') },
  { id: 't-filter', group: '功能与设置直达', label: '过滤规则', desc: '管理黑白名单和广告过滤条件', keywords: '关键词 屏蔽 过滤', icon: ListFilter, run: go('/settings/download') },
  { id: 't-pools', group: '功能与设置直达', label: '多存储池', desc: '查看 NAS 卷或修改存储分配策略', keywords: '磁盘 多盘 存储池 pools', icon: Layers, run: go('/storage?tab=pools') },
  { id: 't-dedup', group: '功能与设置直达', label: '重复文件去重', desc: '按重复组核对文件，再选择保留项', keywords: '清理 重复视频 去重 duplicates', icon: Copy, run: go('/storage?tab=duplicates') },
  { id: 't-retention', group: '功能与设置直达', label: '自动清理与回收站', desc: '找回最近删除的文件或调整保留天数', keywords: '找回 恢复 自动清理 回收站 retention', icon: Trash2, run: go('/storage?tab=retention') },
  { id: 't-accounts', group: '功能与设置直达', label: 'Telegram 账号', desc: '管理主账号和备用账号的登录状态', keywords: '扫码 多账号 登录 telegram', icon: Users, run: go('/connect/account') },
  { id: 't-proxy', group: '功能与设置直达', label: '网络与代理', desc: '测试节点延迟，切换代理与故障转移策略', keywords: '节点 网络测速 线路 代理 proxy', icon: Network, run: go('/connect/proxy') },
  { id: 't-drive', group: '功能与设置直达', label: '网盘直传', desc: '绑定 Google Drive 并选择目标文件夹', keywords: '云盘 谷歌 drive', icon: Cloud, run: go('/connect/drive') },
  { id: 't-limit', group: '功能与设置直达', label: '并发与下载档位', desc: '设置下载限速、并发与线程档位', keywords: '速度 带宽 限速 慢 并发 gauge', icon: Gauge, run: go('/settings/download') },
  { id: 't-schedule', group: '功能与设置直达', label: '下载计划与额度', desc: '设置下载时段和每日流量上限', keywords: '定时 调度 配额 计划', icon: CalendarDays, run: go('/settings/download') },
  { id: 't-dir', group: '功能与设置直达', label: '下载目录与归档', desc: '默认保存位置、文件命名与自动转码', keywords: '路径 文件夹 格式 目录', icon: Folders, run: go('/settings/download') },
  { id: 't-notify', group: '功能与设置直达', label: '通知与联动', desc: '选择下载成功和失败的通知方式', keywords: '推送 Bot 通知 通知与联动', icon: Bell, run: go('/settings/notifications') },
  { id: 't-security', group: '功能与设置直达', label: '安全与快捷指令', desc: '管理两步验证和快捷指令令牌', keywords: '密码 令牌 安全 token', icon: ShieldCheck, run: go('/settings/security') },
  { id: 't-logs', group: '功能与设置直达', label: '运行日志', desc: '查看最近的连接及下载记录', keywords: '错误 日志 log', icon: ScrollText, run: go('/settings/logs') },
  { id: 't-health', group: '功能与设置直达', label: '服务健康', desc: '检查下载引擎、代理和存储状态', keywords: '系统监控 健康 health', icon: Activity, run: go('/dashboard?health=1') },
]

const pageItems = computed<PaletteItem[]>(() =>
  navigation.map(item => ({
    id: 'page-' + item.path,
    group: '全部页面',
    label: item.name,
    desc: '打开页面',
    keywords: '页面 ' + item.name,
    icon: item.icon as Component,
    run: go(item.path),
  })),
)

const sourceItems = computed<PaletteItem[]>(() =>
  (dashboard.value?.sources || []).map(s => ({
    id: 'src-' + s.id,
    group: '已订阅频道',
    label: s.title,
    desc: s.enabled && s.auto_watch ? '订阅频道 · 自动监听中' : '订阅频道 · 未开启自动监听',
    keywords: '频道 ' + s.title,
    icon: Radio,
    run: go('/sources'),
  })),
)

const recentItems = computed<PaletteItem[]>(() =>
  (dashboard.value?.recent || []).slice(0, 20).map(t => ({
    id: 'recent-' + t.id,
    group: '最近入库视频',
    label: videoName(t),
    desc: `已入库 · ${bytes(t.file_size)}`,
    keywords: '视频 入库 ' + videoName(t),
    icon: Film,
    run: go('/tasks/library'),
  })),
)

interface RenderRow {
  kind: 'header' | 'item'
  key: string
  label?: string
  item?: PaletteItem
  index?: number
}

const filteredItems = computed<PaletteItem[]>(() => {
  const q = query.value.trim().toLowerCase()
  const all = [...shortcutItems.value, ...toolItems, ...pageItems.value, ...sourceItems.value, ...recentItems.value]
  if (q) {
    // 支持空格分词的多关键词匹配，中文与英文均可检索
    const terms = q.split(/\s+/).filter(Boolean)
    return all.filter(item => {
      const hay = (item.label + ' ' + item.desc + ' ' + item.keywords).toLowerCase()
      return terms.every(term => hay.includes(term))
    })
  }
  const preferred = new Set(['act-link', 'act-sub', 'act-batch', 'act-fail', 't-limit', 't-proxy', 't-dedup', 't-accounts'])
  const recommended = all.filter(item => preferred.has(item.id))
  const recent = recentItems.value.slice(0, 3)
  return [...recommended, ...recent]
})

const rows = computed<RenderRow[]>(() => {
  const out: RenderRow[] = []
  let lastGroup = ''
  filteredItems.value.forEach((item, index) => {
    if (item.group !== lastGroup) {
      out.push({ kind: 'header', key: 'h-' + item.group, label: query.value.trim() ? item.group : index === 0 ? '常用功能' : item.group })
      lastGroup = item.group
    }
    out.push({ kind: 'item', key: item.id, item, index })
  })
  return out
})

watch(query, () => {
  activeIndex.value = 0
})

watch(
  () => props.open,
  async open => {
    if (open) {
      lastTrigger = document.activeElement as HTMLElement | null
      query.value = ''
      activeIndex.value = 0
      await nextTick()
      if (dlg.value && !dlg.value.open) dlg.value.showModal()
      inputRef.value?.focus()
    } else if (dlg.value?.open) {
      dlg.value.close()
    }
  },
)

function closeDialog() {
  if (dlg.value?.open) dlg.value.close()
  emit('close')
}

function onDialogClose() {
  emit('close')
  lastTrigger?.focus?.()
  lastTrigger = null
}

function onBackdropClick(e: MouseEvent) {
  const el = dlg.value
  if (!el || e.target !== el) return
  const rect = el.getBoundingClientRect()
  if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
    closeDialog()
  }
}

function scrollActiveIntoView() {
  void nextTick(() => {
    listRef.value?.querySelector('.palette-item.active')?.scrollIntoView({ block: 'nearest' })
  })
}

function onInputKeydown(e: KeyboardEvent) {
  if (e.key === 'Enter') e.preventDefault()
  if (e.isComposing || e.keyCode === 229) return
  const total = filteredItems.value.length
  if (!total) return
  if (e.key === 'ArrowDown') {
    e.preventDefault()
    activeIndex.value = (activeIndex.value + 1) % total
    scrollActiveIntoView()
  } else if (e.key === 'ArrowUp') {
    e.preventDefault()
    activeIndex.value = (activeIndex.value - 1 + total) % total
    scrollActiveIntoView()
  } else if (e.key === 'Enter') {
    filteredItems.value[activeIndex.value]?.run()
  }
}

// 当焦点在结果列表按钮上时同样支持上下箭头移动
function onListKeydown(e: KeyboardEvent) {
  if (e.isComposing || e.keyCode === 229) return
  const total = filteredItems.value.length
  if (!total) return
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault()
    activeIndex.value = e.key === 'ArrowDown'
      ? (activeIndex.value + 1) % total
      : (activeIndex.value - 1 + total) % total
    scrollActiveIntoView()
    void nextTick(() => {
      listRef.value?.querySelector<HTMLButtonElement>('.palette-item.active')?.focus()
    })
  } else if (e.key === 'Enter') {
    e.preventDefault()
    filteredItems.value[activeIndex.value]?.run()
  }
}
</script>

<template>
  <dialog
    ref="dlg"
    class="palette-dialog"
    aria-labelledby="palette-heading"
    @cancel.prevent="closeDialog"
    @close="onDialogClose"
    @click="onBackdropClick"
  >
    <h2 id="palette-heading" class="sr-only">全局搜索</h2>
    <div class="palette-search-row">
      <Search class="palette-search-icon" aria-hidden="true" />
      <input
        ref="inputRef"
        v-model="query"
        type="search"
        role="combobox"
        aria-expanded="true"
        aria-controls="palette-results"
        :aria-activedescendant="filteredItems[activeIndex] ? 'pi-' + filteredItems[activeIndex].id : undefined"
        aria-autocomplete="list"
        aria-label="搜索功能、视频或频道"
        placeholder="搜索功能、视频或频道"
        autocomplete="off"
        @keydown="onInputKeydown"
      >
      <button type="button" class="icon palette-close" aria-label="关闭全局搜索" @click="closeDialog"><X /></button>
    </div>

    <div id="palette-results" ref="listRef" class="palette-results" role="listbox" aria-label="搜索结果" @keydown="onListKeydown">
      <template v-for="row in rows" :key="row.key">
        <div v-if="row.kind === 'header'" class="palette-group-label">{{ row.label }}</div>
        <button
          v-else-if="row.item && row.index !== undefined"
          :id="'pi-' + row.item.id"
          type="button"
          role="option"
          :aria-selected="row.index === activeIndex"
          class="palette-item"
          :class="{ active: row.index === activeIndex }"
          @mouseenter="activeIndex = row.index!"
          @focus="activeIndex = row.index!"
          @click="row.item!.run()"
        >
          <component :is="row.item.icon" class="palette-item-icon" aria-hidden="true" />
          <span class="grow palette-item-text">
            <strong>{{ row.item.label }}</strong>
            <small>{{ row.item.desc }}</small>
          </span>
          <ArrowRight v-if="row.index === activeIndex" class="palette-item-arrow active" aria-hidden="true" />
          <ChevronRight v-else class="palette-item-arrow" aria-hidden="true" />
        </button>
      </template>

      <div v-if="!filteredItems.length" class="palette-empty" role="status">
        <SearchX aria-hidden="true" />
        <strong>未找到结果</strong>
        <span>未找到结果，试试「订阅」「代理」「去重」或「日志」</span>
      </div>
    </div>

    <footer class="palette-footer">
      <span><kbd>↑</kbd><kbd>↓</kbd> 选择</span>
      <span><kbd>Enter</kbd> 打开</span>
      <span><kbd>Esc</kbd> 关闭</span>
      <span class="push"><ArrowUpRight />实时数据直达</span>
    </footer>
  </dialog>
</template>

<style scoped>
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}

.palette-dialog {
  width: min(600px, 94vw);
  margin: 11vh auto auto;
  padding: 0;
  border: 1px solid var(--edge);
  border-radius: var(--radius-xl);
  background: var(--panel);
  color: var(--fg);
  box-shadow: 0 24px 80px rgba(12, 37, 69, 0.22), 0 4px 16px rgba(12, 37, 69, 0.08);
  overflow: hidden;
}

.palette-dialog::backdrop {
  background: rgba(16, 33, 67, 0.32);
  backdrop-filter: blur(4px);
  -webkit-backdrop-filter: blur(4px);
}

.palette-search-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 12px 14px 12px 20px;
  border-bottom: 1px solid var(--edge);
}

.palette-search-row:focus-within {
  border-color: var(--blue);
  box-shadow: inset 0 -1px var(--blue);
}

.palette-search-icon {
  width: 20px;
  height: 20px;
  color: var(--blue);
  flex: none;
}

.palette-search-row input {
  flex: 1;
  min-width: 0;
  border: 0 !important;
  background: transparent !important;
  box-shadow: none !important;
  font-size: 16px;
  padding: 6px 0 !important;
  min-height: 36px;
  outline: none !important;
}

.palette-search-row input::-webkit-search-cancel-button,
.palette-search-row input::-webkit-search-decoration {
  -webkit-appearance: none;
  appearance: none;
  display: none;
}

.palette-close {
  width: 32px;
  min-height: 32px;
}

.palette-results {
  max-height: min(52vh, 460px);
  overflow-y: auto;
  padding: 6px 10px 10px;
}

.palette-group-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--muted);
  padding: 10px 12px 5px;
}

.palette-item {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: flex-start;
  gap: 12px;
  padding: 9px 12px;
  border: 0;
  border-radius: 10px;
  background: transparent;
  box-shadow: none;
  text-align: left;
  min-height: 50px;
  transition: background-color 0.14s ease;
}

.palette-item:hover,
.palette-item.active {
  background: var(--pale);
  color: var(--blue);
}

.palette-item:focus-visible {
  outline: 2.5px solid #66acff;
  outline-offset: -2px;
}

.palette-item-icon {
  width: 19px;
  height: 19px;
  color: var(--blue);
  flex: none;
}

.palette-item-text strong {
  font-size: 14px;
  font-weight: 600;
  color: var(--fg);
  display: block;
}

.palette-item.active .palette-item-text strong {
  color: var(--blue);
}

.palette-item-text small {
  font-size: 12px;
  margin-top: 1px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.palette-item-arrow {
  width: 15px;
  height: 15px;
  color: var(--muted);
  flex: none;
}

.palette-item-arrow.active {
  color: var(--blue);
}

.palette-empty {
  min-height: 190px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--muted);
  text-align: center;
  padding: 20px;
}

.palette-empty svg {
  width: 32px;
  height: 32px;
  margin-bottom: 4px;
}

.palette-empty strong {
  color: var(--fg-2);
  font-size: 15px;
}

.palette-footer {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 9px 18px;
  border-top: 1px solid var(--edge);
  background: var(--soft);
  font-size: 12px;
  color: var(--muted);
  flex-wrap: wrap;
}

.palette-footer span {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.palette-footer svg {
  width: 13px;
  height: 13px;
}

kbd {
  font: 11px "Segoe UI", sans-serif;
  color: var(--fg-2);
  background: var(--panel);
  border: 1px solid var(--edge-strong);
  padding: 1px 5px;
  border-radius: 5px;
}

@media (max-width: 660px) {
  .palette-dialog {
    margin-top: 4dvh;
    max-height: 92dvh;
  }
  .palette-search-row { padding: 8px 8px 8px 14px; gap: 8px; }
  .palette-close { width: 44px; min-height: 44px; }
  .palette-results { max-height: min(60dvh, 92dvh - 64px); overscroll-behavior: contain; }
  .palette-footer { display: none; }
}
</style>
