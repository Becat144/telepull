<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { CheckSquare, Copy, History, Pencil, Plus, Save, ShieldCheck, Sparkles, Trash2, X } from 'lucide-vue-next'
import { api, del, notify, post, put, run, when } from './api'
import { defaultRoutingConfig, layouts, type Page, type RoutingConfig, type Rule, type RuleTemplate, type Source } from './models'
import { ask } from './confirm'

const props = defineProps<{
  filterRules?: Partial<Rule>
  routing?: RoutingConfig
}>()

const templates = ref<RuleTemplate[]>([])
const sources = ref<Source[]>([])
const loading = ref(false)
const busy = ref(false)
const nameInput = ref('')
const priorityInput = ref(0)
const editingId = ref(0)
const expandedId = ref(0)

const applyingTemplate = ref<RuleTemplate>()
const selectedSourceIds = ref<number[]>([])
const keepTargetDir = ref(true)
const applyPlanId = ref('')
const applyRevision = ref(0)
const applyDiffs = ref<Record<string, unknown>[]>([])
const applyReceipt = ref<{ applied: number; failed: number; items?: Record<string, unknown>[] }>()

const rollbackSourceId = ref(0)
const rollingBack = ref(false)

const currentRouting = computed<RoutingConfig>(() => props.routing ? structuredClone(props.routing) : defaultRoutingConfig(true))
const sourceMap = computed(() => Object.fromEntries(sources.value.map(s => [s.id, s])) as Record<number, Source>)

onMounted(() => {
  void refreshTemplates()
  void loadSources()
})

async function refreshTemplates() {
  loading.value = true
  await run(async () => {
    const res = await api<{ items: RuleTemplate[] }>('rule-templates')
    templates.value = res.items || []
  })
  loading.value = false
}

async function loadSources() {
  try {
    const res = await api<Page<Source>>('sources')
    sources.value = res.items || []
  } catch { sources.value = [] }
}

function payloadBody() {
  return {
    filter_rules: structuredClone(props.filterRules || {}),
    routing: currentRouting.value,
    priority: priorityInput.value || 0,
  }
}

async function saveNewTemplate() {
  if (!nameInput.value.trim() || busy.value) { if (!nameInput.value.trim()) notify('请填写模板名称', true); return }
  busy.value = true
  await run(async () => {
    await post<RuleTemplate>('rule-templates', { name: nameInput.value.trim(), ...payloadBody() })
    nameInput.value = ''
    await refreshTemplates()
  }, '规则模板已保存为独立版本快照')
  busy.value = false
}

function startEdit(tpl: RuleTemplate) {
  editingId.value = tpl.id
  nameInput.value = tpl.name
  priorityInput.value = tpl.priority || 0
}

async function updateTemplate() {
  const target = templates.value.find(t => t.id === editingId.value)
  if (!target || !nameInput.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    await put<RuleTemplate>('rule-templates/' + target.id, { name: nameInput.value.trim(), ...payloadBody() })
    cancelEdit()
    await refreshTemplates()
  }, '模板已更新版本，已套用的订阅不会被自动改动')
  busy.value = false
}

function cancelEdit() {
  editingId.value = 0
  nameInput.value = ''
  priorityInput.value = 0
}

async function removeTemplate(tpl: RuleTemplate) {
  if (!await ask(`确定删除规则模板「${tpl.name}」？已应用该模板的订阅源不受影响。`)) return
  await run(async () => {
    await del('rule-templates/' + tpl.id)
    await refreshTemplates()
  }, '模板已删除')
}

function openApply(tpl: RuleTemplate) {
  applyingTemplate.value = tpl
  selectedSourceIds.value = sources.value.filter(s => s.enabled !== false).map(s => s.id)
  applyPlanId.value = ''
  applyDiffs.value = []
  applyReceipt.value = undefined
}

function toggleSource(id: number) {
  selectedSourceIds.value = selectedSourceIds.value.includes(id)
    ? selectedSourceIds.value.filter(item => item !== id)
    : [...selectedSourceIds.value, id]
  applyPlanId.value = ''
}

async function buildApplyPlan() {
  const tpl = applyingTemplate.value
  if (!tpl || !selectedSourceIds.value.length || busy.value) return
  busy.value = true
  applyReceipt.value = undefined
  await run(async () => {
    const res = await post<{ plan_id: string; revision: number; diffs: Record<string, unknown>[] }>('rule-templates/' + tpl.id + '/apply-plan', {
      source_ids: selectedSourceIds.value,
      keep_target_dir: keepTargetDir.value,
    })
    applyPlanId.value = res.plan_id
    applyRevision.value = res.revision
    applyDiffs.value = res.diffs || []
  })
  busy.value = false
}

async function commitApply() {
  if (!applyPlanId.value || busy.value) return
  busy.value = true
  await run(async () => {
    applyReceipt.value = await post('rule-templates/plans/' + applyPlanId.value + '/commit', {
      request_id: typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `rt-${Date.now()}-${Math.random().toString(36).slice(2, 9)}`,
      revision: applyRevision.value,
    })
    applyPlanId.value = ''
  }, '规则模板已应用到所选订阅源')
  busy.value = false
}

async function rollbackSource() {
  if (!rollbackSourceId.value || rollingBack.value) return
  const src = sourceMap.value[rollbackSourceId.value]
  if (!await ask(`确定将「${src?.title || '订阅 #' + rollbackSourceId.value}」的规则回滚到套用模板前的版本？存量已下载文件不会移动。`)) return
  rollingBack.value = true
  await run(async () => {
    await post('sources/' + rollbackSourceId.value + '/rule-rollback')
  }, '该订阅源规则已回滚到历史版本')
  rollingBack.value = false
}

function summarizeFilter(filter?: Record<string, unknown>) {
  if (!filter) return '未附带物理过滤规则'
  const parts: string[] = []
  if (filter.min_size_mb) parts.push(`≥${filter.min_size_mb}MB`)
  if (filter.max_size_mb) parts.push(`≤${filter.max_size_mb}MB`)
  if (filter.min_duration_sec) parts.push(`≥${filter.min_duration_sec}s`)
  if (filter.min_height) parts.push(`≥${filter.min_height}px`)
  if (filter.orientation && filter.orientation !== 'all') parts.push(String(filter.orientation))
  if (Array.isArray(filter.allowed_codecs) && filter.allowed_codecs.length) parts.push(filter.allowed_codecs.join('/'))
  if (Array.isArray(filter.extensions_allow) && filter.extensions_allow.length) parts.push('.' + filter.extensions_allow.join(' .'))
  return parts.length ? parts.join(' · ') : '默认无物理限制'
}

function routingCount(tpl: RuleTemplate) {
  const r = tpl.routing as { rules?: unknown[] } | undefined
  return Array.isArray(r?.rules) ? r.rules.length : 0
}

function diffSourceTitle(diff: Record<string, unknown>) {
  const sid = Number(diff.source_id || 0)
  return String(diff.title || diff.source_title || sourceMap.value[sid]?.title || `订阅 #${sid}`)
}

function diffSummary(diff: Record<string, unknown>) {
  if (diff.error) return String(diff.error)
  if (diff.reason) return String(diff.reason)
  if (Array.isArray(diff.changes) && diff.changes.length) return diff.changes.map(String).join('；')
  if (diff.summary) return String(diff.summary)
  if (diff.changed === false || diff.unchanged === true) return '规则无变化'
  return '将套用模板中的物理过滤、标签与分类路由规则'
}
</script>

<template>
  <section class="panel templates-panel stack">
    <div class="row split panel-title-row">
      <div>
        <h2 class="heading-with-icon"><Sparkles />自定义规则模板</h2>
        <small class="muted">把当前「全局物理过滤 + 标签与分类路由」保存为带版本的快照，一次套用到多个订阅源。默认采用复制模式，后续修改模板不会自动改动已套用订阅。</small>
      </div>
      <button type="button" class="plain" @click="refreshTemplates">刷新模板</button>
    </div>

    <div class="inset stack tight save-template-box">
      <strong>{{ editingId ? '更新所选模板版本' : '将当前规则另存为新模板' }}</strong>
      <div class="save-template-row row">
        <input v-model.trim="nameInput" placeholder="模板名称，例如：高清纪录片横屏规则" aria-label="模板名称">
        <label class="priority-label">优先级<input v-model.number="priorityInput" type="number" min="-100" max="100"></label>
        <button v-if="editingId" type="button" class="primary" :disabled="busy || !nameInput" @click="updateTemplate"><Save />保存新版本</button>
        <button v-else type="button" class="primary" :disabled="busy || !nameInput" @click="saveNewTemplate"><Plus />保存为模板</button>
        <button v-if="editingId" type="button" class="plain" @click="cancelEdit"><X />取消编辑</button>
      </div>
      <small class="muted">快照内容：{{ summarizeFilter(filterRules as Record<string, unknown>) }} · {{ currentRouting.rules?.length || 0 }} 条标签路由 · 标签模式 {{ currentRouting.tag_ingest_mode === 'whitelist_only' ? '仅白名单标签' : '全部标签' }}</small>
    </div>

    <div class="template-grid" :class="{ empty: !templates.length }">
      <article v-for="tpl in templates" :key="tpl.id" class="template-card inset stack tight">
        <div class="row split">
          <div class="row gap-8 min-w-0">
            <strong class="clip">{{ tpl.name }}</strong>
            <span class="pill">v{{ tpl.version || 1 }}</span>
          </div>
          <span v-if="tpl.priority" class="pill vip">优先级 {{ tpl.priority }}</span>
        </div>
        <small class="muted">{{ summarizeFilter(tpl.filter_rules as Record<string, unknown>) }}</small>
        <small class="muted">{{ routingCount(tpl) }} 条路由规则<template v-if="tpl.updated_at"> · 更新于 {{ when(tpl.updated_at) }}</template></small>
        <div v-if="expandedId === tpl.id" class="tpl-json mono">
          <div><b>过滤：</b>{{ JSON.stringify(tpl.filter_rules) }}</div>
          <div><b>路由模式：</b>{{ (tpl.routing as Record<string, unknown>)?.routing_mode || 'inherit_global' }}</div>
        </div>
        <div class="row tpl-actions">
          <button type="button" class="primary apply-tpl-btn" @click="openApply(tpl)"><Copy />套用到订阅</button>
          <button type="button" @click="expandedId = expandedId === tpl.id ? 0 : tpl.id">{{ expandedId === tpl.id ? '收起详情' : '查看摘要' }}</button>
          <button type="button" class="plain" aria-label="编辑模板" title="编辑模板" @click="startEdit(tpl)"><Pencil /></button>
          <button type="button" class="plain danger" aria-label="删除模板" title="删除模板" @click="removeTemplate(tpl)"><Trash2 /></button>
        </div>
      </article>
      <div v-if="!templates.length" class="empty inline-empty">
        <Sparkles />
        <strong>{{ loading ? '正在加载规则模板…' : '还没有自定义规则模板' }}</strong>
        <small>在上方输入模板名称并点击「保存为模板」，即可把当前规则页的配置保存下来复用。</small>
      </div>
    </div>

    <section v-if="applyingTemplate" class="apply-box inset stack tight">
      <div class="row split">
        <strong>套用模板「{{ applyingTemplate.name }}」到多个订阅源</strong>
        <button type="button" class="icon plain" aria-label="关闭套用面板" @click="applyingTemplate = undefined"><X /></button>
      </div>
      <div v-if="!applyReceipt" class="stack tight">
        <div class="row target-head">
          <span class="muted">选择目标订阅（已选 {{ selectedSourceIds.length }} 个）</span>
          <label class="check keep-dir-check"><input v-model="keepTargetDir" type="checkbox" @change="applyPlanId = ''">保留原目标目录</label>
        </div>
        <div class="row source-selector">
          <button v-for="src in sources" :key="src.id" type="button" class="src-chip" :class="{ active: selectedSourceIds.includes(src.id) }" @click="toggleSource(src.id)">{{ src.title }}</button>
        </div>
        <div class="row plan-btns">
          <button type="button" :disabled="busy || !selectedSourceIds.length" @click="buildApplyPlan">{{ busy ? '计算中…' : '预览逐源差异' }}</button>
          <button type="button" class="primary" :disabled="busy || !applyPlanId" @click="commitApply"><CheckSquare />确认应用 ({{ applyDiffs.length }})</button>
        </div>
        <div v-if="applyPlanId" class="diff-list stack tight">
          <div v-for="(diff, index) in applyDiffs" :key="index" class="diff-item">
            <div class="row split">
              <strong>{{ diffSourceTitle(diff) }}</strong>
              <span class="pill" :class="diff.error ? 'failed' : 'completed'">{{ diff.error ? '不可应用' : '待套用' }}</span>
            </div>
            <small class="muted">{{ diffSummary(diff) }}</small>
          </div>
        </div>
      </div>
      <div v-else class="notice ok stack tight">
        <strong>模板应用回执：成功 {{ applyReceipt.applied }} 个源 · 失败 {{ applyReceipt.failed }} 个源</strong>
        <small>若个别源因目录权限或规则冲突失败，其余源已独立生效。如效果不符合预期，可在下方「单源规则回滚」恢复套用前配置。</small>
      </div>
    </section>

    <div class="rollback-bar inset row">
      <History />
      <strong>单源规则回滚</strong>
      <select v-model="rollbackSourceId" aria-label="选择要回滚规则的订阅源">
        <option :value="0">选择订阅源…</option>
        <option v-for="src in sources" :key="src.id" :value="src.id">{{ src.title }}（{{ layouts[src.media_mode] || src.media_mode }}）</option>
      </select>
      <button type="button" class="btn-warn" :disabled="!rollbackSourceId || rollingBack" @click="rollbackSource"><ShieldCheck />{{ rollingBack ? '回滚中…' : '回滚规则' }}</button>
      <small class="muted">只恢复过滤与路由配置，不移动存量文件。</small>
    </div>
  </section>
</template>

<style scoped>
.templates-panel { padding: 16px 18px; }
.panel-title-row { align-items: flex-start; gap: 12px; }
.panel-title-row small { display: block; max-width: 760px; margin-top: 4px; }
.save-template-box { gap: 10px; }
.save-template-row { flex-wrap: wrap; gap: 8px; }
.save-template-row > input { flex: 1 1 220px; }
.priority-label { display: inline-flex; align-items: center; gap: 6px; font-size: 12.5px; font-weight: 400; }
.priority-label input { width: 78px; }
.template-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(270px, 1fr)); gap: 10px; }
.template-grid.empty { grid-template-columns: 1fr; }
.template-card { background: var(--panel); }
.tpl-json { font-size: 11px; word-break: break-all; max-height: 90px; overflow-y: auto; background: var(--soft); padding: 6px 8px; border-radius: 6px; }
.tpl-actions { flex-wrap: wrap; gap: 5px; }
.apply-tpl-btn { font-size: 12.5px; padding: 5px 11px; }
.apply-box { gap: 10px; }
.target-head { flex-wrap: wrap; justify-content: space-between; }
.keep-dir-check { font-size: 12.5px; }
.source-selector { flex-wrap: wrap; gap: 6px; }
.src-chip { min-height: 30px; padding: 4px 11px; font-size: 12.5px; border-radius: 999px; background: var(--panel); }
.src-chip.active { background: var(--pale); border-color: var(--solid); color: var(--blue); font-weight: 540; }
.plan-btns { flex-wrap: wrap; gap: 8px; }
.diff-list { max-height: 260px; overflow-y: auto; }
.diff-item { padding: 8px 10px; background: var(--panel); border-radius: var(--radius-sm); border: 0.5px solid var(--edge); display: grid; gap: 4px; }
.rollback-bar { flex-wrap: wrap; gap: 8px; font-size: 12.5px; }
.rollback-bar > svg { width: 16px; height: 16px; color: var(--amber); }
.inline-empty { padding: 18px 10px; }
</style>
