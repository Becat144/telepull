<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { Bookmark, ChevronDown, ChevronRight, FileDiff, Hash, HeartPulse, History, Library, MessageSquare, Pencil, Plus, Radio, RefreshCw, Search, ShieldAlert, Trash2, Users, X } from 'lucide-vue-next'
import { api, duration, notify, onPush, post, put, query, refresh, repeat, run, usePage, when } from './api'
import { appEyebrow, currentPlatform } from './platform'
import {
  defaultRoutingConfig, layouts,
  type AdPolicy, type Dialog, type Page, type ReorgSummary, type ReplyConfig, type RoutingConfig, type Rule, type SenderSummary, type Settings, type Source, type SourceHealthView, type SourceScope,
} from './models'
import Drawer from './Drawer.vue'
import Pager from './Pager.vue'
import Directory from './Directory.vue'
import Layout from './Layout.vue'
import Rules from './Rules.vue'
import RoutingRules from './RoutingRules.vue'
import ReorgDialog from './ReorgDialog.vue'
import MessageRevisionsDrawer from './MessageRevisionsDrawer.vue'
import SourceBatchImportDrawer from './SourceBatchImportDrawer.vue'

const props = defineProps<{ embedded?: boolean }>()

const list = ref<Source[]>([])
const search = ref('')
const filtered = computed(() => list.value.filter(s => [s.title, s.peer_key, s.username].join(' ').toLowerCase().includes(search.value.toLowerCase())))
const picker = ref(false)
const q = ref('')
const { rows, page, pages, total, load, loading } = usePage<Dialog>(() => 'telegram/dialogs' + query({ q: q.value }), 20)
const kinds: Record<string, string> = { saved: '收藏夹', channel: '频道', chat: '群组', user: '用户' }
const form = ref<SourceForm>()
const id = ref(0)
const poster = ref<File>()
const busy = ref(false)
const defaults = ref<Settings>()
const reorgPreview = ref<{ sourceId: number; summary: ReorgSummary }>()
const healthMap = ref<Record<number, SourceHealthView>>({})
const checkingHealth = ref<Record<number, boolean>>({})
const batchOpen = ref(false)
const revisionSource = ref<Source>()

type SourceForm = {
  peer_key: string; peer_type: string; title: string; enabled: boolean; auto_watch: boolean; target_dir: string
  media_mode: string; naming_template: string; filter_rules: Partial<Rule>; routing: RoutingConfig; minutes: number
  initial_sync_mode: 'from_now' | 'recent_n'; initial_recent: number
  scope: SourceScope
}

const scopeTopicInput = ref('')
const topicLinkInput = ref('')
const parsingTopic = ref(false)
const senderSearch = ref('')
const manualAllowSender = ref('')
const manualDenySender = ref('')
const senders = ref<SenderSummary[]>([])
const adminsSupported = ref(true)
const loadingSenders = ref(false)
const replyConfig = ref<ReplyConfig>({ enabled: false, max_posts: 20, lookback_days: 7, budget_per_round: 20 })
const replyWatches = ref<Record<string, unknown>[]>([])
const replyBusy = ref(false)
const adPolicy = ref<AdPolicy>({ mode: 'disabled', threshold: 3, promo_keywords: [], trusted_domains: [], trusted_senders: [] })
const promoKeywordsText = ref('')
const trustedDomainsText = ref('')
const trustedSendersText = ref('')
const adPreviewBusy = ref(false)
const adPreview = ref<{ scanned: number; flagged: number; items: Record<string, unknown>[] }>()

const healthLabels: Record<SourceHealthView['state'], string> = {
  healthy: '正常', unreachable: '暂不可达', permission_pending: '权限待确认', dead: '已失效',
}
const healthClasses: Record<SourceHealthView['state'], string> = {
  healthy: 'completed', unreachable: 'warn', permission_pending: 'pending', dead: 'failed',
}
const adModeOptions: { value: AdPolicy['mode']; label: string; hint: string }[] = [
  { value: 'disabled', label: '关闭', hint: '不执行广告评分，保持原有规则行为。' },
  { value: 'observe', label: '仅观察标记', hint: '本地记录疑似广告分数与命中原因，不影响正常下载。' },
  { value: 'review', label: '转入待审核', hint: '达到分数阈值后标记待审核，由你确认是否下载。' },
  { value: 'skip', label: '自动跳过', hint: '达到分数阈值自动跳过，可在「已跳过」中补下。' },
]

const filteredSenders = computed(() => {
  const q = senderSearch.value.trim().toLowerCase()
  if (!q) return senders.value.slice(0, 40)
  return senders.value.filter(s => [s.display_name, s.sender_key, String(s.sender_id)].join(' ').toLowerCase().includes(q)).slice(0, 40)
})
const scopeSummaryText = computed(() => {
  if (!form.value) return ''
  const parts: string[] = []
  if (form.value.scope.topic_ids.length) parts.push(`${form.value.scope.topic_ids.length} 个话题`)
  if (!form.value.scope.include_general) parts.push('不含普通话题')
  if (form.value.scope.allow_senders.length) parts.push(`白名单 ${form.value.scope.allow_senders.length} 人`)
  if (form.value.scope.deny_senders.length) parts.push(`黑名单 ${form.value.scope.deny_senders.length} 人`)
  if (form.value.scope.admins_only) parts.push('仅管理员')
  return parts.length ? parts.join(' · ') : '整个群组 · 全部发送人'
})

async function update() {
  list.value = (await api<Page<Source>>('sources')).items || []
  void loadHealth()
}

async function loadHealth() {
  try {
    const res = await api<{ items: SourceHealthView[] }>('sources/health')
    const map: Record<number, SourceHealthView> = {}
    for (const item of res.items || []) map[item.source_id] = item
    healthMap.value = map
  } catch { /* 后端未提供健康接口时保留订阅自带的健康摘要 */ }
}

function sourceHealth(s: Source): SourceHealthView | undefined {
  return healthMap.value[s.id] || s.health
}

async function checkHealth(s: Source) {
  if (checkingHealth.value[s.id]) return
  checkingHealth.value = { ...checkingHealth.value, [s.id]: true }
  await run(async () => {
    const res = await post<SourceHealthView>('sources/' + s.id + '/health-check')
    healthMap.value = { ...healthMap.value, [s.id]: res }
    notify(`「${s.title}」健康检查：${healthLabels[res.state] || res.state}${res.reason ? ' · ' + res.reason : ''}`)
  })
  checkingHealth.value = { ...checkingHealth.value, [s.id]: false }
}
onMounted(() => run(async () => {
  await update()
  defaults.value = await api<Settings>('settings')
}))
onPush(({ type }) => { if (type === 'poll_event') void run(update) })
repeat(() => { if (!document.hidden && !busy.value) void run(update) }, 15000)

let timer: number | undefined
watch(q, () => {
  window.clearTimeout(timer)
  timer = window.setTimeout(() => load(1), 300)
})
onUnmounted(() => window.clearTimeout(timer))
async function sync() {
  busy.value = true
  await run(async () => { await post('telegram/dialogs/refresh'); await load(1) }, '已从 Telegram 更新对话')
  busy.value = false
}
async function add() {
  q.value = ''
  picker.value = true
  await load(1)
  if (!rows.value.length && !q.value && !busy.value) await sync()
}
function defaultScope(scope?: Partial<SourceScope>): SourceScope {
  return {
    topic_ids: [...(scope?.topic_ids || [])],
    include_general: scope?.include_general ?? true,
    unknown_topic_policy: scope?.unknown_topic_policy || 'allow',
    allow_senders: [...(scope?.allow_senders || [])],
    deny_senders: [...(scope?.deny_senders || [])],
    admins_only: scope?.admins_only ?? false,
  }
}

function edit(item: Dialog | Source) {
  const source = 'id' in item ? item : undefined
  id.value = source?.id || 0
  poster.value = undefined
  const baseRouting = source?.routing ? JSON.parse(JSON.stringify(source.routing)) as RoutingConfig : defaultRoutingConfig(false)
  if (!baseRouting.saved_context_tag) {
    baseRouting.saved_context_tag = { enabled: false, ttl_minutes: 10, reset_tags: ['结束', '重置', 'clear'] }
  }
  form.value = {
    peer_key: item.peer_key,
    peer_type: item.peer_type,
    title: item.title,
    enabled: source?.enabled ?? true,
    auto_watch: source?.auto_watch ?? true,
    target_dir: source?.target_dir ?? defaults.value?.default_target ?? '',
    media_mode: source?.media_mode || defaults.value?.media_mode || 'tvshow',
    naming_template: source?.naming_template ?? defaults.value?.naming_template ?? '',
    filter_rules: { ...source?.filter_rules },
    routing: baseRouting,
    minutes: (source?.poll_interval_sec || 60) / 60,
    initial_sync_mode: 'from_now',
    initial_recent: 50,
    scope: defaultScope(source?.scope),
  }
  picker.value = false
  resetAuxPanels(source)
  if (source) void loadSourceExtras(source)
}

function resetAuxPanels(source?: Source) {
  scopeTopicInput.value = ''
  topicLinkInput.value = ''
  senderSearch.value = ''
  manualAllowSender.value = ''
  manualDenySender.value = ''
  senders.value = []
  adminsSupported.value = true
  replyConfig.value = { enabled: false, max_posts: 20, lookback_days: 7, budget_per_round: 20 }
  replyWatches.value = []
  const inlineAd = (source as (Source & { ad_policy?: Partial<AdPolicy> }) | undefined)?.ad_policy
  applyAdPolicy(inlineAd || { mode: 'disabled', threshold: 3, promo_keywords: [], trusted_domains: [], trusted_senders: [] })
  adPreview.value = undefined
}

function applyAdPolicy(policy: Partial<AdPolicy>) {
  adPolicy.value = {
    mode: policy.mode || 'disabled',
    threshold: policy.threshold ?? 3,
    promo_keywords: [...(policy.promo_keywords || [])],
    trusted_domains: [...(policy.trusted_domains || [])],
    trusted_senders: [...(policy.trusted_senders || [])],
  }
  promoKeywordsText.value = adPolicy.value.promo_keywords.join('，')
  trustedDomainsText.value = adPolicy.value.trusted_domains.join('，')
  trustedSendersText.value = adPolicy.value.trusted_senders.join('，')
}

async function loadSourceExtras(source: Source) {
  if (source.peer_type === 'chat') void loadSenders(source.id)
  if (source.peer_type === 'channel') void loadReplies(source.id)
  await run(async () => {
    const policy = await api<Partial<AdPolicy>>('sources/' + source.id + '/ad-policy')
    if (form.value && id.value === source.id) applyAdPolicy(policy)
  })
}

async function loadSenders(sourceId: number) {
  loadingSenders.value = true
  await run(async () => {
    const res = await api<{ items: SenderSummary[]; admins_supported: boolean }>('sources/' + sourceId + '/senders')
    senders.value = res.items || []
    adminsSupported.value = res.admins_supported !== false
  })
  loadingSenders.value = false
}

async function loadReplies(sourceId: number) {
  await run(async () => {
    const res = await api<ReplyConfig>('sources/' + sourceId + '/replies')
    replyConfig.value = {
      enabled: Boolean(res.enabled),
      max_posts: res.max_posts || 20,
      lookback_days: res.lookback_days || 7,
      budget_per_round: res.budget_per_round || 20,
    }
    replyWatches.value = res.watches || []
  })
}

function addTopics(raw: string) {
  if (!form.value) return
  const ids = raw.split(/[,，\s]+/).map(s => Number(s.trim())).filter(n => Number.isInteger(n) && n > 0)
  const merged = [...new Set([...(form.value.scope.topic_ids || []), ...ids])]
  form.value.scope = { ...form.value.scope, topic_ids: merged }
  scopeTopicInput.value = ''
}

function removeTopic(topicId: number) {
  if (!form.value) return
  form.value.scope = { ...form.value.scope, topic_ids: form.value.scope.topic_ids.filter(id => id !== topicId) }
}

async function parseTopicLink() {
  if (!topicLinkInput.value.trim() || parsingTopic.value) return
  parsingTopic.value = true
  await run(async () => {
    const res = await post<{ peer_hint: string; topic_id: number; msg_id: number }>('sources/parse-topic', { link: topicLinkInput.value.trim() })
    addTopics(String(res.topic_id))
    topicLinkInput.value = ''
    notify(`已解析话题 #${res.topic_id}${res.peer_hint ? '（来源 ' + res.peer_hint + '）' : ''}`)
  })
  parsingTopic.value = false
}

function addSenderTo(kind: 'allow_senders' | 'deny_senders', raw: string) {
  if (!form.value) return
  const cleaned = raw.trim()
  if (!cleaned) return
  const list = [...new Set([...(form.value.scope[kind] || []), cleaned])]
  const scope: SourceScope = { ...form.value.scope, [kind]: list }
  if (kind === 'allow_senders') scope.deny_senders = scope.deny_senders.filter(s => !list.includes(s))
  else scope.allow_senders = scope.allow_senders.filter(s => !list.includes(s))
  form.value.scope = scope
}

function removeSenderFrom(kind: 'allow_senders' | 'deny_senders', value: string) {
  if (!form.value) return
  form.value.scope = { ...form.value.scope, [kind]: form.value.scope[kind].filter(s => s !== value) }
}

function senderLabel(senderKey: string) {
  const found = senders.value.find(s => s.sender_key === senderKey || String(s.sender_id) === senderKey)
  return found ? `${found.display_name} (${found.sender_key})` : senderKey
}

async function saveReplies() {
  if (!id.value || replyBusy.value) return
  replyBusy.value = true
  await run(async () => {
    await put('sources/' + id.value + '/replies', {
      enabled: replyConfig.value.enabled,
      max_posts: replyConfig.value.max_posts,
      lookback_days: replyConfig.value.lookback_days,
      budget_per_round: replyConfig.value.budget_per_round,
    })
  }, '评论区同步设置已保存')
  replyBusy.value = false
}

async function scanReplies() {
  if (!id.value || replyBusy.value) return
  replyBusy.value = true
  await run(async () => {
    await put('sources/' + id.value + '/replies', {
      enabled: replyConfig.value.enabled,
      max_posts: replyConfig.value.max_posts,
      lookback_days: replyConfig.value.lookback_days,
      budget_per_round: replyConfig.value.budget_per_round,
    })
    const res = await post<{ job_id?: string; scanned_posts: number; matched_videos: number; supported: boolean; reason?: string }>('sources/' + id.value + '/replies/scan', {})
    if (res.supported === false) throw new Error(res.reason || '当前频道暂不支持评论区扫描')
    notify(res.scanned_posts !== undefined
      ? `评论区扫描完成：检查 ${res.scanned_posts} 篇帖子，发现 ${res.matched_videos} 条候选视频`
      : '评论区扫描任务已提交')
  })
  replyBusy.value = false
}

function collectAdPolicy(): AdPolicy {
  const parseWords = (text: string) => [...new Set(text.split(/[,，\n]/).map(s => s.trim()).filter(Boolean))]
  adPolicy.value.promo_keywords = parseWords(promoKeywordsText.value)
  adPolicy.value.trusted_domains = parseWords(trustedDomainsText.value)
  adPolicy.value.trusted_senders = parseWords(trustedSendersText.value)
  return { ...adPolicy.value }
}

async function saveAdPolicy() {
  if (!id.value || busy.value) return
  busy.value = true
  await run(async () => {
    const saved = await put<AdPolicy>('sources/' + id.value + '/ad-policy', collectAdPolicy())
    applyAdPolicy(saved)
  }, '智能广告过滤策略已保存')
  busy.value = false
}

async function previewAdPolicy() {
  if (!id.value || adPreviewBusy.value) return
  adPreviewBusy.value = true
  await run(async () => {
    adPreview.value = await post('ad-policy/preview', { source_id: id.value, policy: collectAdPolicy(), sample_size: 100 })
  })
  adPreviewBusy.value = false
}
async function change(work: () => Promise<unknown>, message: string) {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    await work()
    await Promise.all([update(), refresh()])
  }, message)
  busy.value = false
}
async function persistCurrentSource(): Promise<number> {
  if (!form.value) return 0
  if (poster.value && poster.value.size > 5 * 1024 * 1024) throw new Error('海报不能超过 5 MB')
  const { minutes, peer_type: _pt, initial_sync_mode, initial_recent, ...settings } = form.value
  const payload: Record<string, unknown> = {
    ...settings,
    poll_interval_sec: minutes * 60,
  }
  if (!id.value) {
    payload.initial_sync_mode = initial_sync_mode
    if (initial_sync_mode === 'recent_n') payload.initial_recent = initial_recent
  }
  const hasScope = settings.scope.topic_ids.length > 0
    || !settings.scope.include_general
    || settings.scope.unknown_topic_policy !== 'allow'
    || settings.scope.allow_senders.length > 0
    || settings.scope.deny_senders.length > 0
    || settings.scope.admins_only
  payload.scope = hasScope ? settings.scope : undefined
  const saved = await api<Source & { initial_scan_id?: number }>(id.value ? 'sources/' + id.value : 'sources', id.value ? 'PUT' : 'POST', payload)
  id.value = saved.id
  if (poster.value) {
    const body = new FormData()
    body.append('file', poster.value)
    try { await post('sources/' + saved.id + '/poster', body) }
    catch (e) { await update(); throw new Error('订阅已保存，海报上传失败。' + (e instanceof Error ? e.message : '请重新选择文件')) }
  }
  return saved.id
}

async function save() {
  if (!form.value || busy.value) return
  const draftPeerType = form.value.peer_type
  await change(async () => {
    const savedId = await persistCurrentSource()
    const extras: string[] = []
    try {
      if (draftPeerType === 'channel') {
        await put('sources/' + savedId + '/replies', {
          enabled: replyConfig.value.enabled,
          max_posts: replyConfig.value.max_posts,
          lookback_days: replyConfig.value.lookback_days,
          budget_per_round: replyConfig.value.budget_per_round,
        })
      }
      if (adPolicy.value.mode !== 'disabled' || draftPeerType !== 'saved') {
        await put('sources/' + savedId + '/ad-policy', collectAdPolicy())
      }
    } catch (e) {
      extras.push(e instanceof Error ? e.message : '附加策略保存失败')
    }
    form.value = undefined
    if (extras.length) throw new Error('订阅已保存，但部分扩展策略未同步：' + extras.join('；'))
  }, '订阅与 #标签 路由已保存')
}

function currentDraftSource() {
  if (!form.value) return undefined
  return {
    title: form.value.title,
    target_dir: form.value.target_dir,
    media_mode: form.value.media_mode,
    naming_template: form.value.naming_template,
    routing: form.value.routing,
  }
}

async function previewSourceReorg() {
  if (!form.value || busy.value) return
  if (!id.value) {
    notify('新建订阅尚未保存且暂无已下载文件，请先保存订阅')
    return
  }
  busy.value = true
  await run(async () => {
    const sid = id.value
    const summary = await post<ReorgSummary>('archive/reorg', {
      dry_run: true,
      source_id: sid,
      draft_source: currentDraftSource(),
    })
    reorgPreview.value = { sourceId: sid, summary }
  })
  busy.value = false
}

async function executeSourceReorg() {
  const target = reorgPreview.value
  if (!target || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<ReorgSummary>('archive/reorg', {
      dry_run: false,
      source_id: target.sourceId,
      plan_hash: target.summary.plan_hash || '',
      apply_draft: true,
      draft_source: currentDraftSource(),
    })
    reorgPreview.value = { sourceId: target.sourceId, summary: res }
    await Promise.all([update(), refresh()])
    notify(`订阅整理完成：移动 ${res.renamed} 项，刷新 ${res.refreshed} 项，跳过 ${res.skipped} 项${res.conflicts ? `，冲突 ${res.conflicts} 项` : ''}`)
  })
  busy.value = false
}

async function remove(s: Source) {
  if (await ask('确定移除「' + s.title + '」的订阅？已归档的视频文件将保留。')) {
    void change(() => api('sources/' + s.id, 'DELETE'), '订阅已移除')
  }
}

const sourceAdvancedTags = computed(() => {
  if (!form.value) return [] as string[]
  const tags: string[] = []
  if (form.value.minutes !== 1) tags.push(`每 ${form.value.minutes} 分钟检查`)
  if (form.value.naming_template && form.value.naming_template !== (defaults.value?.naming_template || '')) {
    tags.push('自定义命名')
  }
  if (poster.value) tags.push('已选新海报')
  const ruleCount = Object.keys(form.value.filter_rules || {}).length
  if (ruleCount > 0) tags.push(`物理过滤 ${ruleCount} 项`)
  return tags
})

function closeReorgOnBackdrop() {
  reorgPreview.value = undefined
}

function getPeerKeys() {
  return list.value.map(s => s.peer_key)
}
async function reload() {
  await run(update)
}

defineExpose({ add, reload, getPeerKeys })
</script>
<template>
  <div class="stack" :class="{ 'page-view': !props.embedded }">
    <div v-if="!props.embedded" class="page-head">
      <div>
        <span class="eyebrow">{{ appEyebrow(currentPlatform) }} · 自动监听与 #标签 分流</span>
        <h2>已订阅对话</h2>
      </div>
      <div class="row head-buttons">
        <button type="button" @click="batchOpen = true"><Library />批量订阅</button>
        <button type="button" class="primary" @click="add"><Plus />添加订阅</button>
      </div>
    </div>

    <section class="panel">
      <div class="toolbar">
        <label class="search">
          <Search />
          <input v-model.trim="search" aria-label="搜索订阅" placeholder="搜索订阅、用户名或 ID">
        </label>
      <button type="button" title="重新加载订阅健康状态" @click="loadHealth"><HeartPulse />健康状态</button>
        <span class="pill push">共 {{ list.length }} 个订阅源</span>
      </div>

    <template v-for="s in filtered" :key="s.id">
    <article class="source-row">
        <span class="badge-icon" :class="s.peer_type === 'saved' ? 'brand' : 'downloading'">
          <Bookmark v-if="s.peer_type === 'saved'" /><Radio v-else />
        </span>
        <div class="grow">
          <div class="row gap-8">
            <strong>{{ s.title }}</strong>
            <span v-if="layouts[s.media_mode]" class="pill">{{ layouts[s.media_mode] }}</span>
            <span v-if="s.routing?.tag_ingest_mode === 'whitelist_only'" class="pill vip">
              <Hash />仅下命中 #标签
            </span>
            <span v-if="s.routing?.rules?.length" class="pill completed">
              {{ s.routing.rules.length }} 条标签路由
            </span>
            <span v-if="s.context_tag?.tags?.length" class="pill downloading">
              遥控标签 #{{ s.context_tag.tags.join(' #') }}
            </span>
            <span v-if="!s.enabled" class="pill failed">已禁用</span>
            <button v-if="sourceHealth(s)" type="button" class="pill health-pill" :aria-label="'检查订阅健康状态：' + s.title" :class="healthClasses[sourceHealth(s)!.state]" :title="sourceHealth(s)?.reason || ''" @click="checkHealth(s)">
              {{ healthLabels[sourceHealth(s)!.state] || sourceHealth(s)!.state }}
            </button>
          </div>
          <small class="path-line">{{ s.peer_key }} · {{ s.target_dir }}</small>
          <small>
            <template v-if="s.poll_interval_sec > 0">每 {{ s.poll_interval_sec / 60 }} 分钟检查 · </template>
            {{ s.last_polled_at ? '上次 ' + when(s.last_polled_at) + (s.enabled && s.auto_watch ? ' · 实际延迟 ' + duration(s.actual_poll_lag_sec) : '') : '等待首次检查' }}
          </small>
        <small v-if="sourceHealth(s) && (sourceHealth(s)!.state !== 'healthy' || sourceHealth(s)!.reason)" class="health-detail" :class="{ danger: sourceHealth(s)!.state === 'dead' }">
          {{ sourceHealth(s)!.reason || '状态正常' }} · 上次正常 {{ when(sourceHealth(s)!.last_ok) }}
        </small>
        </div>
        <div class="actions">
          <button role="switch" :aria-label="s.title + ' 自动监听'" :aria-checked="s.enabled && s.auto_watch" class="switch" :disabled="busy || !s.enabled" @click="change(() => api('sources/' + s.id, 'PUT', { auto_watch: !s.auto_watch }), '监听设置已更新')" />
          <span>监听</span>
          <button :disabled="busy || !s.enabled" @click="change(() => post('sources/' + s.id + '/poll'), '已检查新消息')"><RefreshCw />立即检查</button>
        <button title="检查订阅源健康状态" :disabled="!!checkingHealth[s.id]" @click="checkHealth(s)"><HeartPulse />{{ checkingHealth[s.id] ? '检查中' : '健康检查' }}</button>
        <button title="回查最近消息编辑变更" @click="revisionSource = s"><FileDiff />编辑变更</button>
          <RouterLink :to="{ path: '/sources/scans', query: { source: s.id } }"><History />历史扫描</RouterLink>
          <button @click="edit(s)"><Pencil />编辑</button>
          <button :disabled="busy" class="danger" aria-label="移除订阅" title="移除订阅" @click="remove(s)"><Trash2 /></button>
        </div>
      </article>
    </template>

      <div v-if="!filtered.length" class="empty">
        <Radio />
        <strong>{{ search ? '没有匹配的订阅源' : '还没有订阅源' }}</strong>
        <small>{{ search ? '试试更换订阅名称、用户名或对话 ID 关键词。' : '添加频道、群组或收藏夹，支持按 #标签 白名单自动筛选下载并分类入库。' }}</small>
        <button v-if="!search" class="primary" @click="add"><Plus />添加第一个订阅源</button>
      </div>
    </section>

  <Drawer v-if="picker" title="选择 Telegram 对话" @close="picker = false">
    <div class="toolbar">
      <label class="search"><Search /><input v-model.trim="q" aria-label="搜索对话" placeholder="搜索对话缓存"></label>
      <button :disabled="busy || loading" @click="sync"><RefreshCw />{{ busy ? '更新中…' : '刷新对话' }}</button>
    </div>
    <div class="choices">
      <button v-for="row in rows" :key="row.peer_key" :disabled="list.some(s => s.peer_key === row.peer_key)" @click="edit(row)">
        <Bookmark v-if="row.peer_type === 'saved'" /><Radio v-else />
        <div class="grow">
          <strong>{{ row.title }}</strong>
          <small class="mono">{{ kinds[row.peer_type] }} · {{ row.peer_key }}</small>
        </div>
        <span v-if="list.some(s => s.peer_key === row.peer_key)" class="pill">已订阅</span>
        <ChevronRight v-else />
      </button>
      <div v-if="!rows.length" class="empty">
        <Radio />
        <span>{{ busy || loading ? '正在读取对话…' : '没有匹配的对话，请刷新缓存或更换搜索词。' }}</span>
      </div>
    </div>
    <Pager :page :pages :total @change="load" />
  </Drawer>

  <Drawer v-if="form" :title="id ? '编辑订阅' : '添加订阅'" @close="form = undefined">
    <form id="source-form" class="stack" @submit.prevent="save">
      <div class="inset stack">
        <label><span class="inline">订阅名称 · <code>{{ form.peer_key }}</code></span>
          <input v-model.trim="form.title" required>
        </label>
        <div class="row gap-16">
          <label class="check"><input v-model="form.enabled" type="checkbox">启用订阅</label>
          <label class="check"><input v-model="form.auto_watch" type="checkbox" :disabled="!form.enabled">自动定时监听新消息</label>
        </div>
        <div v-if="!id" class="grid2">
          <label>首次同步起点
            <select v-model="form.initial_sync_mode">
              <option value="from_now">从现在开始（仅同步今后新消息）</option>
              <option value="recent_n">同时补扫最近一批历史消息</option>
            </select>
          </label>
          <label v-if="form.initial_sync_mode === 'recent_n'">补扫最近消息条数
            <input v-model.number="form.initial_recent" type="number" min="1" max="5000" required>
          </label>
        </div>
        <Directory v-model="form.target_dir" />
        <Layout v-model:layout="form.media_mode" v-model:template="form.naming_template" hide-template />
      </div>

      <!-- 订阅级 #标签 智能下载与分类路由 -->
      <RoutingRules
        v-model="form.routing"
        :busy="busy"
        :source-id="id"
        :peer-key="form.peer_key"
        :is-saved="form.peer_type === 'saved'"
        :source-title="form.title"
        :source-target-dir="form.target_dir"
        :source-media-mode="form.media_mode"
        :source-template="form.naming_template"
        :filter-rules="form.filter_rules"
        @reorg="previewSourceReorg"
      />

      <details class="disclosure-inline scope-panel" :open="Boolean(form.scope.topic_ids.length || form.scope.allow_senders.length || form.scope.deny_senders.length || form.scope.admins_only)">
        <summary>
          <span>群组话题与发送人范围</span>
          <span class="summary-meta">
            <span>{{ scopeSummaryText }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="stack tight">
          <template v-if="form.peer_type === 'chat'">
            <strong class="subheading"><MessageSquare />群组话题（Forum Topics）</strong>
            <div class="row tag-input-row">
              <input v-model="scopeTopicInput" placeholder="输入话题根消息 ID，多个用逗号分隔" @keydown.enter.prevent="addTopics(scopeTopicInput)">
              <button type="button" :disabled="!scopeTopicInput.trim()" @click="addTopics(scopeTopicInput)">添加话题</button>
            </div>
            <div class="row tag-input-row">
              <input v-model="topicLinkInput" placeholder="粘贴话题内消息链接，自动解析话题 ID（如 https://t.me/.../123）">
              <button type="button" :disabled="parsingTopic || !topicLinkInput.trim()" @click="parseTopicLink">{{ parsingTopic ? '解析中…' : '解析链接' }}</button>
            </div>
            <div v-if="form.scope.topic_ids.length" class="row topic-chips">
              <span v-for="tid in form.scope.topic_ids" :key="tid" class="pill vip">话题 #{{ tid }}<button type="button" class="chip-x" aria-label="移除话题" @click="removeTopic(tid)"><X /></button></span>
            </div>
            <small v-else class="muted">未指定话题时接收整个群组的所有话题消息。</small>
            <div class="grid2">
              <label class="check include-general"><input v-model="form.scope.include_general" type="checkbox">包含普通话题（General / 未归类消息）</label>
              <label>无法识别话题时
                <select v-model="form.scope.unknown_topic_policy">
                  <option value="allow">允许接收（默认）</option>
                  <option value="skip">跳过该条消息</option>
                </select>
              </label>
            </div>

            <div class="senders-head row split">
              <strong class="subheading"><Users />发送人范围</strong>
              <button type="button" :disabled="loadingSenders || !id" @click="loadSenders(id)"><RefreshCw />{{ loadingSenders ? '加载中…' : id ? '刷新最近发送人' : '保存后可选最近发送人' }}</button>
            </div>
            <label v-if="senders.length">搜索最近活跃发送人
              <input v-model="senderSearch" placeholder="按昵称或发送人 ID 搜索">
            </label>
            <div v-if="senders.length" class="senders-box choices">
              <div v-for="sender in filteredSenders" :key="sender.sender_key" class="sender-item row split">
                <div class="grow min-w-0">
                  <strong class="clip">{{ sender.display_name }}</strong>
                  <small class="mono muted clip">{{ sender.sender_key }} · {{ sender.is_admin ? '管理员 · ' : '' }}发言 {{ sender.message_count }} 次</small>
                </div>
                <div class="row sender-btns">
                  <button type="button" class="pill-btn" :class="{ active: form.scope.allow_senders.includes(sender.sender_key) }" @click="form.scope.allow_senders.includes(sender.sender_key) ? removeSenderFrom('allow_senders', sender.sender_key) : addSenderTo('allow_senders', sender.sender_key)">允许</button>
                  <button type="button" class="pill-btn deny" :class="{ active: form.scope.deny_senders.includes(sender.sender_key) }" @click="form.scope.deny_senders.includes(sender.sender_key) ? removeSenderFrom('deny_senders', sender.sender_key) : addSenderTo('deny_senders', sender.sender_key)">排除</button>
                </div>
              </div>
            </div>
            <div class="grid2">
              <label>白名单发送人（允许列表）
                <div class="stack tight">
                  <div v-if="form.scope.allow_senders.length" class="row sender-tags">
                    <span v-for="key in form.scope.allow_senders" :key="'a-' + key" class="pill completed">{{ senderLabel(key) }}<button type="button" class="chip-x" @click="removeSenderFrom('allow_senders', key)"><X /></button></span>
                  </div>
                  <div class="row">
                    <input v-model="manualAllowSender" placeholder="手工输入 sender_key 或数字 ID" @keydown.enter.prevent="addSenderTo('allow_senders', manualAllowSender); manualAllowSender = ''">
                    <button type="button" :disabled="!manualAllowSender.trim()" @click="addSenderTo('allow_senders', manualAllowSender); manualAllowSender = ''">添加</button>
                  </div>
                </div>
              </label>
              <label>黑名单发送人（排除优先）
                <div class="stack tight">
                  <div v-if="form.scope.deny_senders.length" class="row sender-tags">
                    <span v-for="key in form.scope.deny_senders" :key="'d-' + key" class="pill failed">{{ senderLabel(key) }}<button type="button" class="chip-x" @click="removeSenderFrom('deny_senders', key)"><X /></button></span>
                  </div>
                  <div class="row">
                    <input v-model="manualDenySender" placeholder="手工输入 sender_key 或数字 ID" @keydown.enter.prevent="addSenderTo('deny_senders', manualDenySender); manualDenySender = ''">
                    <button type="button" :disabled="!manualDenySender.trim()" @click="addSenderTo('deny_senders', manualDenySender); manualDenySender = ''">排除</button>
                  </div>
                </div>
              </label>
            </div>
            <label class="check"><input v-model="form.scope.admins_only" type="checkbox" :disabled="!adminsSupported && !id">仅管理员发言</label>
            <div v-if="!adminsSupported" class="notice warn admins-hint">
              <strong>管理员名单暂不可用</strong>
              <small>当前引擎无法可靠获取群管理员名单，自动识别已禁用；请改用上方手工维护的允许列表指定可信管理员。</small>
            </div>
            <small v-else class="muted">匹配顺序：先排除黑名单 → 再校验仅管理员 → 最后匹配允许列表。按实际发言身份判断，不以转发来源推断。</small>
          </template>
          <p v-else class="muted scope-non-chat">话题与群成员发送人筛选仅适用于「群组 / 超级群」类型的订阅源。频道请使用物理过滤与 #标签 规则。</p>
        </div>
      </details>

      <details v-if="form.peer_type === 'channel'" class="disclosure-inline" :open="replyConfig.enabled">
        <summary>
          <span>评论区视频下载</span>
          <span class="summary-meta">
            <span>{{ replyConfig.enabled ? '已开启同步' : '未开启' }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="stack tight">
          <label class="check"><input v-model="replyConfig.enabled" type="checkbox">同步频道评论区中的视频</label>
          <div class="grid2">
            <label>每轮回查最近帖子数<input v-model.number="replyConfig.max_posts" type="number" min="1" max="500"></label>
            <label>回查天数范围（天）<input v-model.number="replyConfig.lookback_days" type="number" min="1" max="365"></label>
            <label>单轮下载预算（条）<input v-model.number="replyConfig.budget_per_round" type="number" min="1" max="500"></label>
          </div>
          <small class="muted">评论视频按真实讨论群与消息号去重，复用父频道的过滤与路由规则；禁评或无权访问的帖子不会影响主频道扫描。</small>
          <div class="row reply-btns">
            <button type="button" :disabled="!id || replyBusy" @click="saveReplies">保存评论区设置</button>
            <button type="button" class="primary" :disabled="!id || replyBusy" @click="scanReplies"><MessageSquare />{{ replyBusy ? '扫描中…' : '立即扫描评论区' }}</button>
          </div>
          <small v-if="!id" class="muted">首次保存订阅后即可立即触发评论区扫描。</small>
          <small v-if="replyWatches.length" class="muted">当前已建立 {{ replyWatches.length }} 个活跃帖子评论游标。</small>
        </div>
      </details>

      <details class="disclosure-inline" :open="adPolicy.mode !== 'disabled'">
        <summary>
          <span>智能广告过滤</span>
          <span class="summary-meta">
            <span>{{ adModeOptions.find(m => m.value === adPolicy.mode)?.label }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="stack tight">
          <div class="ad-modes">
            <label v-for="opt in adModeOptions" :key="opt.value" class="ad-mode-card" :class="{ active: adPolicy.mode === opt.value }">
              <input v-model="adPolicy.mode" type="radio" name="ad-mode" :value="opt.value">
              <span><strong>{{ opt.label }}</strong><small class="muted">{{ opt.hint }}</small></span>
            </label>
          </div>
          <label v-if="adPolicy.mode !== 'disabled'">广告判定分数阈值
            <input v-model.number="adPolicy.threshold" type="number" min="1" max="20" step="1">
            <small class="muted">建议默认 3 分：近期同模板重复推广计 2 分，推广词或外链各计 1 分。评分完全在本地进行，不上传文案。</small>
          </label>
          <label>推广关键词（逗号分隔）<input v-model="promoKeywordsText" placeholder="如 加群，优惠码，推广"></label>
          <div class="grid2">
            <label>信任域名（不计外链分）<input v-model="trustedDomainsText" placeholder="如 example.com, github.com"></label>
            <label>信任发送人（sender_key）<input v-model="trustedSendersText" placeholder="留空不指定"></label>
          </div>
          <div v-if="adPreview" class="notice" :class="adPreview.flagged ? 'warn' : 'ok'">
            <strong>近期样本试跑：检查 {{ adPreview.scanned }} 条，疑似命中 {{ adPreview.flagged }} 条</strong>
            <ul v-if="adPreview.items?.length" class="ad-preview-list">
              <li v-for="(entry, index) in adPreview.items.slice(0, 8)" :key="index">
                <span>{{ String(entry.caption || entry.text || entry.file_name || ('消息 #' + (entry.msg_id || '-'))).slice(0, 80) }}</span>
                <small v-if="entry.score !== undefined || entry.reason" class="muted"> · 分数 {{ String(entry.score ?? '-') }} {{ entry.reason ? '· ' + String(entry.reason) : '' }}</small>
              </li>
            </ul>
          </div>
          <div class="row reply-btns">
            <button type="button" :disabled="!id || adPreviewBusy" @click="previewAdPolicy"><ShieldAlert />{{ adPreviewBusy ? '试跑中…' : '试跑近期样本' }}</button>
            <button type="button" class="primary" :disabled="!id || busy" @click="saveAdPolicy">保存广告策略</button>
          </div>
          <small v-if="!id" class="muted">广告策略在保存订阅时一并生效，保存后可随时试跑近期样本。</small>
        </div>
      </details>

      <details class="disclosure-inline">
        <summary>
          <span>高级选项（检查间隔 / 命名模板 / 频道海报 / 物理过滤）</span>
          <span class="summary-meta">
            <span>{{ sourceAdvancedTags.length ? sourceAdvancedTags.join(' · ') : '默认配置' }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="stack">
          <div class="grid2">
            <label>检查间隔（分钟）
              <input v-model.number="form.minutes" type="number" required min="1" max="60">
            </label>
            <label>自定义频道海报（JPEG/PNG，≤ 5 MB）
              <input type="file" accept="image/png,image/jpeg" @change="poster = ($event.target as HTMLInputElement).files?.[0]">
            </label>
          </div>
          <label>自定义文件名模板
            <input v-model.trim="form.naming_template" placeholder="留空继承全局默认命名">
            <small>可用变量 <code>{channel}</code> <code>{category}</code> <code>{year}</code> <code>{month}</code> <code>{date}</code> <code>{msg_id}</code> <code>{tag}</code> <code>{title}</code> <code>{filename}</code> <code>{part}</code> <code>{ext}</code>。</small>
          </label>
          <div class="stack tight">
            <strong>覆盖全局物理过滤规则（体积 / 时长 / 分辨率）</strong>
            <Rules v-model="form.filter_rules" override />
          </div>
        </div>
      </details>
    </form>
    <template #footer>
      <button type="button" :disabled="busy" @click="form = undefined">取消</button>
      <button class="primary" form="source-form" :disabled="busy">{{ busy ? '正在保存…' : '保存订阅' }}</button>
    </template>
  </Drawer>

  <ReorgDialog
    :summary="reorgPreview?.summary"
    title="存量视频分类整理"
    :busy="busy"
    :has-draft="true"
    @confirm="executeSourceReorg"
    @close="closeReorgOnBackdrop"
  />
  <MessageRevisionsDrawer
    v-if="revisionSource"
    :source-id="revisionSource.id"
    :source-title="revisionSource.title"
    @close="revisionSource = undefined"
  />
  <SourceBatchImportDrawer
    v-if="batchOpen"
    :existing-peer-keys="getPeerKeys()"
    @close="batchOpen = false"
    @committed="update().catch(() => undefined)"
  />
  </div>
</template>

<style scoped>
.head-buttons { flex-wrap: wrap; gap: 8px; }
.health-pill { cursor: pointer; }
.health-detail { font-size: 12px; color: var(--amber); }
.subheading { display: inline-flex; align-items: center; gap: 6px; font-size: 13px; }
.subheading svg { width: 15px; height: 15px; color: var(--solid); }
.tag-input-row { flex-wrap: nowrap; gap: 8px; }
.tag-input-row button { flex: none; }
.topic-chips, .sender-tags { flex-wrap: wrap; gap: 6px; }
.chip-x { display: inline-flex; align-items: center; padding: 0; margin-left: 4px; border: 0; background: transparent; min-height: 0; }
.chip-x svg { width: 12px; height: 12px; }
.include-general { align-items: flex-start; padding-top: 20px; }
.senders-head { flex-wrap: wrap; margin-top: 6px; }
.senders-box { max-height: 220px; overflow-y: auto; display: block; }
.sender-item { padding: 7px 10px; border-bottom: 0.5px solid var(--edge); gap: 8px; }
.sender-btns { gap: 4px; flex: none; }
.pill-btn { min-height: 26px; padding: 2px 9px; font-size: 12px; border-radius: 999px; }
.pill-btn.active { background: var(--pale); border-color: var(--solid); color: var(--blue); }
.pill-btn.deny.active { background: var(--rose); border-color: var(--red); color: var(--red); }
.admins-hint { display: grid; gap: 4px; }
.scope-non-chat { margin: 0; font-size: 12.5px; }
.reply-btns { flex-wrap: wrap; gap: 8px; }
.ad-modes { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
.ad-mode-card { display: flex; align-items: flex-start; gap: 8px; padding: 9px 10px; border: 1px solid var(--edge); border-radius: var(--radius-sm); background: var(--panel); cursor: pointer; font-weight: 400; }
.ad-mode-card.active { border-color: var(--solid); background: color-mix(in srgb, var(--pale) 50%, var(--panel)); }
.ad-mode-card input { margin-top: 3px; flex: none; }
.ad-mode-card span { display: grid; gap: 2px; font-size: 13px; }
.ad-preview-list { margin: 6px 0 0; padding-left: 16px; font-size: 12px; display: grid; gap: 4px; }
@media (max-width: 560px) {
  .ad-modes { grid-template-columns: 1fr; }
  .tag-input-row { flex-wrap: wrap; }
}
</style>
