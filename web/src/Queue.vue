<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, ref, watch } from 'vue'
import { ArrowUpToLine, CloudDownload, Film, Pause, Play, RefreshCw, RotateCcw, Trash2, X } from 'lucide-vue-next'
import { bytes, dashboard, duration, live, notify, onPush, percent, post, query, refresh, repeat, run, usePage, when } from './api'
import { reasons, statuses, type Task } from './models'
import Pager from './Pager.vue'

const filter = ref(new URLSearchParams(location.search).get('status') || '')
const filters = ['', 'pending', 'downloading', 'moving', 'paused', 'failed', 'completed', 'cancelled']
const source = ref('')
const { rows, page, pages, total, load, loading } = usePage<Task>(() => 'tasks' + query({ status: filter.value, source_id: source.value }))
const tasks = computed(() => rows.value.map(row => ({ ...row, ...live.value.get(row.id) })))
const selected = ref<number[]>([])
const busy = ref(false)
const all = computed(() => !!rows.value.length && selected.value.length === rows.value.length)

function statusCount(s: string) {
  const counts = dashboard.value?.counts
  if (!counts) return 0
  if (!s) return Object.values(counts).reduce((sum, n) => sum + (Number(n) || 0), 0)
  return counts[s] || 0
}
function toggle() {
  selected.value = all.value ? [] : rows.value.map(t => t.id)
}
watch(rows, list => { selected.value = selected.value.filter(id => list.some(row => row.id === id)) })
watch([source, filter], () => { selected.value = []; void load(1) })
onMounted(() => load())
onPush(({ type }) => { if (type === 'task_status' && !loading.value) void load() })
repeat(() => { if (!loading.value && !busy.value && !document.hidden) void load() }, 4500)

const actions = [
  { name: 'pause', title: '软暂停', icon: Pause, states: ['pending', 'downloading'] },
  { name: 'immediate', title: '立即暂停', icon: Pause, states: ['downloading', 'pausing'] },
  { name: 'resume', title: '恢复', icon: Play, states: ['paused', 'pausing'] },
  { name: 'retry', title: '重试', icon: RotateCcw, states: ['failed'] },
  { name: 'priority', title: '置顶', icon: ArrowUpToLine, states: ['pending'] },
  { name: 'regenerate-media', title: '重生成媒体', icon: Film, states: ['completed'] },
  { name: 'cancel', title: '取消', icon: X, states: ['pending', 'downloading', 'paused', 'pausing'] },
  { name: 'clear_completed', title: '清理记录', icon: Trash2, states: ['completed'] },
]
const actionState = (t: Task) => t.status === 'downloading' && t.pause_reason === 'user' ? 'pausing' : t.status
const eligible = (states: string[]) => tasks.value.filter(t => selected.value.includes(t.id) && states.includes(actionState(t))).map(t => t.id)

async function act(name: string, ids: number[], single = false) {
  if (busy.value) return
  const confirmations: Record<string, string> = {
    immediate: '立即暂停会中断当前下载批次，其他任务也可能重新排队。确定继续？',
    cancel: '确定取消这 ' + ids.length + ' 个任务？',
    clear_completed: ids.length ? '清理选中的 ' + ids.length + ' 条已完成记录？' : '清理所有订阅源的已完成记录？此操作不限于当前筛选结果。',
  }
  if (confirmations[name] && !await ask(confirmations[name])) return
  busy.value = true
  const immediate = name === 'immediate'
  const action = immediate ? 'pause' : name
  await run(async () => {
    if ((single && name !== 'clear_completed') || ['priority', 'regenerate-media'].includes(name)) {
      const results = []
      for (const id of ids) {
        const ok = await run(() => post('tasks/' + id + '/' + action, action === 'pause' ? { immediate } : {}))
        if (!ok) results.push(id)
      }
      if (!results.length) notify('已处理 ' + ids.length + ' 个任务')
    } else {
      const result = await post<{ affected: number; errors: Record<string, string> }>('tasks/batch', { ids, action, immediate })
      const errors = Object.entries(result.errors || {})
      notify('已处理 ' + result.affected + ' 个任务' + (errors.length ? '，失败 ' + errors.length + ' 个 · ' + errors[0].join(' ') : ''), !!errors.length)
    }
    selected.value = []
    await Promise.all([load(), refresh()])
  })
  busy.value = false
}
</script>
<template>
  <div class="stack">
    <div class="page-head">
      <div>
        <span class="eyebrow">飞牛应用 · 任务调度</span>
        <h2>任务列表</h2>
      </div>
      <div class="row">
        <button :disabled="loading" @click="load()"><RefreshCw />刷新队列</button>
        <button class="btn-danger" :disabled="busy" @click="act('clear_completed', [])"><Trash2 />清理所有已完成</button>
      </div>
    </div>

    <section class="panel">
      <div class="toolbar">
        <nav class="tabs queue-tabs" aria-label="按任务状态筛选">
          <button v-for="s in filters" :key="s" :class="{ chosen: filter === s }" :aria-pressed="filter === s" @click="filter = s">
            <span>{{ s ? statuses[s] : '全部' }}</span>
            <span v-if="statusCount(s)" class="tab-count">{{ statusCount(s) }}</span>
          </button>
        </nav>
        <select v-model="filter" class="queue-select" aria-label="任务状态">
          <option v-for="s in filters" :key="s" :value="s">{{ s ? statuses[s] : '所有状态' }}</option>
        </select>
        <select v-model="source" class="push" aria-label="订阅源">
          <option value="">全部订阅源</option>
          <option v-for="s in dashboard?.sources" :key="s.id" :value="s.id">{{ s.title }}</option>
        </select>
      </div>

      <div class="row selection" :class="{ active: selected.length > 0 }">
        <label class="check">
          <input type="checkbox" :checked="all" :indeterminate="!!selected.length && !all" :disabled="!rows.length" @change="toggle">
          {{ selected.length ? '已选 ' + selected.length + ' 项' : '本页全选' }}
        </label>
        <template v-if="selected.length">
          <button v-for="a in actions.filter(a => eligible(a.states).length)" :key="a.name" :disabled="busy" @click="act(a.name, eligible(a.states))">
            <component :is="a.icon" />{{ a.title }} ({{ eligible(a.states).length }})
          </button>
        </template>
        <small v-else>软暂停允许当前文件完成；立即暂停会中断同批下载。</small>
      </div>

      <article v-for="t in tasks" :key="t.id" class="task">
        <input v-model="selected" type="checkbox" :aria-label="'选择任务 ' + t.id" :value="t.id">
        <div class="grow">
          <div class="row split">
            <strong class="grow">{{ t.file_name || t.caption || '视频 #' + t.msg_id }}</strong>
            <span class="pill" :class="t.status">{{ actionState(t) === 'pausing' ? '已请求软暂停' : statuses[t.status] || t.status }}</span>
          </div>
          <small>#{{ t.id }} · {{ dashboard?.sources?.find(s => s.id === t.source_id)?.title || t.peer_key }} · {{ when(t.created_at) }}</small>
          <progress v-if="['downloading', 'moving', 'paused'].includes(t.status)" :value="percent(t.downloaded_bytes, t.file_size)" max="100" />
          <div class="row split" style="margin-top:4px">
            <small>
              {{ t.status === 'completed' ? bytes(t.file_size) : bytes(t.downloaded_bytes) + ' / ' + bytes(t.file_size) + ' · ' + percent(t.downloaded_bytes, t.file_size) + '%' }}
              <template v-if="t.status === 'downloading'"> · {{ bytes(t.speed_bps) }}/s · {{ t.eta_sec && t.eta_sec > 0 ? '剩余 ' + duration(t.eta_sec) : '正在估算剩余时间' }}</template>
              <template v-if="t.status === 'completed'"> · {{ t.nfo_generated ? '已生成 NFO' : '无 NFO' }} · {{ t.poster_generated ? '已生成封面' : '无封面' }}</template>
            </small>
            <div class="actions">
              <button v-for="a in actions.filter(a => a.states.includes(actionState(t)))" :key="a.name" :disabled="busy" @click="act(a.name, [t.id], true)">
                <component :is="a.icon" />{{ a.title }}
              </button>
            </div>
          </div>
          <small v-if="t.final_path" class="path-line">{{ t.final_path }}</small>
          <div v-if="t.status === 'paused'" style="margin-top:6px">
            <span class="pill" :class="t.pause_reason === 'user' ? 'paused' : 'failed'">{{ reasons[t.pause_reason] || t.pause_reason || '暂停原因未知' }}</span>
          </div>
          <details v-if="t.error_code || t.error_msg" class="danger" style="margin-top:8px">
            <summary>失败原因 · 已重试 {{ t.retry_count }} 次</summary>
            <p class="mono">{{ t.error_code }} {{ t.error_msg }}</p>
          </details>
        </div>
      </article>

      <div v-if="!tasks.length" class="empty">
        <CloudDownload />
        <span>{{ loading ? '正在读取队列…' : '没有符合当前条件的任务' }}</span>
        <RouterLink class="button primary" to="/scans">扫描历史消息</RouterLink>
      </div>
      <Pager :page :pages :total @change="load" />
    </section>
  </div>
</template>
<style scoped>
.queue-select { display: none }
@media (max-width: 1080px) {
  .queue-tabs { display: none }
  .queue-select { display: block }
}
</style>
