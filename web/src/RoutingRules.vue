<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowDown, ArrowUp, Eye, FolderSync, FolderTree, Hash, Plus, Sparkles, Trash2 } from 'lucide-vue-next'
import { bytes, notify, post, run } from './api'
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

const discovering = ref(false)
const discoveringArchive = ref(false)
const discovered = ref<DiscoveredTag[]>()
const discoverOrigin = ref<'channel' | 'archive'>('channel')
const scannedCount = ref(0)
const taggedCount = ref(0)
const untaggedCount = ref(0)
const previewing = ref(false)
const preview = ref<RoutingPreview>()

const showRulesEditor = computed(() => props.global || config.value.routing_mode !== 'inherit_global')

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
}

function addExcludeTag(tag: string) {
  const clean = tag.replace(/^#+/, '').trim()
  if (!clean) return
  const cur = config.value.exclude_tags || []
  if (cur.some(t => t.toLowerCase() === clean.toLowerCase())) return
  config.value = { ...config.value, exclude_tags: [...cur, clean] }
  preview.value = undefined
  notify(`已将 #${clean} 加入黑名单排除`)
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
  ;[next[i], next[j]] = [next[j], next[i]]
  config.value = { ...config.value, rules: next }
  preview.value = undefined
}

function removeRule(i: number) {
  const next = [...(config.value.rules || [])]
  next.splice(i, 1)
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
  <section :class="global ? 'panel stack span2' : 'inset stack'">
    <div class="row split" style="flex-wrap:wrap;gap:8px">
      <h2 class="heading-with-icon"><FolderTree />{{ global ? '全局 #标签 智能路由与分类' : '#标签 自动下载与分类路由' }}</h2>
      <div class="row" style="gap:6px;flex-wrap:wrap">
        <button v-if="global || sourceId" type="button" :disabled="discoveringArchive || busy" @click="discoverArchive">
          <FolderSync />{{ discoveringArchive ? '分析中…' : '从已下载视频提取规则' }}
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
      为所有继承全局策略的订阅源提供统一 #标签 过滤、分类子目录、跨共享目录投递及飞牛影视 <code>.nfo</code> 类型标签写入。
    </small>
    <small v-else>
      支持设置「仅下载带指定 #标签 的视频（白名单模式）」并按标签自动分目录、跨共享盘投递或切换剧集/电影布局。
    </small>

    <div class="grid2">
      <label v-if="!global">规则生效方式
        <select v-model="config.routing_mode" @change="preview = undefined">
          <option value="inherit_global">继承全局路由预设</option>
          <option value="append_global">本订阅规则优先，未命中再走全局</option>
          <option value="custom_only">仅使用本订阅独立规则</option>
        </select>
      </label>
      <label>接收策略（过滤开关）
        <select v-model="config.tag_ingest_mode" @change="preview = undefined">
          <option value="all">全部接收 · 按规则分类归档</option>
          <option value="whitelist_only">白名单模式 · 仅下载命中规则的视频</option>
        </select>
      </label>
    </div>

    <label>黑名单排除 #标签（命中任一直接跳过不下载，逗号分隔）
      <input
        :value="(config.exclude_tags || []).join('，')"
        placeholder="例如：广告，预告，花絮，抽奖"
        @change="config = { ...config, exclude_tags: parseList(($event.target as HTMLInputElement).value, true) }; preview = undefined"
      >
    </label>

    <div v-if="isSaved" class="rule-card stack tight">
      <div class="row split">
        <strong class="heading-with-icon"><Hash />收藏夹 #标签 遥控器（上下文继承）</strong>
        <label class="check">
          <input v-model="config.saved_context_tag.enabled" type="checkbox" @change="preview = undefined">
          启用遥控器
        </label>
      </div>
      <small>
        手机转发他人视频到收藏夹无法附带文字时：先在收藏夹发一条纯文本（如 <code>#纪录片</code>），接下来指定时间内连续转发进来的无标签视频会自动归入该标签！（发送 <code>#结束</code> 可随时清空）
      </small>
      <label v-if="config.saved_context_tag.enabled" style="max-width:240px">标签生效时长（分钟，按消息发送时间计）
        <input v-model.number="config.saved_context_tag.ttl_minutes" type="number" min="1" max="1440" required>
      </label>
    </div>

    <div v-if="discovered" class="rule-card stack tight">
      <div class="row split" style="flex-wrap:wrap;gap:8px">
        <strong v-if="discoverOrigin === 'archive'">
          已分析 {{ scannedCount }} 个已下载视频（含标签 {{ taggedCount }} 个，无标签 {{ untaggedCount }} 个）
        </strong>
        <strong v-else>最近 {{ scannedCount }} 条消息高频 #标签（点击一键建规则）</strong>
        <div class="row" style="gap:8px">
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
            <small style="display:inline">
              ({{ item.video_count || item.message_count }}<template v-if="item.total_bytes"> · {{ bytes(item.total_bytes) }}</template>)
            </small>
          </span>
          <span v-if="hasRuleForTag(item.tag)" class="pill completed" style="font-size:11px;padding:1px 6px">已建规则</span>
          <button v-else type="button" class="tag-act ok" title="添加为下载分类规则" @click="addRule(item.tag)">+建规则</button>
          <span v-if="isExcludedTag(item.tag)" class="pill failed" style="font-size:11px;padding:1px 6px">已排除</span>
          <button v-else type="button" class="tag-act err" title="加入排除黑名单" @click="addExcludeTag(item.tag)">排除</button>
        </div>
      </div>
      <small v-else>{{ discoverOrigin === 'archive' ? '已下载视频中暂未检测到带 # 的标签。' : '最近消息中未检测到带 # 的标签。' }}</small>
    </div>

    <template v-if="showRulesEditor">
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

      <div v-for="(item, i) in config.rules" :key="item.id || i" class="rule-card stack tight">
        <div class="row split">
          <div class="row" style="gap:8px">
            <span class="pill" :class="item.action === 'skip' ? 'failed' : 'completed'">
              规则 #{{ i + 1 }} · {{ item.action === 'skip' ? '跳过不下载' : '下载并分类' }}
            </span>
            <strong v-if="item.name">{{ item.name }}</strong>
          </div>
          <div class="actions">
            <button type="button" class="icon" title="上移优先级" aria-label="上移" :disabled="i === 0" @click="moveRule(i, -1)"><ArrowUp /></button>
            <button type="button" class="icon" title="下移优先级" aria-label="下移" :disabled="i === config.rules.length - 1" @click="moveRule(i, 1)"><ArrowDown /></button>
            <button type="button" class="icon danger" title="删除规则" aria-label="删除" @click="removeRule(i)"><Trash2 /></button>
          </div>
        </div>

        <div class="grid2">
          <label>分类 / 规则名称
            <input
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
          <label>命中后动作
            <select
              :value="item.action || 'download'"
              @change="patchRule(i, r => ({ ...r, action: ($event.target as HTMLSelectElement).value as 'download' | 'skip' }))"
            >
              <option value="download">自动下载并归入此分类</option>
              <option value="skip">直接跳过（不下载）</option>
            </select>
          </label>
        </div>

        <div class="grid2">
          <label>匹配 #标签（逗号分隔，可省去 #）
            <input
              :value="(item.match.tags || []).join('，')"
              placeholder="例如：纪录片，自然，BBC"
              @change="patchRule(i, r => ({ ...r, match: { ...r.match, tags: parseList(($event.target as HTMLInputElement).value, true) } }))"
            >
          </label>
          <label>标签组合逻辑
            <select
              :value="item.match.tag_match || 'any'"
              @change="patchRule(i, r => ({ ...r, match: { ...r.match, tag_match: ($event.target as HTMLSelectElement).value as 'any' | 'all' } }))"
            >
              <option value="any">满足任一标签即可 (OR)</option>
              <option value="all">必须同时包含全部标签 (AND)</option>
            </select>
          </label>
        </div>

        <div class="grid2">
          <label>本规则排除 #标签（NOT，可选）
            <input
              :value="(item.match.exclude_tags || []).join('，')"
              placeholder="例如：片段，预告"
              @change="patchRule(i, r => ({ ...r, match: { ...r.match, exclude_tags: parseList(($event.target as HTMLInputElement).value, true) } }))"
            >
          </label>
          <label>匹配文案或文件名关键词（可选）
            <input
              :value="(item.match.keywords || []).join('，')"
              placeholder="留空仅按 #标签 匹配"
              @change="patchRule(i, r => ({ ...r, match: { ...r.match, keywords: parseList(($event.target as HTMLInputElement).value) } }))"
            >
          </label>
        </div>

        <details v-if="item.action !== 'skip'">
          <summary>高级路由动作（跨目录直投 / 覆盖影视布局 / 优先置顶）</summary>
          <div class="stack" style="margin-top:10px">
            <div class="grid2">
              <label>归档子目录名（填了默认建在频道目录下）
                <input
                  :value="item.target.no_subdir ? '' : (item.target.category_subdir ?? item.name)"
                  :disabled="item.target.no_subdir"
                  placeholder="默认与分类名一致"
                  @input="patchRule(i, r => ({ ...r, target: { ...r.target, category_subdir: ($event.target as HTMLInputElement).value.trim() } }))"
                >
              </label>
              <label>覆盖飞牛影视布局
                <select
                  :value="item.target.media_mode || ''"
                  @change="patchRule(i, r => ({ ...r, target: { ...r.target, media_mode: ($event.target as HTMLSelectElement).value } }))"
                >
                  <option value="">继承订阅默认布局</option>
                  <option v-for="(text, key) in layouts" :key="key" :value="key">{{ text }}</option>
                </select>
              </label>
            </div>
            <div class="row" style="gap:16px;flex-wrap:wrap">
              <label class="check">
                <input
                  type="checkbox"
                  :checked="Boolean(item.target.no_subdir)"
                  @change="patchRule(i, r => ({ ...r, target: { ...r.target, no_subdir: ($event.target as HTMLInputElement).checked } }))"
                >
                不建分类子目录（直接放入目标频道根目录）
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
          </div>
        </details>
      </div>
    </template>

    <div v-if="preview" class="rule-card stack tight">
      <div class="row split">
        <strong>试跑结果：抽样 {{ preview.scanned }} 条消息 → 预计下载 {{ preview.matched }} 个视频（{{ bytes(preview.bytes) }}）</strong>
        <button type="button" class="plain" @click="preview = undefined">关闭预览</button>
      </div>
      <div v-if="preview.buckets?.length" class="stack tight">
        <div v-for="b in preview.buckets" :key="b.target_dir + b.category" class="row split" style="font-size:12.5px">
          <span><strong>{{ b.category }}</strong> · <code class="mono">{{ b.target_dir }}</code></span>
          <span class="pill completed">{{ b.count }} 条 · {{ bytes(b.bytes) }}</span>
        </div>
      </div>
      <div v-if="preview.sample_paths?.length" class="stack tight">
        <small>落盘路径示例：</small>
        <code v-for="p in preview.sample_paths" :key="p" class="path-line">{{ p }}</code>
      </div>
      <div v-if="preview.skipped && Object.keys(preview.skipped).length" class="row" style="gap:6px;flex-wrap:wrap">
        <span v-for="(cnt, reason) in preview.skipped" :key="reason" class="pill">{{ reasons[reason] || reason }} {{ cnt }}</span>
      </div>
    </div>

    <div class="row split">
      <button v-if="showRulesEditor" type="button" @click="addRule()"><Plus />添加 #标签 路由规则</button>
      <span v-else />
      <button v-if="global || sourceId" type="button" :disabled="busy" @click="emit('reorg')">
        <FolderSync />预览并整理已下载文件
      </button>
    </div>
  </section>
</template>
