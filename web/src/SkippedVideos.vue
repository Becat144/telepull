<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { Eraser, RotateCcw, Search, SkipForward, Unlock } from 'lucide-vue-next'
import { api, bytes, dashboard, del, duration, notify, post, query, run, when } from './api'
import { reasons, type SkipEventView } from './models'
import Pager from './Pager.vue'
import { ask } from './confirm'

const items = ref<SkipEventView[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = 20
const loading = ref(false)
const busyId = ref(0)
const clearing = ref(false)

const sourceId = ref(0)
const reason = ref('')
const q = ref('')
const appliedQ = ref('')
let searchTimer: number | undefined
let seq = 0

const sources = computed(() => dashboard.value?.sources || [])
const pages = computed(() => Math.max(1, Math.ceil(total.value / pageSize)))

const reasonOptions = computed(() => {
  const map: Record<string, string> = {}
  for (const [key, label] of Object.entries(reasons)) {
    if (!['user', 'disk_low', 'storage_unavailable', 'account_mismatch', 'auth_expired', 'network_error', 'quota_exceeded', 'schedule_paused'].includes(key)) {
      map[key] = label
    }
  }
  return map
})

async function load(targetPage = page.value) {
  const current = ++seq
  loading.value = true
  await run(async () => {
    const res = await api<{ items: SkipEventView[]; total: number }>('skips' + query({
      source_id: sourceId.value,
      reason: reason.value,
      q: appliedQ.value,
      page: targetPage,
      page_size: pageSize,
    }))
    if (current !== seq) return
    items.value = res.items || []
    total.value = res.total || 0
    page.value = targetPage > pages.value ? pages.value : targetPage
  })
  if (current === seq) loading.value = false
}

onMounted(() => { void load(1) })
watch([sourceId, reason], () => { void load(1) })
watch(q, () => {
  window.clearTimeout(searchTimer)
  searchTimer = window.setTimeout(() => {
    appliedQ.value = q.value.trim()
    void load(1)
  }, 350)
})

async function retry(item: SkipEventView, relax: boolean) {
  if (busyId.value) return
  busyId.value = item.id
  await run(async () => {
    const res = await post<{ ok: boolean; task_id: number }>('skips/' + item.id + '/retry', relax ? { relax_reasons: [item.reason] } : {})
    notify(relax
      ? `已仅本次放宽「${reasons[item.reason] || item.reason}」并创建任务 #${res.task_id}（原规则保持不变）`
      : `已按当前规则重新评估并入队，任务 #${res.task_id}`)
    await load()
  })
  busyId.value = 0
}

async function clearAll() {
  if (clearing.value || !await ask('确定清空已跳过记录？此操作只清除历史跳过日志，不影响已下载文件或后续重新扫描。')) return
  clearing.value = true
  await run(async () => {
    const res = await del<{ deleted: number }>('skips')
    notify(`已清空跳过记录（${res.deleted ?? 0} 条）`)
    await load(1)
  })
  clearing.value = false
}

function detailsEntries(item: SkipEventView) {
  if (!item.details || typeof item.details !== 'object') return []
  return Object.entries(item.details).slice(0, 4)
}

function fieldLabel(key: string) {
  const map: Record<string, string> = {
    actual: '实际值', threshold: '规则阈值', expected: '期望值', min: '下限', max: '上限',
    duration: '时长', min_duration: '最小时长', size: '体积', height: '高度', codec: '编码', ext: '扩展名',
  }
  return map[key] || key
}

function sourceName(item: SkipEventView) {
  return item.source_title || sources.value.find(s => s.id === item.source_id)?.title || `订阅 #${item.source_id}`
}
</script>

<template>
  <div class="stack skips-page">
    <section class="panel stack tight">
      <div class="skip-filters toolbar">
        <label class="search"><Search /><input v-model="q" aria-label="搜索已跳过视频" placeholder="搜索文件名、文案摘要或消息号…"></label>
        <select v-model="sourceId" aria-label="按订阅源筛选">
          <option :value="0">全部订阅源</option>
          <option v-for="src in sources" :key="src.id" :value="src.id">{{ src.title }}</option>
        </select>
        <select v-model="reason" aria-label="按跳过原因筛选">
          <option value="">全部跳过原因</option>
          <option v-for="(label, key) in reasonOptions" :key="key" :value="key">{{ label }}</option>
        </select>
        <span class="pill push">共 {{ total }} 条记录</span>
      </div>

      <article v-for="item in items" :key="item.id" class="skip-card">
        <div class="skip-head row split">
          <div class="row skip-title-row min-w-0">
            <strong class="clip">{{ item.file_name || item.title || `消息 #${item.msg_id}` }}</strong>
            <span class="pill warn">{{ reasons[item.reason] || item.reason }}</span>
          </div>
          <span class="pill">命中 {{ item.count }} 次</span>
        </div>
        <p v-if="item.caption_excerpt" class="caption muted">{{ item.caption_excerpt.slice(0, 110) }}</p>
        <div class="skip-meta row">
          <span>{{ sourceName(item) }} · 消息 #{{ item.msg_id }}</span>
          <span v-if="item.rule_rev">规则版本 v{{ item.rule_rev }}</span>
          <span v-if="item.size">{{ bytes(item.size) }}</span>
          <span v-if="item.duration_sec">时长 {{ duration(item.duration_sec) }}</span>
          <span v-if="item.width && item.height">尺寸 {{ item.width }}×{{ item.height }}</span>
        </div>
        <div v-if="detailsEntries(item).length || item.details && typeof item.details === 'string'" class="skip-details row">
          <template v-if="detailsEntries(item).length">
            <span v-for="[key, val] in detailsEntries(item)" :key="key" class="detail-chip">{{ fieldLabel(key) }}: <code>{{ val }}</code></span>
          </template>
          <span v-else-if="typeof item.details === 'string'" class="muted">{{ item.details }}</span>
        </div>
        <div class="skip-bottom row split">
          <small class="muted">
            首次 {{ when(item.first_at || item.last_at) }} · 最近 {{ when(item.last_at) }}
          </small>
          <div class="row skip-actions">
            <button type="button" :disabled="busyId === item.id" @click="retry(item, false)">
              <RotateCcw />按当前规则重评
            </button>
            <button type="button" class="relax-btn" :disabled="busyId === item.id" :title="'仅本次忽略「' + (reasons[item.reason] || item.reason) + '」条件'" @click="retry(item, true)">
              <Unlock />仅本次放宽条件补下
            </button>
          </div>
        </div>
      </article>

      <div v-if="!items.length" class="empty">
        <SkipForward />
        <strong>{{ loading ? '正在读取跳过记录…' : '暂无已跳过的视频' }}</strong>
        <small>被体积、时长、方向、编码、格式或标签规则过滤的视频会记录在这里，便于核对阈值和补下。</small>
      </div>

      <div class="row split skip-footer">
        <Pager :page="page" :pages="pages" :total="total" @change="load" />
        <button type="button" class="danger btn-danger clear-btn" :disabled="clearing || !total" @click="clearAll">
          <Eraser />{{ clearing ? '清空中…' : '清空记录' }}
        </button>
      </div>
    </section>
  </div>
</template>

<style scoped>
.skip-filters { flex-wrap: wrap; gap: 8px; }
.skip-card { padding: 12px 2px; border-bottom: 0.5px solid var(--edge); display: grid; gap: 6px; }
.skip-card:last-of-type { border-bottom: 0; }
.skip-head { flex-wrap: wrap; gap: 8px; }
.skip-title-row { flex-wrap: nowrap; min-width: 0; }
.skip-title-row strong { font-size: 14px; }
.caption { margin: 0; font-size: 12.5px; }
.skip-meta { flex-wrap: wrap; gap: 4px 12px; font-size: 12px; color: var(--muted); }
.skip-details { flex-wrap: wrap; gap: 6px; }
.detail-chip { font-size: 11.5px; background: var(--soft); border-radius: 6px; padding: 2px 7px; }
.skip-bottom { flex-wrap: wrap; gap: 8px; margin-top: 4px; }
.skip-actions { flex-wrap: wrap; gap: 6px; }
.relax-btn { border-color: color-mix(in srgb, var(--solid) 40%, var(--edge)); color: var(--blue); font-weight: 540; }
.skip-footer { flex-wrap: wrap; gap: 10px; padding-top: 8px; }
.clear-btn { font-size: 12.5px; }
</style>
