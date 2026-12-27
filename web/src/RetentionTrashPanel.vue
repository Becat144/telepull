<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  ArchiveRestore, Eraser, RefreshCw, ShieldAlert, Trash2,
} from 'lucide-vue-next'
import { ask } from './confirm'
import { api, bytes, notify, post, put, run, when } from './api'
import { currentPlatform, examplePath } from './platform'
import type { RetentionPolicy, TrashEntryView } from './models'

interface RetentionCandidate {
  id?: number
  asset_id?: number
  file_name?: string
  path?: string
  file_path?: string
  size?: number
  file_size?: number
  reason?: string
  protected?: boolean
  [key: string]: unknown
}

interface RetentionPlan {
  plan_id: string
  revision: number
  candidates: RetentionCandidate[]
  total_bytes: number
}

const policy = ref<RetentionPolicy>({
  enabled: false, max_age_days: 90, max_total_gb: 0, min_keep_count: 0, trash_dir: '', purge_grace_days: 7,
})
// 回收站目录占位符随平台切换（fnos/linux 用 /vol1，docker/windows/macOS 各有示例）。
const trashPlaceholder = computed(() => examplePath(currentPlatform.value, 'trash'))
const sourceId = ref('0')
const savingPolicy = ref(false)
const previewing = ref(false)
const plan = ref<RetentionPlan>()
const selectedIds = ref<number[]>([])
const committing = ref(false)

const trash = ref<TrashEntryView[]>([])
const trashTotal = ref(0)
const loadingTrash = ref(false)
const selectedTrash = ref<number[]>([])
const purging = ref(false)

const candidateIds = computed(() => (plan.value?.candidates || []).map(c => Number(c.asset_id || c.id || 0)).filter(Boolean))

async function loadPolicy() {
  await run(async () => {
    policy.value = await api<RetentionPolicy>('retention/policy')
  })
}

async function savePolicy() {
  if (savingPolicy.value) return
  if (policy.value.enabled && !policy.value.trash_dir.trim()) {
    notify('启用自动清理前必须设置同卷、已授权且位于媒体库之外的回收站目录', true)
    return
  }
  savingPolicy.value = true
  await run(async () => {
    policy.value = await put<RetentionPolicy>('retention/policy', {
      enabled: policy.value.enabled,
      max_age_days: Math.max(0, Math.floor(Number(policy.value.max_age_days) || 0)),
      max_total_gb: Math.max(0, Number(policy.value.max_total_gb) || 0),
      min_keep_count: Math.max(0, Math.floor(Number(policy.value.min_keep_count) || 0)),
      trash_dir: policy.value.trash_dir.trim(),
      purge_grace_days: Math.max(1, Math.floor(Number(policy.value.purge_grace_days) || 1)),
    })
  }, '自动清理策略已保存')
  savingPolicy.value = false
}

async function previewRetention() {
  if (previewing.value) return
  previewing.value = true
  await run(async () => {
    const sid = Number(sourceId.value) || 0
    plan.value = await post<RetentionPlan>('retention/plans', sid > 0 ? { source_id: sid } : {})
    selectedIds.value = candidateIds.value
  }, '已生成待回收文件预览，尚未移动任何文件')
  previewing.value = false
}

function toggleCandidate(id: number, checked: boolean) {
  const set = new Set(selectedIds.value)
  if (checked) set.add(id)
  else set.delete(id)
  selectedIds.value = [...set]
}

async function commitRetention() {
  if (!plan.value || committing.value) return
  const ok = await ask(
    `确定将选中的 ${selectedIds.value.length} 个视频移入回收站吗？\n\n注意：主动移入回收站会写入排除记录，阻止自动补档功能将其重新下载。`,
  )
  if (!ok) return
  committing.value = true
  await run(async () => {
    const requestId = crypto.randomUUID ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(36).slice(2)}`
    const res = await post<{ trashed: number; excluded: number; skipped: number }>(`retention/plans/${plan.value!.plan_id}/commit`, {
      request_id: requestId,
      revision: plan.value!.revision,
      asset_ids: selectedIds.value,
    })
    notify(`已移入回收站 ${res.trashed} 个，写入排除 ${res.excluded} 项，跳过 ${res.skipped} 项`)
    plan.value = undefined
    await loadTrash()
  })
  committing.value = false
}

async function loadTrash() {
  loadingTrash.value = true
  await run(async () => {
    const res = await api<{ items: TrashEntryView[]; total: number }>('trash')
    trash.value = res.items || []
    trashTotal.value = res.total || 0
    selectedTrash.value = selectedTrash.value.filter(id => trash.value.some(t => t.id === id))
  })
  loadingTrash.value = false
}

async function restoreEntry(entry: TrashEntryView, keepBoth: boolean) {
  await run(async () => {
    const res = await post<{ ok: boolean; restored_path: string }>(`trash/${entry.id}/restore`, { keep_both: keepBoth })
    notify(`已恢复至：${res.restored_path}`)
    await loadTrash()
  }, keepBoth ? '已另存恢复（未覆盖同名文件）' : '已尝试恢复原位')
}

function toggleTrash(id: number, checked: boolean) {
  const set = new Set(selectedTrash.value)
  if (checked) set.add(id)
  else set.delete(id)
  selectedTrash.value = [...set]
}

async function purgeTrash(onlySelected: boolean) {
  if (purging.value) return
  const ids = onlySelected ? selectedTrash.value : undefined
  const label = ids?.length ? `选中的 ${ids.length} 个条目` : '回收站内全部已到期/可清理条目'
  if (!await ask(`永久清空操作不可撤销！\n\n确定永久删除${label}吗？清空后才会真正释放磁盘空间。`)) return
  purging.value = true
  await run(async () => {
    const body: Record<string, unknown> = {}
    if (ids && ids.length) body.ids = ids
    const res = await post<{ purged: number; freed_bytes: number }>('trash/purge', body)
    notify(`已永久清除 ${res.purged} 项，释放 ${bytes(res.freed_bytes)}`)
    selectedTrash.value = []
    await loadTrash()
  })
  purging.value = false
}

function entryName(t: TrashEntryView) {
  return t.file_name || t.original_path.split('/').filter(Boolean).pop() || `资产 #${t.asset_id}`
}
function entrySize(t: TrashEntryView) {
  return t.size ?? t.file_size ?? 0
}

onMounted(() => {
  void loadPolicy()
  void loadTrash()
})
</script>

<template>
  <div class="stack retention-panel">
    <!-- #38 自动清理策略 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Eraser />自动清理策略</h2>
        <label class="check">
          <input v-model="policy.enabled" type="checkbox">
          <strong>启用自动回收</strong>
        </label>
      </div>

      <div class="notice warn">
        <ShieldAlert />
        <span>
          收藏、保护、正在播放和外部只读资产永不自动处理。主动回收会写入<strong>删除排除记录</strong>，防止自动补档再次下载；回收进回收站本身不释放空间。
        </span>
      </div>

      <div class="grid3-form">
        <label>最大保留天数（0 不按年龄清理）
          <input v-model.number="policy.max_age_days" type="number" min="0" step="1">
        </label>
        <label>目录容量上限（GB，0 不限）
          <input v-model.number="policy.max_total_gb" type="number" min="0" step="1">
        </label>
        <label>最少保留文件数
          <input v-model.number="policy.min_keep_count" type="number" min="0" step="1">
        </label>
        <label>回收站保留宽限天数
          <input v-model.number="policy.purge_grace_days" type="number" min="1" max="365" step="1">
        </label>
        <label class="span-2">回收站目录（须与媒体库同卷、位于媒体库目录之外）
          <input v-model.trim="policy.trash_dir" :placeholder="trashPlaceholder">
        </label>
      </div>

      <div class="row split wrap">
        <div class="row gap-8 wrap">
          <input v-model="sourceId" class="source-id-input" placeholder="订阅 ID（留空或 0 表示全部）">
        </div>
        <div class="row gap-8 wrap">
          <button type="button" :disabled="previewing" @click="previewRetention">
            {{ previewing ? '预览中…' : '预览待回收文件' }}
          </button>
          <button type="button" class="primary" :disabled="savingPolicy" @click="savePolicy">
            {{ savingPolicy ? '保存中…' : '保存清理策略' }}
          </button>
        </div>
      </div>
      <small>“预览待回收文件”默认全部条目均为候选。确认无误后再提交移入回收站，默认同次计划 30 分钟内有效。</small>
    </section>

    <!-- 回收预览 -->
    <section v-if="plan" class="panel stack plan-panel">
      <div class="panel-head">
        <h2>待回收文件预览（共 {{ plan.candidates?.length || 0 }} 项）</h2>
        <span class="pill warn">总计 {{ bytes(plan.total_bytes) }}</span>
      </div>
      <div class="row split wrap">
        <small>已勾选 {{ selectedIds.length }} / {{ candidateIds.length }} 项移入回收站</small>
        <div class="row gap-8">
          <button type="button" class="plain" @click="selectedIds = [...candidateIds]">全选</button>
          <button type="button" class="plain" @click="selectedIds = []">清空勾选</button>
          <button type="button" class="plain" @click="plan = undefined">关闭预览</button>
        </div>
      </div>
      <div class="table-wrap">
        <table class="data-table">
          <thead><tr><th style="width:40px">选</th><th>文件与路径</th><th>大小</th><th>回收原因</th></tr></thead>
          <tbody>
            <tr v-for="(c, i) in plan.candidates" :key="c.asset_id || c.id || i">
              <td>
                <input
                  type="checkbox"
                  :checked="selectedIds.includes(Number(c.asset_id || c.id))"
                  @change="toggleCandidate(Number(c.asset_id || c.id), ($event.target as HTMLInputElement).checked)"
                >
              </td>
              <td>
                <strong>{{ c.file_name || (c.path || c.file_path || '').split('/').pop() || `资产 #${c.asset_id || c.id}` }}</strong>
                <small class="mono path-line">{{ c.path || c.file_path }}</small>
              </td>
              <td class="mono">{{ bytes(c.size ?? c.file_size ?? 0) }}</td>
              <td><span class="pill warn">{{ c.reason || '超出保留策略' }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="row end">
        <button type="button" class="btn-danger" :disabled="committing || !selectedIds.length" @click="commitRetention">
          <Trash2 />{{ committing ? '正在移入回收站…' : `将选中的 ${selectedIds.length} 项移入回收站` }}
        </button>
      </div>
    </section>

    <!-- 回收站列表 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Trash2 />回收站（{{ trashTotal }} 项）</h2>
        <div class="row gap-8 wrap">
          <button type="button" class="plain" :disabled="loadingTrash" @click="loadTrash">
            <RefreshCw :class="{ spinning: loadingTrash }" />刷新
          </button>
          <button
            type="button"
            class="btn-danger"
            :disabled="purging || !selectedTrash.length"
            @click="purgeTrash(true)"
          >清空所选（{{ selectedTrash.length }}）</button>
          <button type="button" class="btn-danger" :disabled="purging || !trash.length" @click="purgeTrash(false)">
            <Eraser />永久清空全部
          </button>
        </div>
      </div>
      <small>仅永久清空后才会真正释放磁盘空间。恢复遇同名冲突时可选择“另存恢复”避免覆盖新片。</small>

      <div v-if="!trash.length && !loadingTrash" class="empty">
        <Trash2 />
        <span>回收站当前为空。</span>
      </div>

      <div v-else class="table-wrap">
        <table class="data-table">
          <thead>
            <tr><th style="width:40px">选</th><th>原文件路径</th><th>大小 / 原因</th><th>可清除时间</th><th>操作</th></tr>
          </thead>
          <tbody>
            <tr v-for="t in trash" :key="t.id">
              <td><input type="checkbox" :checked="selectedTrash.includes(t.id)" @change="toggleTrash(t.id, ($event.target as HTMLInputElement).checked)"></td>
              <td>
                <strong>{{ entryName(t) }}</strong>
                <small class="mono path-line" :title="t.original_path">{{ t.original_path }}</small>
              </td>
              <td>
                <div class="mono">{{ bytes(entrySize(t)) }}</div>
                <small class="muted">{{ t.reason || t.state }}</small>
              </td>
              <td>
                <small>{{ t.purge_after ? when(t.purge_after) : '—' }}</small>
              </td>
              <td>
                <div class="row gap-6 wrap">
                  <button type="button" class="plain" @click="restoreEntry(t, false)"><ArchiveRestore />恢复原位</button>
                  <button type="button" class="plain" @click="restoreEntry(t, true)">另存恢复</button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>

<style scoped>
.grid3-form { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
.span-2 { grid-column: span 2; }
.source-id-input { max-width: 260px; }
.table-wrap { overflow-x: auto; border-radius: var(--radius-sm); border: 0.5px solid var(--edge); }
.data-table { width: 100%; border-collapse: collapse; font-size: 13px; min-width: 620px; background: var(--panel); }
.data-table th, .data-table td { padding: 9px 11px; text-align: left; border-bottom: 0.5px solid var(--edge); vertical-align: top; }
.data-table th { background: var(--soft); color: var(--muted); font-weight: 600; font-size: 12px; }
.data-table tr:last-child td { border-bottom: none; }
.path-line { display: block; word-break: break-all; color: var(--muted); font-size: 11.5px; }
.spinning { animation: rt-spin 1s linear infinite; }
@keyframes rt-spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
@media (max-width: 800px) {
  .grid3-form { grid-template-columns: minmax(0, 1fr); }
  .span-2 { grid-column: auto; }
}
</style>
