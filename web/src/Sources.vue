<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, ref, watch } from 'vue'
import { Bookmark, ChevronRight, History, Pencil, Plus, Radio, RefreshCw, Search, Trash2 } from 'lucide-vue-next'
import { api, duration, notify, onPush, post, query, refresh, repeat, run, usePage, when } from './api'
import { layouts, type Dialog, type Page, type Rule, type Settings, type Source } from './models'
import Drawer from './Drawer.vue'
import Pager from './Pager.vue'
import Directory from './Directory.vue'
import Layout from './Layout.vue'
import Rules from './Rules.vue'

const list = ref<Source[]>([])
const search = ref('')
const filtered = computed(() => list.value.filter(s => [s.title, s.peer_key, s.username].join(' ').toLowerCase().includes(search.value.toLowerCase())))
const picker = ref(false)
const q = ref('')
const { rows, page, pages, total, load, loading } = usePage<Dialog>(() => 'telegram/dialogs' + query({ q: q.value }), 20)
const kinds: Record<string, string> = { saved: '收藏夹', channel: '频道', chat: '群组', user: '用户' }
const form = ref<{
  peer_key: string; title: string; enabled: boolean; auto_watch: boolean; target_dir: string
  media_mode: string; naming_template: string; filter_rules: Partial<Rule>; minutes: number
}>()
const id = ref(0)
const poster = ref<File>()
const busy = ref(false)
const defaults = ref<Settings>()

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
  form.value = {
    peer_key: item.peer_key, title: item.title, enabled: source?.enabled ?? true, auto_watch: source?.auto_watch ?? true,
    target_dir: source?.target_dir ?? defaults.value?.default_target ?? '',
    media_mode: source?.media_mode || defaults.value?.media_mode || 'tvshow',
    naming_template: source?.naming_template ?? defaults.value?.naming_template ?? '',
    filter_rules: { ...source?.filter_rules }, minutes: (source?.poll_interval_sec || 60) / 60,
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
async function save() {
  if (!form.value || busy.value) return
  if (poster.value && poster.value.size > 5 * 1024 * 1024) return notify('海报不能超过 5 MB', true)
  const { minutes, ...settings } = form.value
  await change(async () => {
    const saved = await api<Source>(id.value ? 'sources/' + id.value : 'sources', id.value ? 'PUT' : 'POST', { ...settings, poll_interval_sec: minutes * 60 })
    id.value = saved.id
    if (poster.value) {
      const body = new FormData()
      body.append('file', poster.value)
      try { await post('sources/' + saved.id + '/poster', body) }
      catch (e) { await update(); throw new Error('订阅已保存，海报上传失败。' + (e instanceof Error ? e.message : '请重新选择文件')) }
    }
    form.value = undefined
  }, '订阅已保存')
}
async function remove(s: Source) {
  if (await ask('确定移除「' + s.title + '」的订阅？')) void change(() => api('sources/' + s.id, 'DELETE'), '订阅已移除')
}
</script>
<template>
  <div class="stack">
    <div class="page-head">
      <div>
        <span class="eyebrow">飞牛应用 · 自动监听</span>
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
          <div class="row" style="gap:8px">
            <strong>{{ s.title }}</strong>
            <span class="pill">{{ layouts[s.media_mode] }}</span>
            <span v-if="!s.enabled" class="pill failed">已禁用</span>
          </div>
          <small class="path-line">{{ s.peer_key }} · {{ s.target_dir }}</small>
          <small>每 {{ s.poll_interval_sec / 60 }} 分钟检查 · {{ s.last_polled_at ? '上次 ' + when(s.last_polled_at) + (s.enabled && s.auto_watch ? ' · 实际延迟 ' + duration(s.actual_poll_lag_sec) : '') : '等待首次检查' }}</small>
        </div>
        <div class="actions">
          <button role="switch" :aria-label="s.title + ' 自动监听'" :aria-checked="s.enabled && s.auto_watch" class="switch" :disabled="busy || !s.enabled" @click="change(() => api('sources/' + s.id, 'PUT', { auto_watch: !s.auto_watch }), '监听设置已更新')" />
          <span>监听</span>
          <button :disabled="busy || !s.enabled" @click="change(() => post('sources/' + s.id + '/poll'), '已检查新消息')"><RefreshCw />立即检查</button>
          <RouterLink :to="{ path: '/scans', query: { source: s.id } }"><History />历史扫描</RouterLink>
          <button @click="edit(s)"><Pencil />编辑</button>
          <button :disabled="busy" class="danger" aria-label="移除订阅" title="移除订阅" @click="remove(s)"><Trash2 /></button>
        </div>
      </article>

      <div v-if="!filtered.length" class="empty">
        <Radio />
        <span>{{ search ? '没有匹配的订阅源' : '添加频道、群组或收藏夹，自动监听并归档新视频。' }}</span>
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

  <Drawer v-if="form" :title="id ? '编辑订阅' : '添加订阅'" @close="form = undefined">
    <form id="source-form" class="stack" @submit.prevent="save">
      <label>订阅名称 · <code style="display:inline">{{ form.peer_key }}</code>
        <input v-model.trim="form.title" required>
      </label>
      <div class="row">
        <label class="check"><input v-model="form.enabled" type="checkbox">启用订阅</label>
        <label class="check"><input v-model="form.auto_watch" type="checkbox" :disabled="!form.enabled">自动监听</label>
      </div>
      <label>检查间隔（分钟）<input v-model.number="form.minutes" type="number" required min="1" max="60"></label>
      <Directory v-model="form.target_dir" />
      <Layout v-model:layout="form.media_mode" v-model:template="form.naming_template" />
      <label>频道海报 · JPEG / PNG，最多 5 MB
        <input type="file" accept="image/png,image/jpeg" @change="poster = ($event.target as HTMLInputElement).files?.[0]">
      </label>
      <details>
        <summary>覆盖全局过滤规则 · {{ Object.keys(form.filter_rules).length }} 项</summary>
        <Rules v-model="form.filter_rules" override />
      </details>
    </form>
    <template #footer>
      <button :disabled="busy" @click="form = undefined">取消</button>
      <button class="primary" form="source-form" :disabled="busy">{{ busy ? '正在保存…' : '保存订阅' }}</button>
    </template>
  </Drawer>
</template>
