<script setup lang="ts">
import { computed, nextTick, ref, useId } from 'vue'
import { ArrowDown, ArrowUp, ChevronDown, Eye, FolderSync, FolderTree, Hash, Plus, Search, Sparkles, Trash2, X } from 'lucide-vue-next'
import { bytes, notify, post, run } from './api'
import { currentMediaLibraryName } from './platform'
import { layouts, reasons, type DiscoveredTag, type RoutingConfig, type RoutingPreview, type RoutingRule, type Rule } from './models'
import Directory from './Directory.vue'

const config = defineModel<RoutingConfig>({ required: true })
const props = defineProps<{
  global?: boolean
  busy?: boolean
  sourceId?: number
  peerKey?: string
  isSaved?: boolean
  sourceTitle?: string
  sourceTargetDir?: string
  sourceMediaMode?: string
  sourceTemplate?: string
  filterRules?: Partial<Rule>
}>()
const emit = defineEmits<{ reorg: [] }>()

const ingestRadioName = useId()
const discovering = ref(false)
const discoveringArchive = ref(false)
const discovered = ref<DiscoveredTag[]>()
const discoverOrigin = ref<'channel' | 'archive'>('channel')
const scannedCount = ref(0)
const taggedCount = ref(0)
const untaggedCount = ref(0)
const previewing = ref(false)
const preview = ref<RoutingPreview>()
const expandedIds = ref<Set<string>>(new Set())
const ruleFilter = ref('')
const listEl = ref<HTMLElement>()

const showRulesEditor = computed(() => props.global || config.value.routing_mode !== 'inherit_global')

function ruleKey(item: RoutingRule, index: number) {
  return item.id || `__idx_${index}`
}

const indexedRules = computed(() =>
  (config.value.rules || []).map((item, index) => ({
    item,
    index,
    key: ruleKey(item, index),
  })),
)

const isFiltering = computed(() => ruleFilter.value.trim().length > 0)

const filteredRules = computed(() => {
  const q = ruleFilter.value.trim().replace(/^#+/, '').toLowerCase()
  if (!q) return indexedRules.value
  return indexedRules.value.filter(({ item }) => {
    const haystack = [
      item.name,
      ...(item.match.tags || []),
      ...(item.match.keywords || []),
      ...(item.match.exclude_tags || []),
      item.target.category_subdir || '',
      item.target.target_dir || '',
    ]
    return haystack.some(v => v && v.toLowerCase().includes(q))
  })
})

function isExpanded(key: string) {
  return expandedIds.value.has(key)
}

function toggleRule(key: string) {
  if (expandedIds.value.has(key)) {
    const next = new Set(expandedIds.value)
    next.delete(key)
    expandedIds.value = next
  } else {
    expandedIds.value = new Set([key])
  }
}

const allExpanded = computed(() =>
  filteredRules.value.length > 0 && filteredRules.value.every(entry => expandedIds.value.has(entry.key)),
)

function toggleExpandAll() {
  if (allExpanded.value) {
    expandedIds.value = new Set()
  } else {
    expandedIds.value = new Set(filteredRules.value.map(entry => entry.key))
  }
}

function ruleDestLabel(item: RoutingRule): string {
  if (item.action === 'skip') return ''
  if (item.target.target_dir) return '跨目录直投'
  if (item.target.no_subdir) return '频道根目录'
  return `频道/${item.target.category_subdir || item.name || '未命名'}`
}

const fallbackSummary = computed(() => {
  const parts: string[] = []
  if (config.value.tag_ingest_mode === 'all') {
    const map: Record<string, string> = {
      none: '留在频道根目录',
      primary_tag: '按首个 #标签 建目录',
      uncategorized: `归入「${config.value.uncategorized_dir || '未分类'}」`,
    }
    parts.push('未命中：' + (map[config.value.fallback_mode] || '留在频道根目录'))
  } else {
    parts.push('未命中：自动跳过')
  }
  parts.push(config.value.multi_match_policy === 'hardlink_all' ? '多命中：同卷硬链接' : '多命中：首条优先')
  return parts.join(' · ')
})

function ruleAdvancedBadges(item: RoutingRule): string[] {
  const badges: string[] = []
  if (item.match.tag_match === 'all') badges.push('AND 全部命中')
  if (item.match.exclude_tags?.length) badges.push(`排除 ${item.match.exclude_tags.length} 标签`)
  if (item.match.keywords?.length) badges.push(`${item.match.keywords.length} 个关键词`)
  if (item.action !== 'skip') {
    if (item.target.target_dir) badges.push('跨目录直投')
    if (item.target.no_subdir) badges.push('不建子目录')
    else if (item.target.category_subdir && item.target.category_subdir !== item.name) {
      badges.push(`目录：${item.target.category_subdir}`)
    }
    if (item.target.media_mode) badges.push(`布局：${layouts[item.target.media_mode] || item.target.media_mode}`)
    if ((item.target.priority || 0) > 0) badges.push('优先置顶')
  }
  return badges
}

function hasRuleForTag(tag: string) {
  const low = tag.toLowerCase()
  return (config.value.rules || []).some(r =>
    r.name.toLowerCase() === low || r.match.tags.some(t => t.toLowerCase() === low),
  )
}

function isExcludedTag(tag: string) {
  const low = tag.toLowerCase()
  return (config.value.exclude_tags || []).some(t => t.toLowerCase() === low)
}

const uncoveredTags = computed(() =>
  (discovered.value || []).filter(item => !hasRuleForTag(item.tag) && !isExcludedTag(item.tag)),
)

function parseList(raw: string, stripHash = false) {
  return raw
    .split(/[,，\n]/)
    .map(s => (stripHash ? s.trim().replace(/^#+/, '') : s.trim()))
    .filter(Boolean)
}

function setIngestMode(mode: 'all' | 'whitelist_only') {
  config.value = { ...config.value, tag_ingest_mode: mode }
  preview.value = undefined
}

function addRule(prefillTag?: string) {
  const clean = prefillTag ? prefillTag.replace(/^#+/, '').trim() : ''
  if (!props.global && config.value.routing_mode === 'inherit_global') {
    config.value = { ...config.value, routing_mode: 'append_global' }
  }
  if (clean) {
    const idx = (config.value.rules || []).findIndex(r => r.name === clean || r.match.tags.some(t => t.toLowerCase() === clean.toLowerCase()))
    if (idx >= 0) {
      notify(`规则「${config.value.rules[idx].name}」已包含 #${clean}`)
      return
    }
  }
  const nextRule: RoutingRule = {
    id: 'rule_' + Date.now() + '_' + ((config.value.rules?.length || 0) + 1),
    name: clean,
    action: 'download',
    match: { tags: clean ? [clean] : [], tag_match: 'any', exclude_tags: [], keywords: [] },
    target: { category_subdir: clean, priority: 0 },
  }
  config.value = { ...config.value, rules: [...(config.value.rules || []), nextRule] }
  preview.value = undefined
  if (clean) {
    notify(`已添加分类规则「${clean}」`)
  } else {
    ruleFilter.value = ''
    expandedIds.value = new Set([nextRule.id!])
    nextTick(() => {
      const row = listEl.value?.querySelector(`[data-rule-key="${nextRule.id}"]`)
      row?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
      const input = row?.querySelector<HTMLInputElement>('.rule-name-input')
      input?.focus()
    })
  }
}

function addExcludeTag(tag: string) {
  const clean = tag.replace(/^#+/, '').trim()
  if (!clean) return
  const cur = config.value.exclude_tags || []
  if (cur.some(t => t.toLowerCase() === clean.toLowerCase())) return
  config.value = { ...config.value, exclude_tags: [...cur, clean] }
  preview.value = undefined
  notify(`已将 #${clean} 加入排除黑名单`)
}

function patchRule(i: number, updater: (r: RoutingRule) => RoutingRule) {
  const next = [...(config.value.rules || [])]
  next[i] = updater({
    ...next[i],
    match: { ...next[i].match },
    target: { ...next[i].target },
  })
  config.value = { ...config.value, rules: next }
  preview.value = undefined
}

function moveRule(i: number, delta: number) {
  const next = [...(config.value.rules || [])]
  const j = i + delta
  if (j < 0 || j >= next.length) return
  const keyI = ruleKey(next[i], i)
  const keyJ = ruleKey(next[j], j)
  const expI = expandedIds.value.has(keyI)
  const expJ = expandedIds.value.has(keyJ)
  ;[next[i], next[j]] = [next[j], next[i]]
  if (!next[i].id || !next[j].id) {
    const updated = new Set(expandedIds.value)
    updated.delete(keyI)
    updated.delete(keyJ)
    if (expI) updated.add(ruleKey(next[j], j))
    if (expJ) updated.add(ruleKey(next[i], i))
    expandedIds.value = updated
  }
  config.value = { ...config.value, rules: next }
  preview.value = undefined
}

function removeRule(i: number) {
  const cur = config.value.rules || []
  const removed = cur[i]
  const next = [...cur]
  next.splice(i, 1)
  if (removed) {
    const updated = new Set<string>()
    for (const k of expandedIds.value) {
      if (k === ruleKey(removed, i)) continue
      const match = /^__idx_(\d+)$/.exec(k)
      if (match) {
        const oldIdx = Number(match[1])
        if (oldIdx > i) updated.add(`__idx_${oldIdx - 1}`)
        else updated.add(k)
      } else {
        updated.add(k)
      }
    }
    expandedIds.value = updated
  }
  config.value = { ...config.value, rules: next }
  preview.value = undefined
}

function addAllUncoveredRules() {
  const targets = uncoveredTags.value
  if (!targets.length) return
  if (!props.global && config.value.routing_mode === 'inherit_global') {
    config.value = { ...config.value, routing_mode: 'append_global' }
  }
  const baseTs = Date.now()
  const existing = config.value.rules || []
  const added: RoutingRule[] = targets.map((item, idx) => ({
    id: `rule_${baseTs}_${existing.length + idx + 1}`,
    name: item.tag,
    action: 'download',
    match: { tags: [item.tag], tag_match: 'any', exclude_tags: [], keywords: [] },
    target: { category_subdir: item.tag, priority: 0 },
  }))
  config.value = { ...config.value, rules: [...existing, ...added] }
  preview.value = undefined
  notify(`已批量生成 ${added.length} 条分类规则，请确认后保存或直接「预览并整理已下载文件」`)
}

async function discover() {
  if (discovering.value || (!props.sourceId && !props.peerKey)) return
  discovering.value = true
  await run(async () => {
    const idPart = props.sourceId || 0
    const res = await post<{ scanned: number; tags: DiscoveredTag[] }>(`sources/${idPart}/discover-tags`, {
      peer_key: props.peerKey || '',
      sample_size: 300,
    })
    discoverOrigin.value = 'channel'
    discovered.value = res.tags || []
    scannedCount.value = res.scanned || 0
    if (!discovered.value.length) notify('最近消息中暂未发现 #标签')
  })
  discovering.value = false
}

async function discoverArchive() {
  if (discoveringArchive.value) return
  discoveringArchive.value = true
  await run(async () => {
    const res = await post<{ scanned: number; tagged: number; untagged: number; tags: DiscoveredTag[] }>('archive/discover-tags', {
      source_id: props.sourceId || 0,
    })
    discoverOrigin.value = 'archive'
    discovered.value = res.tags || []
    scannedCount.value = res.scanned || 0
    taggedCount.value = res.tagged || 0
    untaggedCount.value = res.untagged || 0
    if (!res.scanned) notify('暂无已下载完成的视频')
    else if (!discovered.value.length) notify(`已分析 ${res.scanned} 个已下载视频，暂未发现 #标签`)
  })
  discoveringArchive.value = false
}

async function runPreview() {
  if (previewing.value || (!props.sourceId && !props.peerKey)) return
  previewing.value = true
  await run(async () => {
    const idPart = props.sourceId || 0
    preview.value = await post<RoutingPreview>(`sources/${idPart}/routing/preview`, {
      peer_key: props.peerKey || '',
      title: props.sourceTitle || '',
      target_dir: props.sourceTargetDir || '',
      media_mode: props.sourceMediaMode || '',
      naming_template: props.sourceTemplate || '',
      sample_size: 100,
      filter_rules: props.filterRules || {},
      routing: config.value,
    })
  })
  previewing.value = false
}
</script>
<template>
  <section :class="global ? 'panel stack' : 'inset stack'">
    <div class="panel-head">
      <h2 class="heading-with-icon"><FolderTree />{{ global ? '全局 #标签 智能路由' : '#标签 自动筛选与分类' }}</h2>
      <div class="hub-actions">
        <button v-if="global || sourceId" type="button" :disabled="discoveringArchive || busy" @click="discoverArchive">
          <FolderSync />{{ discoveringArchive ? '分析中…' : '从已下载提取 #标签' }}
        </button>
        <button v-if="!global && (sourceId || peerKey)" type="button" :disabled="discovering || busy" @click="discover">
          <Sparkles />{{ discovering ? '扫描中…' : '嗅探频道 #标签' }}
        </button>
        <button v-if="!global && (sourceId || peerKey)" type="button" :disabled="previewing || busy" @click="runPreview">
          <Eye />{{ previewing ? '预览中…' : '试跑预览' }}
        </button>
      </div>
    </div>

    <small v-if="global">
      为所有继承全局策略的订阅提供统一的 `#标签` 过滤、自动分目录、跨共享盘直投及{{ currentMediaLibraryName }} <code>.nfo</code> 类型标签写入。
    </small>

    <!-- 第 1 步：接收策略与规则作用域 -->
    <label v-if="!global">规则生效方式
      <select v-model="config.routing_mode" @change="preview = undefined">
        <option value="inherit_global">继承全局路由预设（推荐）</option>
        <option value="append_global">本订阅规则优先，未命中再走全局</option>
        <option value="custom_only">仅使用本订阅独立规则</option>
      </select>
    </label>

    <div class="choice-grid">
      <label class="choice-card" :class="{ chosen: config.tag_ingest_mode === 'all' }">
        <input type="radio" :checked="config.tag_ingest_mode === 'all'" :name="ingestRadioName" @change="setIngestMode('all')">
        <div>
          <strong>全部接收并分类</strong>
          <small>下载全部视频，命中下方规则自动归入对应子目录或媒体库。</small>
        </div>
      </label>
      <label class="choice-card" :class="{ chosen: config.tag_ingest_mode === 'whitelist_only' }">
        <input type="radio" :checked="config.tag_ingest_mode === 'whitelist_only'" :name="ingestRadioName" @change="setIngestMode('whitelist_only')">
        <div>
          <strong>白名单：仅下命中 #标签</strong>
          <small>只下载命中下方规则的视频，未命中标签的视频自动跳过。</small>
        </div>
      </label>
    </div>

    <label>排除黑名单 #标签（可选，命中任一直接跳过不下载，逗号分隔）
      <input
        :value="(config.exclude_tags || []).join('，')"
        placeholder="例如：广告，预告，花絮，抽奖"
        @change="config = { ...config, exclude_tags: parseList(($event.target as HTMLInputElement).value, true) }; preview = undefined"
      >
    </label>

    <div v-if="isSaved" class="rule-card stack tight">
      <div class="row split">
        <strong class="heading-with-icon"><Hash />收藏夹 #标签 遥控器</strong>
        <label class="check">
          <input v-model="config.saved_context_tag.enabled" type="checkbox" @change="preview = undefined">
          启用遥控器
        </label>
      </div>
      <small>
        手机转发视频无法附带文字时，先在收藏夹发纯文本（如 <code>#纪录片</code>），有效期内连续转发的无标签视频将自动继承该标签（发 <code>#结束</code> 清空）。
      </small>
      <label v-if="config.saved_context_tag.enabled" class="field-narrow">有效时长（分钟）
        <input v-model.number="config.saved_context_tag.ttl_minutes" type="number" min="1" max="1440" required>
      </label>
    </div>

    <!-- 自动提取的高频标签气泡云 -->
    <div v-if="discovered" class="rule-card stack tight">
      <div class="panel-head">
        <strong v-if="discoverOrigin === 'archive'">
          已分析 {{ scannedCount }} 个已下载视频（含标签 {{ taggedCount }} 个，无标签 {{ untaggedCount }} 个）
        </strong>
        <strong v-else>最近 {{ scannedCount }} 条消息高频 #标签（点击一键建规）</strong>
        <div class="row gap-8">
          <button v-if="uncoveredTags.length" type="button" class="primary" @click="addAllUncoveredRules">
            <Plus />一键生成全部未建规则 ({{ uncoveredTags.length }})
          </button>
          <button type="button" class="plain" @click="discovered = undefined">收起</button>
        </div>
      </div>
      <div v-if="discovered.length" class="tag-cloud">
        <div v-for="item in discovered" :key="item.tag" class="tag-chip" :title="item.sample_titles?.join(' / ') || ''">
          <span>
            #{{ item.tag }}
            <small class="inline">
              ({{ item.video_count || item.message_count }}<template v-if="item.total_bytes"> · {{ bytes(item.total_bytes) }}</template>)
            </small>
          </span>
          <span v-if="hasRuleForTag(item.tag)" class="pill completed tag-pill-sm">已建规则</span>
          <button v-else type="button" class="tag-act ok" title="添加为下载分类规则" @click="addRule(item.tag)">+建规则</button>
          <span v-if="isExcludedTag(item.tag)" class="pill failed tag-pill-sm">已排除</span>
          <button v-else type="button" class="tag-act err" title="加入排除黑名单" @click="addExcludeTag(item.tag)">排除</button>
        </div>
      </div>
      <small v-else>{{ discoverOrigin === 'archive' ? '已下载视频中暂未检测到带 # 的标签。' : '最近消息中未检测到带 # 的标签。' }}</small>
    </div>

    <!-- 第 2 步：紧凑折叠规则列表（手风琴式） -->
    <template v-if="showRulesEditor">
      <div class="rule-toolbar">
        <div class="rule-toolbar-left">
          <strong class="rule-toolbar-title">
            分类规则
            <span class="rule-count">
              <template v-if="isFiltering">{{ filteredRules.length }} / </template>{{ config.rules.length }}
            </span>
          </strong>
          <div v-if="config.rules.length >= 4 || isFiltering" class="rule-search">
            <Search class="rule-search-icon" />
            <input
              v-model="ruleFilter"
              type="text"
              class="rule-search-input"
              placeholder="搜索规则名、#标签、目录…"
              aria-label="搜索分类规则"
            >
            <button
              v-if="isFiltering"
              type="button"
              class="rule-search-clear"
              aria-label="清空搜索"
              @click="ruleFilter = ''"
            >
              <X />
            </button>
          </div>
        </div>
        <div class="rule-toolbar-actions">
          <button
            v-if="filteredRules.length > 0"
            type="button"
            class="plain rule-toolbar-btn"
            @click="toggleExpandAll"
          >
            {{ allExpanded ? '收起全部' : '展开全部' }}
          </button>
          <button type="button" class="rule-toolbar-btn" @click="addRule()">
            <Plus />添加规则
          </button>
        </div>
      </div>

      <div v-if="!config.rules.length" class="rule-empty">
        暂无分类规则，点击右上角「添加规则」或上方「从已下载提取 #标签」快速生成。
      </div>

      <div v-else-if="!filteredRules.length" class="rule-empty">
        <span>未找到匹配「{{ ruleFilter }}」的规则</span>
        <button type="button" class="plain" @click="ruleFilter = ''">清空搜索</button>
      </div>

      <div v-else ref="listEl" class="rule-list" :class="{ compact: !global }">
        <div
          v-for="{ item, index: i, key } in filteredRules"
          :key="key"
          :data-rule-key="key"
          class="rule-row"
          :class="{ expanded: isExpanded(key) }"
        >
          <div
            class="rule-row-head"
            role="button"
            tabindex="0"
            :aria-expanded="isExpanded(key)"
            @click="toggleRule(key)"
            @keydown.enter.self.prevent="toggleRule(key)"
            @keydown.space.self.prevent="toggleRule(key)"
          >
            <div class="rule-row-main">
              <span class="rule-idx">#{{ i + 1 }}</span>
              <span class="pill rule-act-pill" :class="item.action === 'skip' ? 'failed' : 'completed'">
                {{ item.action === 'skip' ? '跳过' : '下载' }}
              </span>
              <strong class="rule-name" :class="{ unnamed: !item.name }">
                {{ item.name || '未命名规则' }}
              </strong>

              <div v-if="item.match.tags?.length" class="rule-tag-list">
                <span v-for="tag in item.match.tags.slice(0, 3)" :key="tag" class="rule-mini-tag">#{{ tag }}</span>
                <span
                  v-if="item.match.tags.length > 3"
                  class="rule-mini-tag more"
                  :title="item.match.tags.slice(3).map(t => '#' + t).join('，')"
                >
                  +{{ item.match.tags.length - 3 }}
                </span>
              </div>
              <span v-else-if="item.match.keywords?.length" class="rule-mini-tag">
                关键词 {{ item.match.keywords.length }}
              </span>
              <span v-else class="rule-warn-hint">未设标签</span>
            </div>

            <div class="rule-row-side">
              <span v-if="ruleDestLabel(item)" class="rule-dest" :title="ruleDestLabel(item)">
                → {{ ruleDestLabel(item) }}
              </span>
              <span
                v-if="ruleAdvancedBadges(item).length"
                class="rule-adv-dot"
                :title="ruleAdvancedBadges(item).join(' · ')"
              >
                {{ ruleAdvancedBadges(item).length }} 项高级
              </span>
              <div class="actions rule-row-actions" @click.stop>
                <button
                  type="button"
                  class="icon"
                  :title="isFiltering ? '清空搜索后可调整顺序' : '上移优先级'"
                  aria-label="上移"
                  :disabled="i === 0 || isFiltering"
                  @click="moveRule(i, -1)"
                >
                  <ArrowUp />
                </button>
                <button
                  type="button"
                  class="icon"
                  :title="isFiltering ? '清空搜索后可调整顺序' : '下移优先级'"
                  aria-label="下移"
                  :disabled="i === config.rules.length - 1 || isFiltering"
                  @click="moveRule(i, 1)"
                >
                  <ArrowDown />
                </button>
                <button
                  type="button"
                  class="icon danger"
                  title="删除规则"
                  aria-label="删除"
                  @click="removeRule(i)"
                >
                  <Trash2 />
                </button>
              </div>
              <ChevronDown class="rule-chevron" :class="{ open: isExpanded(key) }" />
            </div>
          </div>

          <div v-if="isExpanded(key)" class="rule-row-body stack tight">
            <div class="grid2">
              <label>分类 / 规则名称
                <input
                  class="rule-name-input"
                  :value="item.name"
                  placeholder="例如：4K纪录片"
                  required
                  @input="patchRule(i, r => {
                    const val = ($event.target as HTMLInputElement).value.trim()
                    if (!r.target.category_subdir || r.target.category_subdir === r.name) r.target.category_subdir = val
                    r.name = val
                    return r
                  })"
                >
              </label>
              <label>匹配 #标签（逗号分隔，可省去 #）
                <input
                  :value="(item.match.tags || []).join('，')"
                  placeholder="例如：纪录片，自然，BBC"
                  @change="patchRule(i, r => ({ ...r, match: { ...r.match, tags: parseList(($event.target as HTMLInputElement).value, true) } }))"
                >
              </label>
            </div>

            <div class="grid2">
              <label>命中后动作
                <select
                  :value="item.action || 'download'"
                  @change="patchRule(i, r => ({ ...r, action: ($event.target as HTMLSelectElement).value as 'download' | 'skip' }))"
                >
                  <option value="download">自动下载并归入此分类</option>
                  <option value="skip">直接跳过（不下载）</option>
                </select>
              </label>
              <div v-if="item.action !== 'skip'" class="stack tight end-aligned">
                <small>默认归档至 <code>频道/{{ item.target.no_subdir ? '' : (item.target.category_subdir || item.name || '分类名') }}</code></small>
              </div>
            </div>

            <!-- 低频条件与高级投递动作统一折叠，并带已启用摘要 -->
            <details class="disclosure-inline surface-raised">
              <summary>
                <span>高级条件与投递设置</span>
                <span class="summary-meta">
                  <span v-if="ruleAdvancedBadges(item).length">{{ ruleAdvancedBadges(item).join(' · ') }}</span>
                  <span v-else>默认</span>
                  <ChevronDown class="disclosure-chevron" />
                </span>
              </summary>
              <div class="stack">
                <div class="grid2">
                  <label>标签组合逻辑
                    <select
                      :value="item.match.tag_match || 'any'"
                      @change="patchRule(i, r => ({ ...r, match: { ...r.match, tag_match: ($event.target as HTMLSelectElement).value as 'any' | 'all' } }))"
                    >
                      <option value="any">满足任一标签即可 (OR)</option>
                      <option value="all">必须同时包含全部标签 (AND)</option>
                    </select>
                  </label>
                  <label>本规则排除 #标签（NOT，可选）
                    <input
                      :value="(item.match.exclude_tags || []).join('，')"
                      placeholder="例如：片段，预告"
                      @change="patchRule(i, r => ({ ...r, match: { ...r.match, exclude_tags: parseList(($event.target as HTMLInputElement).value, true) } }))"
                    >
                  </label>
                </div>
                <label>匹配文案或文件名关键词（可选）
                  <input
                    :value="(item.match.keywords || []).join('，')"
                    placeholder="留空仅按 #标签 匹配"
                    @change="patchRule(i, r => ({ ...r, match: { ...r.match, keywords: parseList(($event.target as HTMLInputElement).value) } }))"
                  >
                </label>

                <template v-if="item.action !== 'skip'">
                  <div class="grid2">
                    <label>自定义子目录名
                      <input
                        :value="item.target.no_subdir ? '' : (item.target.category_subdir ?? item.name)"
                        :disabled="item.target.no_subdir"
                        placeholder="默认与分类名一致"
                        @input="patchRule(i, r => ({ ...r, target: { ...r.target, category_subdir: ($event.target as HTMLInputElement).value.trim() } }))"
                      >
                    </label>
                    <label>覆盖媒体库布局
                      <select
                        :value="item.target.media_mode || ''"
                        @change="patchRule(i, r => ({ ...r, target: { ...r.target, media_mode: ($event.target as HTMLSelectElement).value } }))"
                      >
                        <option value="">继承订阅默认布局</option>
                        <option v-for="(text, key) in layouts" :key="key" :value="key">{{ text }}</option>
                      </select>
                    </label>
                  </div>
                  <div class="row gap-16">
                    <label class="check">
                      <input
                        type="checkbox"
                        :checked="Boolean(item.target.no_subdir)"
                        @change="patchRule(i, r => ({ ...r, target: { ...r.target, no_subdir: ($event.target as HTMLInputElement).checked } }))"
                      >
                      不建分类子目录（留在频道根目录）
                    </label>
                    <label class="check">
                      <input
                        type="checkbox"
                        :checked="(item.target.priority || 0) > 0"
                        @change="patchRule(i, r => ({ ...r, target: { ...r.target, priority: ($event.target as HTMLInputElement).checked ? 10 : 0 } }))"
                      >
                      命中后自动高优置顶下载
                    </label>
                  </div>
                  <Directory
                    :model-value="item.target.target_dir || ''"
                    optional
                    @update:model-value="val => patchRule(i, r => ({ ...r, target: { ...r.target, target_dir: val } }))"
                  />
                  <small>指定其他已授权共享目录后，命中该标签的视频将直接跨目录投递到对应媒体库。</small>
                </template>
              </div>
            </details>
          </div>
        </div>
      </div>

      <!-- 兜底与多标签策略折叠条 -->
      <details class="disclosure-inline">
        <summary>
          <span>兜底与多标签策略</span>
          <span class="summary-meta">
            <span>{{ fallbackSummary }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="grid2">
          <label v-if="config.tag_ingest_mode === 'all'">未命中规则时的兜底目录
            <select v-model="config.fallback_mode" @change="preview = undefined">
              <option value="none">不建子目录（留在频道根目录）</option>
              <option value="primary_tag">自动按首个 #标签 建子目录</option>
              <option value="uncategorized">统一归入「未分类」子目录</option>
            </select>
          </label>
          <label v-if="config.tag_ingest_mode === 'all' && config.fallback_mode !== 'none'">未分类兜底目录名
            <input v-model.trim="config.uncategorized_dir" placeholder="未分类" required>
          </label>
          <label>同视频命中多个标签规则时
            <select v-model="config.multi_match_policy" @change="preview = undefined">
              <option value="first_match">按顺序归入命中的第一条规则</option>
              <option value="hardlink_all">同卷硬链接归入所有命中分类（零双倍占盘）</option>
            </select>
          </label>
        </div>
      </details>
    </template>

    <!-- 试跑预览结果 -->
    <div v-if="preview" class="rule-card stack tight">
      <div class="row split">
        <strong>试跑结果：抽样 {{ preview.scanned }} 条消息 → 预计下载 {{ preview.matched }} 个视频（{{ bytes(preview.bytes) }}）</strong>
        <button type="button" class="plain" @click="preview = undefined">关闭预览</button>
      </div>
      <div v-if="preview.buckets?.length" class="stack tight">
        <div v-for="b in preview.buckets" :key="b.target_dir + b.category" class="row split bucket-row">
          <span><strong>{{ b.category }}</strong> · <code class="mono">{{ b.target_dir }}</code></span>
          <span class="pill completed">{{ b.count }} 条 · {{ bytes(b.bytes) }}</span>
        </div>
      </div>
      <div v-if="preview.sample_paths?.length" class="stack tight">
        <small>落盘路径示例：</small>
        <code v-for="p in preview.sample_paths" :key="p" class="path-line">{{ p }}</code>
      </div>
      <div v-if="preview.skipped && Object.keys(preview.skipped).length" class="row gap-6">
        <span v-for="(cnt, reason) in preview.skipped" :key="reason" class="pill">{{ reasons[reason] || reason }} {{ cnt }}</span>
      </div>
    </div>

    <div class="row split wrap gap-8">
      <button v-if="showRulesEditor" type="button" @click="addRule()"><Plus />添加分类规则</button>
      <span v-else />
      <button v-if="global || sourceId" type="button" :disabled="busy" @click="emit('reorg')">
        <FolderSync />预览并整理已下载文件
      </button>
    </div>
  </section>
</template>

<style scoped>
.field-narrow { max-width: 240px }
.end-aligned { justify-content: flex-end }
.tag-pill-sm { font-size: 11px; padding: 2px 7px }
.bucket-row { font-size: 12.5px }

.rule-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}

.rule-toolbar-left {
  display: flex;
  align-items: center;
  gap: 10px;
  flex: 1 1 240px;
  min-width: 0;
  flex-wrap: wrap;
}

.rule-toolbar-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13.5px;
  white-space: nowrap;
}

.rule-count {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 22px;
  height: 20px;
  padding: 0 7px;
  border-radius: 999px;
  background: var(--subtle);
  color: var(--fg-2);
  font-size: 11.5px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
}

.rule-search {
  position: relative;
  display: flex;
  align-items: center;
  flex: 1 1 180px;
  max-width: 280px;
  min-width: 150px;
}

.rule-search-icon {
  position: absolute;
  left: 9px;
  width: 14px;
  height: 14px;
  color: var(--muted);
  pointer-events: none;
}

.rule-search-input {
  width: 100%;
  min-height: 30px;
  padding: 4px 28px 4px 29px;
  font-size: 12.5px;
  border-radius: 999px;
}

.rule-search-clear {
  position: absolute;
  right: 4px;
  width: 22px;
  height: 22px;
  min-height: 22px;
  padding: 0;
  border: 0;
  border-radius: 999px;
  background: transparent;
  box-shadow: none;
  color: var(--muted);
}

.rule-search-clear:hover {
  background: var(--subtle);
  color: var(--fg);
}

.rule-search-clear :deep(svg) {
  width: 13px;
  height: 13px;
}

.rule-toolbar-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.rule-toolbar-btn {
  min-height: 30px;
  padding: 4px 10px;
  font-size: 12.5px;
}

.rule-empty {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 18px 14px;
  border-radius: var(--radius-md);
  border: 0.5px dashed var(--edge-strong);
  background: var(--soft);
  color: var(--muted);
  font-size: 12.5px;
  text-align: center;
}

.rule-list {
  border-radius: var(--radius-md);
  border: 0.5px solid var(--edge);
  background: var(--panel);
  overflow: hidden;
}

.rule-row + .rule-row {
  border-top: 0.5px solid var(--edge);
}

.rule-row-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  cursor: pointer;
  user-select: none;
  transition: background-color 0.14s ease;
}

.rule-row-head:hover {
  background: var(--soft);
}

.rule-row.expanded > .rule-row-head {
  background: var(--soft);
}

.rule-row-main {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1 1 auto;
  flex-wrap: wrap;
}

.rule-idx {
  font-family: var(--mono);
  font-size: 11.5px;
  color: var(--muted);
  min-width: 24px;
  font-variant-numeric: tabular-nums;
}

.rule-act-pill {
  font-size: 11px;
  padding: 1.5px 7px;
  flex: none;
}

.rule-name {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--fg);
  max-width: 220px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rule-name.unnamed {
  color: var(--muted);
  font-style: italic;
  font-weight: 500;
}

.rule-tag-list {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex-wrap: wrap;
  min-width: 0;
}

.rule-mini-tag {
  display: inline-flex;
  align-items: center;
  padding: 1.5px 7px;
  border-radius: 999px;
  background: var(--subtle);
  color: var(--fg-2);
  font-size: 11.5px;
  line-height: 1.45;
  max-width: 140px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rule-mini-tag.more {
  background: var(--pale);
  color: var(--blue);
  font-weight: 600;
}

.rule-warn-hint {
  font-size: 11.5px;
  color: var(--amber);
  background: var(--cream);
  padding: 1.5px 7px;
  border-radius: 999px;
}

.rule-row-side {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex: none;
}

.rule-dest {
  font-family: var(--mono);
  font-size: 11.5px;
  color: var(--muted);
  max-width: 180px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.rule-adv-dot {
  font-size: 11px;
  color: var(--blue);
  background: var(--pale);
  padding: 1.5px 7px;
  border-radius: 999px;
  white-space: nowrap;
}

.rule-row-actions {
  display: inline-flex;
  align-items: center;
  gap: 2px;
}

.rule-row-actions :deep(button.icon) {
  width: 26px;
  height: 26px;
  min-height: 26px;
  padding: 0;
}

.rule-chevron {
  width: 15px;
  height: 15px;
  color: var(--muted);
  flex: none;
  transition: transform 0.2s var(--spring-snappy);
}

.rule-chevron.open {
  transform: rotate(180deg);
}

.rule-row-body {
  padding: 12px 14px 14px;
  border-top: 0.5px solid var(--edge);
  background: var(--soft);
}

.rule-row-head:focus-visible {
  outline: 2px solid var(--blue);
  outline-offset: -2px;
}

.rule-list.compact .rule-dest {
  display: none;
}

@media (max-width: 720px) {
  .rule-dest {
    display: none;
  }
}

@media (prefers-reduced-motion: reduce) {
  .rule-chevron,
  .rule-row-head {
    transition: none;
  }
}
</style>
