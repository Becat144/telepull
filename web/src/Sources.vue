<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, ref, watch } from 'vue'
import { Bookmark, ChevronRight, FolderSync, Hash, History, Pencil, Plus, Radio, RefreshCw, Search, Trash2 } from 'lucide-vue-next'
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
}>()
const id = ref(0)
const poster = ref<File>()
const busy = ref(false)
const defaults = ref<Settings>()
const reorgPreview = ref<{ sourceId: number; summary: ReorgSummary }>()
const reorgModal = ref<HTMLDialogElement>()

async function update() {
  list.value = (await api<Page<Source>>('sources')).items || []
}
onMounted(() => run(async () => {
  await update()
  defaults.value = await api<Settings>('settings')
}))
onPush(({ type }) => { if (type === 'poll_event') void run(update) })
repeat(() => { if (!document.hidden && !busy.value) void run(update) }, 15000)

let timer: number
watch(q, () => {
  clearTimeout(timer)
  timer = window.setTimeout(() => load(1), 300)
})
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
  const { minutes, peer_type: _pt, ...settings } = form.value
  const saved = await api<Source>(id.value ? 'sources/' + id.value : 'sources', id.value ? 'PUT' : 'POST', {
    ...settings,
    poll_interval_sec: minutes * 60,
  })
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

async function previewSourceReorg() {
  if (!form.value || busy.value) return
  busy.value = true
  await run(async () => {
    const sid = await persistCurrentSource()
    await update()
    const summary = await post<ReorgSummary>('archive/reorg', { dry_run: true, source_id: sid })
    reorgPreview.value = { sourceId: sid, summary }
    reorgModal.value?.showModal()
  })
  busy.value = false
}

async function executeSourceReorg() {
  const target = reorgPreview.value
  reorgModal.value?.close()
  if (!target || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<ReorgSummary>('archive/reorg', { dry_run: false, source_id: target.sourceId })
    await refresh()
    notify(`订阅整理完成：移动 ${res.renamed} 项，刷新 NFO ${res.refreshed} 项，跳过 ${res.skipped} 项`)
  })
  busy.value = false
}

async function remove(s: Source) {
  if (await ask('确定移除「' + s.title + '」的订阅？已归档的视频文件将保留。')) {
    void change(() => api('sources/' + s.id, 'DELETE'), '订阅已移除')
  }
}
</script>
<template>
  <div class="stack">
    <div class="page-head">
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
          <div class="row" style="gap:8px;flex-wrap:wrap">
            <strong>{{ s.title }}</strong>
            <span class="pill">{{ layouts[s.media_mode] }}</span>
            <span v-if="s.routing?.tag_ingest_mode === 'whitelist_only'" class="pill vip">
              <Hash style="width:12px;height:12px" />仅下命中 #标签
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
          <RouterLink :to="{ path: '/scans', query: { source: s.id } }"><History />历史扫描</RouterLink>
          <button @click="edit(s)"><Pencil />编辑与标签</button>
          <button :disabled="busy" class="danger" aria-label="移除订阅" title="移除订阅" @click="remove(s)"><Trash2 /></button>
        </div>
      </article>

      <div v-if="!filtered.length" class="empty">
        <Radio />
        <span>{{ search ? '没有匹配的订阅源' : '添加频道、群组或收藏夹，支持按 #标签 白名单自动筛选下载并分类入库。' }}</span>
        <button v-if="!search" class="primary" @click="add"><Plus />添加第一个订阅源</button>
      </div>
    </section>
  </div>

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
      <div v-if="!rows.length" class="empty">{{ busy || loading ? '正在读取对话…' : '没有匹配的对话，请刷新缓存或更换搜索词。' }}</div>
    </div>
    <Pager :page :pages :total @change="load" />
  </Drawer>

  <Drawer v-if="form" :title="id ? '编辑订阅与 #标签 路由' : '添加订阅与 #标签 路由'" @close="form = undefined">
    <form id="source-form" class="stack" @submit.prevent="save">
      <label>订阅名称 · <code style="display:inline">{{ form.peer_key }}</code>
        <input v-model.trim="form.title" required>
      </label>
      <div class="row" style="gap:16px">
        <label class="check"><input v-model="form.enabled" type="checkbox">启用订阅</label>
        <label class="check"><input v-model="form.auto_watch" type="checkbox" :disabled="!form.enabled">自动定时监听新消息</label>
      </div>
      <label>检查间隔（分钟）<input v-model.number="form.minutes" type="number" required min="1" max="60"></label>
      <Directory v-model="form.target_dir" />
      <Layout v-model:layout="form.media_mode" v-model:template="form.naming_template" />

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

      <label>自定义频道海报 · JPEG / PNG，最多 5 MB
        <input type="file" accept="image/png,image/jpeg" @change="poster = ($event.target as HTMLInputElement).files?.[0]">
      </label>
      <details>
        <summary>覆盖全局物理过滤规则（体积 / 时长 / 分辨率） · {{ Object.keys(form.filter_rules).length }} 项</summary>
        <Rules v-model="form.filter_rules" override />
      </details>
    </form>
    <template #footer>
      <button type="button" :disabled="busy" @click="form = undefined">取消</button>
      <button class="primary" form="source-form" :disabled="busy">{{ busy ? '正在保存…' : '保存订阅' }}</button>
    </template>
  </Drawer>

  <dialog ref="reorgModal" class="two-factor" aria-label="确认整理存量文件" @cancel.prevent="reorgModal?.close()">
    <div v-if="reorgPreview" class="stack">
      <h2 class="heading-with-icon"><FolderSync />存量视频分类整理预览</h2>
      <p>
        预计移动重命名 <strong>{{ reorgPreview.summary.renamed }}</strong> 个已归档视频，跳过 {{ reorgPreview.summary.skipped }} 项（不会重新下载消耗流量）。
      </p>
      <div v-if="reorgPreview.summary.notes?.length" class="inset stack tight" style="max-height:200px;overflow:auto">
        <code v-for="(line, idx) in reorgPreview.summary.notes" :key="idx" class="path-line">{{ line }}</code>
      </div>
      <div class="row end">
        <button type="button" @click="reorgModal?.close()">关闭</button>
        <button class="primary" type="button" :disabled="busy" @click="executeSourceReorg">确认执行整理</button>
      </div>
    </div>
  </dialog>
</template>
