<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { CheckSquare, Download, FolderTree, RefreshCw, Search, Users } from 'lucide-vue-next'
import { api, notify, post, query, run, usePage } from './api'
import { layouts, type Dialog, type Rule, type Settings, type SourceImportPreviewItem } from './models'
import Directory from './Directory.vue'
import Drawer from './Drawer.vue'
import Layout from './Layout.vue'
import Pager from './Pager.vue'
import Rules from './Rules.vue'

const props = defineProps<{ existingPeerKeys?: string[] }>()
const emit = defineEmits<{ close: []; committed: [] }>()

const { rows, page, pages, total, load, loading } = usePage<Dialog>(() => 'telegram/dialogs' + query({ q: q.value }), 25)
const q = ref('')
const selected = ref<Map<string, Dialog>>(new Map())
const targetDir = ref('')
const mediaMode = ref('tvshow')
const namingTemplate = ref('')
const pollMinutes = ref(1)
const autoWatch = ref(true)
const updateExisting = ref(false)
const backfillEnabled = ref(false)
const backfillRecent = ref(100)
const filterRules = ref<Partial<Rule>>({})
const busy = ref(false)
const refreshing = ref(false)
const planId = ref('')
const revision = ref(0)
const previewItems = ref<SourceImportPreviewItem[]>([])
const previewSignature = ref('')
const commitResult = ref<{ created: number; updated: number; skipped: number; failed: number; items?: Record<string, unknown>[] }>()
let searchTimer: number | undefined

const existingSet = computed(() => new Set(props.existingPeerKeys || []))
const selectedList = computed(() => [...selected.value.values()])
const allPageChecked = computed(() => rows.value.length > 0 && rows.value.every(d => selected.value.has(d.peer_key)))

const configSignature = computed(() => JSON.stringify({
  peers: selectedList.value.map(d => d.peer_key).sort(),
  target: targetDir.value,
  layout: mediaMode.value,
  template: namingTemplate.value,
  minutes: pollMinutes.value,
  autoWatch: autoWatch.value,
  updateExisting: updateExisting.value,
  backfill: backfillEnabled.value ? backfillRecent.value : 0,
  filter: filterRules.value,
}))

const canCommit = computed(() => Boolean(planId.value && previewItems.value.length && previewSignature.value === configSignature.value && !commitResult.value))

onMounted(async () => {
  await run(async () => {
    const s = await api<Settings>('settings')
    targetDir.value = s.default_target || ''
    mediaMode.value = s.media_mode || 'tvshow'
  })
  await load(1)
  if (!rows.value.length) await syncDialogs()
})

watch(q, () => {
  window.clearTimeout(searchTimer)
  searchTimer = window.setTimeout(() => { void load(1) }, 300)
})

function toggleDialog(item: Dialog) {
  const next = new Map(selected.value)
  if (next.has(item.peer_key)) next.delete(item.peer_key)
  else next.set(item.peer_key, item)
  selected.value = next
}

function toggleAllOnPage() {
  const next = new Map(selected.value)
  if (allPageChecked.value) for (const row of rows.value) next.delete(row.peer_key)
  else for (const row of rows.value) next.set(row.peer_key, row)
  selected.value = next
}

async function syncDialogs() {
  refreshing.value = true
  await run(async () => {
    await post('telegram/dialogs/refresh')
    await load(1)
  }, '已从 Telegram 更新对话缓存')
  refreshing.value = false
}

async function buildPreview() {
  if (!selected.value.size) { notify('请先选择至少一个频道或群组', true); return }
  if (!targetDir.value.trim()) { notify('请设置统一目标根目录', true); return }
  if (busy.value) return
  busy.value = true
  commitResult.value = undefined
  await run(async () => {
    const cleanedFilter: Record<string, unknown> = {}
    for (const [k, v] of Object.entries(filterRules.value)) {
      if (v !== '' && v !== undefined) cleanedFilter[k] = v
    }
    const res = await post<{ plan_id: string; revision: number; items: SourceImportPreviewItem[] }>('source-imports', {
      peer_keys: selectedList.value.map(d => d.peer_key),
      target_dir: targetDir.value.trim(),
      media_mode: mediaMode.value,
      poll_interval_sec: Math.max(1, Math.round(pollMinutes.value * 60)),
      auto_watch: autoWatch.value,
      ...(namingTemplate.value ? { naming_template: namingTemplate.value } : {}),
      filter_rules: cleanedFilter,
      update_existing: updateExisting.value,
      backfill_recent: backfillEnabled.value ? backfillRecent.value : 0,
    })
    planId.value = res.plan_id
    revision.value = res.revision
    previewItems.value = res.items || []
    previewSignature.value = configSignature.value
  })
  busy.value = false
}

async function commit() {
  if (!canCommit.value || busy.value) return
  busy.value = true
  await run(async () => {
    commitResult.value = await post('source-imports/' + planId.value + '/commit', {
      request_id: typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `imp-${Date.now()}-${Math.random().toString(36).slice(2, 9)}`,
      revision: revision.value,
    })
    emit('committed')
  }, '批量订阅处理完成')
  busy.value = false
}

const kinds: Record<string, string> = { saved: '收藏夹', channel: '频道', chat: '群组', user: '用户' }

function actionLabel(item: SourceImportPreviewItem) {
  const action = item.action || item.status || ''
  if (action === 'create') return '新建'
  if (action === 'update') return '更新'
  if (action === 'skip') return '跳过'
  if (action === 'error') return '冲突/错误'
  if (item.error || item.valid === false) return '不可用'
  return item.exists || existingSet.value.has(item.peer_key) ? '已存在' : '待创建'
}

function actionClass(item: SourceImportPreviewItem) {
  const label = actionLabel(item)
  if (label === '新建') return 'completed'
  if (label === '更新') return 'downloading'
  if (label === '跳过') return 'pending'
  if (label === '冲突/错误' || label === '不可用') return 'failed'
  return ''
}

function previewDir(item: SourceImportPreviewItem) {
  return item.resolved_target_dir || item.target_dir || targetDir.value
}
</script>

<template>
  <Drawer title="批量订阅频道 / 群组" @close="emit('close')">
    <template v-if="!commitResult">
      <section class="import-section stack tight">
        <div class="row split">
          <strong>1. 选择要订阅的对话</strong>
          <span class="pill completed">已选 {{ selected.size }} 个</span>
        </div>
        <div class="toolbar">
          <label class="search"><Search /><input v-model.trim="q" aria-label="搜索可订阅对话" placeholder="搜索频道、群组或收藏夹"></label>
          <button type="button" :disabled="refreshing || loading" @click="syncDialogs"><RefreshCw />{{ refreshing ? '刷新中…' : '刷新对话' }}</button>
        </div>
        <div class="row select-bar">
          <button type="button" :disabled="!rows.length" @click="toggleAllOnPage"><CheckSquare />{{ allPageChecked ? '取消本页全选' : '全选本页' }}</button>
          <button v-if="selected.size" type="button" class="plain link" @click="selected = new Map()">清空已选</button>
          <Pager :page="page" :pages="pages" :total="total" @change="load" />
        </div>
        <div class="dialog-list choices">
          <button v-for="row in rows" :key="row.peer_key" type="button" class="dialog-choice" :class="{ picked: selected.has(row.peer_key) }" @click="toggleDialog(row)">
            <input type="checkbox" :checked="selected.has(row.peer_key)" tabindex="-1" @click.prevent>
            <div class="grow">
              <strong>{{ row.title }}</strong>
              <small class="mono muted">{{ kinds[row.peer_type] || row.peer_type }} · {{ row.peer_key }}</small>
            </div>
            <span v-if="existingSet.has(row.peer_key)" class="pill">已订阅</span>
          </button>
          <div v-if="!rows.length" class="empty">
            <Users />
            <small>{{ loading ? '正在加载对话…' : '没有匹配的对话缓存' }}</small>
          </div>
        </div>
      </section>

      <section class="import-section inset stack tight">
        <strong>2. 统一归档与监听设置</strong>
        <Directory v-model="targetDir" />
        <Layout v-model:layout="mediaMode" v-model:template="namingTemplate" collapse-template />
        <div class="grid2">
          <label>轮询间隔（分钟）
            <input v-model.number="pollMinutes" type="number" min="1" max="1440" required>
          </label>
          <label>顺带补扫最近 N 条消息
            <div class="row backfill-row">
              <input type="checkbox" class="backfill-check" :checked="backfillEnabled" aria-label="启用顺带补扫" @change="backfillEnabled = ($event.target as HTMLInputElement).checked">
              <input v-model.number="backfillRecent" type="number" min="1" max="5000" :disabled="!backfillEnabled" placeholder="如 100">
            </div>
          </label>
        </div>
        <div class="row toggles-row">
          <label class="check"><input v-model="autoWatch" type="checkbox">自动定时监听新消息</label>
          <label class="check"><input v-model="updateExisting" type="checkbox">更新已有订阅（覆盖所选规则与目录）</label>
        </div>
        <small v-if="!updateExisting" class="muted">未开启「更新已有订阅」时，已订阅的对话会被跳过，不会重置其监听水位。</small>
        <details class="disclosure-inline">
          <summary>统一过滤规则（可选）<span class="summary-meta">体积 / 时长 / 方向 / 编码 / 格式</span></summary>
          <Rules v-model="filterRules" override />
        </details>
      </section>

      <section class="import-section stack tight">
        <div class="row split">
          <strong>3. 预览解析目录与冲突</strong>
          <button type="button" :disabled="busy || !selected.size || !targetDir" @click="buildPreview">
            <FolderTree />{{ busy && !commitResult ? '生成中…' : planId ? '重新生成预览' : '生成预览' }}
          </button>
        </div>
        <div v-if="planId && previewSignature !== configSignature" class="notice warn">
          选择或配置已修改，请重新生成预览后再确认导入。
        </div>
        <div v-if="previewItems.length" class="preview-list stack tight">
          <div v-for="item in previewItems" :key="item.peer_key" class="preview-row">
            <div class="row split">
              <strong class="clip">{{ item.title || item.username || item.peer_key }}</strong>
              <span class="pill" :class="actionClass(item)">{{ actionLabel(item) }}</span>
            </div>
            <small class="mono clip muted">{{ previewDir(item) }}</small>
            <small v-if="item.reason || item.error" :class="item.error ? 'danger' : 'muted'">{{ item.error || item.reason }}</small>
            <small class="muted">{{ layouts[mediaMode] }} · 每 {{ pollMinutes }} 分钟{{ backfillEnabled ? ` · 补扫最近 ${backfillRecent} 条` : '' }}</small>
          </div>
        </div>
        <small v-else class="muted">预览不会创建订阅或推进水位；提交时才会逐源校验目录权限并执行。</small>
      </section>
    </template>

    <div v-else class="notice ok stack tight">
      <strong><Download />批量订阅已完成</strong>
      <div class="row result-pills">
        <span class="pill completed">新建 {{ commitResult.created }}</span>
        <span class="pill downloading">更新 {{ commitResult.updated }}</span>
        <span class="pill">跳过 {{ commitResult.skipped }}</span>
        <span class="pill" :class="commitResult.failed ? 'failed' : ''">失败 {{ commitResult.failed }}</span>
      </div>
      <small>成功的订阅已加入自动监听队列，首轮轮询时间已自动错开。失败或跳过的项目可查看上方预览原因或稍后重试。</small>
    </div>

    <template #footer>
      <button type="button" @click="emit('close')">{{ commitResult ? '完成' : '取消' }}</button>
      <button v-if="!commitResult" type="button" class="primary" :disabled="!canCommit || busy" @click="commit">
        {{ busy ? '处理中…' : `确认导入 (${previewItems.length || 0})` }}
      </button>
    </template>
  </Drawer>
</template>

<style scoped>
.import-section { gap: 10px; }
.select-bar { flex-wrap: wrap; justify-content: flex-start; }
.select-bar :deep(.pager) { margin-left: auto; }
.dialog-list { max-height: 260px; overflow-y: auto; }
.dialog-choice.picked { background: var(--pale); }
.backfill-row { flex-wrap: nowrap; gap: 8px; }
.backfill-check { width: 20px; flex: none; }
.toggles-row { flex-wrap: wrap; gap: 16px; }
.preview-list { max-height: 300px; overflow-y: auto; }
.preview-row { padding: 8px 10px; border: 0.5px solid var(--edge); border-radius: var(--radius-sm); background: var(--panel); display: grid; gap: 3px; }
.preview-row strong { max-width: 72%; font-size: 13px; }
.result-pills { flex-wrap: wrap; }
</style>
