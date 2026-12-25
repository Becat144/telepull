<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { Bookmark, ChevronDown, ChevronRight, Hash, History, Pencil, Plus, Radio, RefreshCw, Search, Trash2 } from 'lucide-vue-next'
import { api, duration, notify, onPush, post, query, refresh, repeat, run, usePage, when } from './api'
import {
  defaultRoutingConfig, layouts,
  type Dialog, type Page, type ReorgSummary, type RoutingConfig, type Rule, type Settings, type Source,
} from './models'
import Drawer from './Drawer.vue'
import Pager from './Pager.vue'
import Directory from './Directory.vue'
import Layout from './Layout.vue'
import Rules from './Rules.vue'
import RoutingRules from './RoutingRules.vue'
import ReorgDialog from './ReorgDialog.vue'

const props = defineProps<{ embedded?: boolean }>()

const list = ref<Source[]>([])
const search = ref('')
const filtered = computed(() => list.value.filter(s => [s.title, s.peer_key, s.username].join(' ').toLowerCase().includes(search.value.toLowerCase())))
const picker = ref(false)
const q = ref('')
const { rows, page, pages, total, load, loading } = usePage<Dialog>(() => 'telegram/dialogs' + query({ q: q.value }), 20)
const kinds: Record<string, string> = { saved: '收藏夹', channel: '频道', chat: '群组', user: '用户' }
const form = ref<{
  peer_key: string; peer_type: string; title: string; enabled: boolean; auto_watch: boolean; target_dir: string
  media_mode: string; naming_template: string; filter_rules: Partial<Rule>; routing: RoutingConfig; minutes: number
  initial_sync_mode: 'from_now' | 'recent_n'; initial_recent: number
}>()
const id = ref(0)
const poster = ref<File>()
const busy = ref(false)
const defaults = ref<Settings>()
const reorgPreview = ref<{ sourceId: number; summary: ReorgSummary }>()

async function update() {
  list.value = (await api<Page<Source>>('sources')).items || []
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
function edit(item: Dialog | Source) {
  const source = 'id' in item ? item : undefined
  id.value = source?.id || 0
  poster.value = undefined
  const baseRouting = source?.routing ? structuredClone(source.routing) : defaultRoutingConfig(false)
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
  }
  picker.value = false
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
  await change(async () => {
    await persistCurrentSource()
    form.value = undefined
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

defineExpose({ add })
</script>
<template>
  <div class="stack" :class="{ 'page-view': !props.embedded }">
    <div v-if="!props.embedded" class="page-head">
      <div>
        <span class="eyebrow">飞牛应用 · 自动监听与 #标签 分流</span>
        <h2>已订阅对话</h2>
      </div>
      <button class="primary" @click="add"><Plus />添加订阅</button>
    </div>

    <section class="panel">
      <div class="toolbar">
        <label class="search">
          <Search />
          <input v-model.trim="search" aria-label="搜索订阅" placeholder="搜索订阅名称、用户名或对话 ID">
        </label>
        <span class="pill push">共 {{ list.length }} 个订阅源</span>
      </div>

      <article v-for="s in filtered" :key="s.id" class="source-row">
        <span class="badge-icon" :class="s.peer_type === 'saved' ? 'brand' : 'downloading'">
          <Bookmark v-if="s.peer_type === 'saved'" /><Radio v-else />
        </span>
        <div class="grow">
          <div class="row gap-8">
            <strong>{{ s.title }}</strong>
            <span class="pill">{{ layouts[s.media_mode] }}</span>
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
          </div>
          <small class="path-line">{{ s.peer_key }} · {{ s.target_dir }}</small>
          <small>
            每 {{ s.poll_interval_sec / 60 }} 分钟检查 ·
            {{ s.last_polled_at ? '上次 ' + when(s.last_polled_at) + (s.enabled && s.auto_watch ? ' · 实际延迟 ' + duration(s.actual_poll_lag_sec) : '') : '等待首次检查' }}
          </small>
        </div>
        <div class="actions">
          <button role="switch" :aria-label="s.title + ' 自动监听'" :aria-checked="s.enabled && s.auto_watch" class="switch" :disabled="busy || !s.enabled" @click="change(() => api('sources/' + s.id, 'PUT', { auto_watch: !s.auto_watch }), '监听设置已更新')" />
          <span>监听</span>
          <button :disabled="busy || !s.enabled" @click="change(() => post('sources/' + s.id + '/poll'), '已检查新消息')"><RefreshCw />立即检查</button>
          <RouterLink :to="{ path: '/sources/scans', query: { source: s.id } }"><History />历史扫描</RouterLink>
          <button @click="edit(s)"><Pencil />编辑</button>
          <button :disabled="busy" class="danger" aria-label="移除订阅" title="移除订阅" @click="remove(s)"><Trash2 /></button>
        </div>
      </article>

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
  </div>
</template>
