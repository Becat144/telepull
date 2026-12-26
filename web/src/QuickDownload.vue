<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ArrowUpRight, CheckCircle2, CloudDownload, FileUp, Link2, Search } from 'lucide-vue-next'
import { bytes, duration, notify, post, refresh, run } from './api'
import { layouts, type QuickLinkEntryResult, type QuickLinkItem, type TaskImportPreviewItem } from './models'
import Drawer from './Drawer.vue'
import Directory from './Directory.vue'
import { videoStorage } from './videoStorage'
import { useRouter } from 'vue-router'

const props = withDefaults(
  defineProps<{
    initialLinks?: string
    initialTab?: 'link' | 'import'
    autoParse?: boolean
  }>(),
  { initialLinks: '', initialTab: 'link', autoParse: false },
)
const emit = defineEmits<{ close: [] }>()
const router = useRouter()

const links = ref(props.initialLinks || '')
const includeGroup = ref(true)
const targetDir = ref('')
const mediaMode = ref('')
const category = ref('')
const boost = ref(true)
const busy = ref(false)
const parsed = ref<QuickLinkItem[]>()
const results = ref<QuickLinkEntryResult[]>()
const activeTab = ref<'link' | 'import'>(props.initialTab)

// #09 任务文件批量导入（TXT / CSV / JSON）
const importFormat = ref<'auto' | 'txt' | 'csv' | 'json'>('auto')
const importContent = ref('')
const importFileName = ref('')
const importBusy = ref(false)
const importPlan = ref<{
  plan_id: string
  revision: number
  total: number
  valid: number
  duplicate: number
  invalid: number
  items: TaskImportPreviewItem[]
}>()
const importReceipt = ref<{ added: number; duplicate: number; failed: number }>()

function makeRequestId() {
  if (typeof crypto !== 'undefined' && crypto.randomUUID) return crypto.randomUUID()
  return 'imp-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 10)
}

async function onImportFileChange(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  if (file.size > 8 * 1024 * 1024) {
    notify('导入文件过大（上限 8MB）', true)
    input.value = ''
    return
  }
  importContent.value = await file.text()
  importFileName.value = file.name
  if (importFormat.value === 'auto') {
    const ext = file.name.split('.').pop()?.toLowerCase()
    if (ext === 'txt' || ext === 'csv' || ext === 'json') importFormat.value = ext
  }
  importPlan.value = undefined
  importReceipt.value = undefined
  input.value = ''
}

function importItemStatus(it: TaskImportPreviewItem) {
  return it.status || it.state || (it.error ? 'invalid' : 'valid')
}
function importItemLabel(it: TaskImportPreviewItem) {
  const s = importItemStatus(it)
  if (s === 'valid' || s === 'ready') return '有效'
  if (s === 'duplicate') return '重复'
  return '无效'
}
function importItemClass(it: TaskImportPreviewItem) {
  const s = importItemStatus(it)
  if (s === 'valid' || s === 'ready') return 'completed'
  if (s === 'duplicate') return 'warn'
  return 'failed'
}
const canCommitImport = computed(() => Boolean(importPlan.value && importPlan.value.valid > 0 && !importBusy.value))

async function previewImport() {
  if (!importContent.value.trim() || importBusy.value) return
  importBusy.value = true
  importReceipt.value = undefined
  await run(async () => {
    const res = await post<{
      plan_id: string; revision: number; total: number; valid: number; duplicate: number; invalid: number; items: TaskImportPreviewItem[]
    }>('task-imports', {
      format: importFormat.value,
      content: importContent.value,
    })
    importPlan.value = res
    if (!res.valid) notify('预览完成：没有可入队的有效链接', true)
  })
  importBusy.value = false
}

async function commitImport() {
  if (!importPlan.value || importBusy.value) return
  importBusy.value = true
  await run(async () => {
    const res = await post<{ added: number; duplicate: number; failed: number }>(
      `task-imports/${importPlan.value!.plan_id}/commit`,
      { request_id: makeRequestId(), revision: importPlan.value!.revision },
    )
    importReceipt.value = res
    await refresh()
    notify(`批量导入完成：新增 ${res.added} 个任务，重复跳过 ${res.duplicate}，失败 ${res.failed}`, res.added === 0 && res.failed > 0)
    if (res.added > 0) {
      emit('close')
      void router.push('/tasks')
    }
  })
  importBusy.value = false
}

const entryStatusText: Record<QuickLinkEntryResult['status'], string> = {
  ready: '可入队',
  duplicate: '已归档过',
  no_video: '无视频',
  no_access: '无权限/未加入',
  invalid: '格式无效',
}
const entryStatusClass: Record<QuickLinkEntryResult['status'], string> = {
  ready: 'completed',
  duplicate: 'warn',
  no_video: 'failed',
  no_access: 'failed',
  invalid: 'failed',
}

async function parse() {
  if (!links.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{ items: QuickLinkItem[]; results?: QuickLinkEntryResult[] }>('quick-download/parse', {
      links: links.value,
      include_group: includeGroup.value,
      target_dir: targetDir.value,
      media_mode: mediaMode.value,
      category: category.value,
      priority: boost.value ? 10 : 0,
      allow_partial: true,
    })
    parsed.value = res.items || []
    results.value = res.results || []
  })
  busy.value = false
}

async function submit() {
  if (!links.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{
      enqueued: number
      skipped_duplicate: number
      failed_count?: number
      results?: QuickLinkEntryResult[]
    }>('quick-download', {
      links: links.value,
      include_group: includeGroup.value,
      target_dir: targetDir.value,
      media_mode: mediaMode.value,
      category: category.value,
      priority: boost.value ? 10 : 0,
      allow_partial: true,
    })
    results.value = res.results || []
    await refresh()
    const failed = (res.results || []).filter(r => ['invalid', 'no_access', 'no_video'].includes(r.status))
    const dupMsg = res.skipped_duplicate ? `，跳过重复 ${res.skipped_duplicate} 条` : ''
    if (failed.length) {
      links.value = failed.map(r => r.raw_link).join('\n')
      parsed.value = undefined
      notify(`已入队 ${res.enqueued} 个${dupMsg}，${failed.length} 条链接解析失败，已保留在输入框`, res.enqueued === 0)
      return
    }
    notify(`已加入下载队列 ${res.enqueued} 个视频${dupMsg}`)
    emit('close')
    if (res.enqueued > 0) void router.push('/tasks')
  })
  busy.value = false
}
function openShortcutSettings() {
  emit('close')
  void router.push('/settings/security')
}

onMounted(() => {
  if (props.initialTab === 'import' && props.initialLinks) {
    importContent.value = props.initialLinks
  }
  if (props.autoParse && props.initialLinks.trim() && props.initialTab === 'link') {
    void parse()
  }
})
</script>
<template>
  <Drawer :title="activeTab === 'link' ? '新建下载 · 链接解析' : '新建下载 · 批量文件导入'" @close="emit('close')">
    <div class="stack">
      <nav class="tabs import-tabs" aria-label="下载方式">
        <button type="button" :class="{ chosen: activeTab === 'link' }" @click="activeTab = 'link'"><Link2 />粘贴链接</button>
        <button type="button" :class="{ chosen: activeTab === 'import' }" @click="activeTab = 'import'"><FileUp />文件批量导入 (TXT / CSV / JSON)</button>
      </nav>

      <template v-if="activeTab === 'link'">
      <div class="row split gap-8">
        <small class="grow">
          粘贴一条或多条 Telegram 视频链接（公开频道 <code>t.me/频道名/123</code> 或私有频道 <code>t.me/c/频道ID/78</code>），自动套用 #标签 分类归档。
        </small>
        <button type="button" class="plain link" @click="openShortcutSettings">
          <Link2 />快捷指令令牌<ArrowUpRight />
        </button>
      </div>

      <label>Telegram 视频消息链接（支持多行批量粘贴，最多 50 条）
        <textarea
          v-model="links"
          rows="4"
          placeholder="https://t.me/example_channel/1024&#10;https://t.me/c/1234567890/88"
          @input="parsed = undefined; results = undefined"
        />
      </label>

      <div class="row gap-16">
        <label class="check">
          <input v-model="includeGroup" type="checkbox" @change="parsed = undefined; results = undefined">
          若属于多视频合集，一并拉取整组视频
        </label>
        <label class="check">
          <input v-model="boost" type="checkbox">
          优先置顶下载
        </label>
      </div>

      <details>
        <summary>可选 · 指定本次归档目录、分类或影视布局（留空自动按 #标签 路由）</summary>
        <div class="stack mt-2">
          <Directory v-model="targetDir" optional />
          <div class="grid2">
            <label>指定分类子目录
              <input v-model.trim="category" placeholder="留空自动识别 #标签" @input="parsed = undefined; results = undefined">
            </label>
            <label>归档布局
              <select v-model="mediaMode" @change="parsed = undefined; results = undefined">
                <option value="">跟随频道/全局默认</option>
                <option v-for="(text, k) in layouts" :key="k" :value="k">{{ text }}</option>
              </select>
            </label>
          </div>
        </div>
      </details>

      <div v-if="results?.some(r => ['invalid', 'no_access', 'no_video'].includes(r.status))" class="inset stack tight">
        <strong>逐条解析结果（{{ results.filter(r => r.status === 'ready').length }} 条可入队 · {{ results.filter(r => ['invalid', 'no_access', 'no_video'].includes(r.status)).length }} 条失败）</strong>
        <div v-for="(r, idx) in results" :key="idx" class="row split gap-8">
          <code class="path-line link-code">{{ r.raw_link }}</code>
          <div class="row gap-6">
            <span class="pill" :class="entryStatusClass[r.status]">{{ entryStatusText[r.status] }}</span>
            <small v-if="r.reason" class="danger">{{ r.reason }}</small>
          </div>
        </div>
      </div>

      <div v-if="parsed?.length" class="inset stack tight">
        <div class="row split">
          <strong>解析到 {{ parsed.length }} 个视频（共 {{ bytes(parsed.reduce((s, i) => s + i.file_size, 0)) }}）</strong>
          <span class="pill completed"><CheckCircle2 />可入队</span>
        </div>
        <article v-for="item in parsed" :key="item.peer_key + ':' + item.msg_id" class="rule-card stack tight">
          <div class="row split">
            <strong class="clip">{{ item.title }}</strong>
            <span v-if="item.already_exists" class="pill warn">已归档过</span>
            <span v-else-if="item.matched_category" class="pill completed">#{{ item.matched_category }}</span>
          </div>
          <small>
            {{ item.channel_title }} · #{{ item.msg_id }}
            <template v-if="item.part_total > 1"> · 合集 P{{ item.part_index }}/{{ item.part_total }}</template>
            · {{ bytes(item.file_size) }}
            <template v-if="item.duration_sec"> · {{ duration(item.duration_sec) }}</template>
            <template v-if="item.height"> · {{ item.height }}p</template>
          </small>
          <small v-if="item.destination?.issue" class="warning">{{ item.destination.issue }}</small>
          <small v-else-if="item.destination?.provider">预计直传至 {{ videoStorage('', item.destination.provider).label }}</small>
          <small v-else class="mono path-line">{{ videoStorage(item.resolved_target).label }} · {{ item.resolved_target }}{{ item.matched_category ? ' / ' + item.matched_category : '' }} ({{ layouts[item.resolved_mode] || item.resolved_mode }})</small>
        </article>
      </div>
      </template>

      <div v-else class="stack import-box">
        <small class="muted">
          支持 TXT（每行一条链接，可附加优先级或 #分类）、CSV（首列链接）或 JSON 数组。预览确认无误后统一提交入队。
        </small>
        <div class="row gap-8 flex-wrap">
          <label class="format-label">文件格式
            <select v-model="importFormat" :disabled="importBusy">
              <option value="auto">自动识别</option>
              <option value="txt">TXT 纯文本</option>
              <option value="csv">CSV 表格</option>
              <option value="json">JSON</option>
            </select>
          </label>
          <label class="button file-picker-btn" :class="{ disabled: importBusy }">
            <FileUp />选择文件…
            <input type="file" accept=".txt,.csv,.json,text/plain,text/csv,application/json" :disabled="importBusy" @change="onImportFileChange">
          </label>
          <span v-if="importFileName" class="pill">{{ importFileName }}</span>
        </div>
        <label>粘贴导入内容
          <textarea
            v-model="importContent"
            rows="8"
            class="mono import-textarea"
            placeholder="https://t.me/example/101&#10;https://t.me/example/102"
            @input="importPlan = undefined; importReceipt = undefined"
          />
        </label>

        <div v-if="importPlan" class="inset stack tight preview-plan">
          <div class="row gap-8 flex-wrap">
            <span class="pill completed">有效 {{ importPlan.valid }}</span>
            <span class="pill warn">重复 {{ importPlan.duplicate }}</span>
            <span class="pill failed">无效 {{ importPlan.invalid }}</span>
            <span class="push muted">共 {{ importPlan.total }} 条</span>
          </div>
          <div class="preview-table-wrap">
            <table class="preview-table">
              <thead>
                <tr><th>行</th><th>链接 / 目标</th><th>分类/优先级</th><th>结果</th></tr>
              </thead>
              <tbody>
                <tr v-for="(it, i) in importPlan.items.slice(0, 200)" :key="i">
                  <td class="muted">{{ it.line ?? i + 1 }}</td>
                  <td class="mono link-cell" :title="it.url || it.peer_key">{{ it.url || (it.peer_key ? it.peer_key + '/' + (it.msg_id || '') : '—') }}</td>
                  <td class="muted">
                    <span v-if="it.category">#{{ it.category }}</span>
                    <span v-if="it.priority"> P{{ it.priority }}</span>
                  </td>
                  <td>
                    <span class="pill" :class="importItemClass(it)">{{ importItemLabel(it) }}</span>
                    <small v-if="it.error || it.reason" class="danger block-msg">{{ it.error || it.reason }}</small>
                  </td>
                </tr>
              </tbody>
            </table>
            <small v-if="importPlan.items.length > 200" class="muted">仅展示前 200 条预览明细，提交时将处理全部有效项。</small>
          </div>
        </div>

        <div v-if="importReceipt" class="notice ok">
          <CheckCircle2 />上次提交回执：新增 {{ importReceipt.added }} 条，重复 {{ importReceipt.duplicate }} 条，失败 {{ importReceipt.failed }} 条。
        </div>
      </div>
    </div>

    <template #footer>
      <template v-if="activeTab === 'link'">
        <button type="button" :disabled="busy || !links.trim()" @click="parse">
          <Search />{{ busy && !parsed ? '解析中…' : '解析预览' }}
        </button>
        <button class="primary" type="button" :disabled="busy || !links.trim()" @click="submit">
          <CloudDownload />{{ busy && parsed ? '入队中…' : '立即加入下载队列' }}
        </button>
      </template>
      <template v-else>
        <button type="button" :disabled="importBusy || !importContent.trim()" @click="previewImport">
          <Search />{{ importBusy && !importPlan ? '解析中…' : '解析预览' }}
        </button>
        <button class="primary" type="button" :disabled="!canCommitImport" @click="commitImport">
          <CloudDownload />确认导入 {{ importPlan?.valid || 0 }} 条有效任务
        </button>
      </template>
    </template>
  </Drawer>
</template>

<style scoped>
.link-code { font-size: 12px }
.import-tabs button { font-size: 12.5px }
.format-label { display: flex; flex-direction: column; gap: 4px; font-size: 12px }
.file-picker-btn { position: relative; overflow: hidden; cursor: pointer; display: inline-flex; align-items: center; gap: 6px }
.file-picker-btn input { position: absolute; inset: 0; opacity: 0; cursor: pointer; width: 100%; height: 100% }
.file-picker-btn.disabled { opacity: 0.5; pointer-events: none }
.import-textarea { font-size: 12px }
.preview-table-wrap { overflow-x: auto; max-height: 300px; overflow-y: auto; border: 0.5px solid var(--edge); border-radius: var(--radius-sm); background: var(--panel) }
.preview-table { width: 100%; border-collapse: collapse; font-size: 12px }
.preview-table th, .preview-table td { text-align: left; padding: 6px 8px; border-bottom: 0.5px solid var(--edge); vertical-align: top }
.preview-table th { position: sticky; top: 0; background: var(--soft); font-weight: 600; white-space: nowrap }
.link-cell { max-width: 230px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap }
.block-msg { display: block; margin-top: 2px }
</style>
