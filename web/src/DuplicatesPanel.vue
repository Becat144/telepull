<script setup lang="ts">
import { onMounted, ref } from 'vue'
import {
  Copy, HardDrive, Link2, RefreshCw, ScanSearch, ShieldCheck, Sparkles, Trash2, TriangleAlert,
} from 'lucide-vue-next'
import { ask } from './confirm'
import { api, bytes, notify, post, put, run } from './api'
import type {
  DedupPolicy, DuplicateAssetItem, DuplicateGroupView, QualityPolicy,
} from './models'

type GroupAction = 'ignore' | 'keep_all' | 'hardlink' | 'trash'
interface PlannedAction {
  group_id: string
  action: GroupAction
  keep_asset_id?: number
  target_asset_ids?: number[]
}
interface PlanPreview {
  plan_id: string
  revision: number
  logical_bytes: number
  immediate_free_bytes: number
  eventual_free_bytes: number
  items: unknown[]
}

const kind = ref<'all' | 'exact' | 'similar' | 'hardlink'>('all')
const loading = ref(false)
const scanning = ref(false)
const savingPolicy = ref(false)
const busyGroup = ref('')

const dedup = ref<DedupPolicy>({ mode: 'notify_only', cross_account_summary: true })
const quality = ref<QualityPolicy>({
  preferred_height: 1080, preferred_codecs: ['hevc', 'h264'], required_languages: [], require_subtitle: false, auto_recycle_confirmed: false,
})
const codecsText = ref('hevc, h264')
const langsText = ref('')

const groups = ref<DuplicateGroupView[]>([])
const summary = ref({ logical_bytes: 0, physical_bytes: 0, reclaimable_bytes: 0 })
const keptMap = ref<Record<string, number>>({})
const explainMap = ref<Record<string, string>>({})
const planPreview = ref<PlanPreview>()
const planTitle = ref('')
const committing = ref(false)

const codecOptions = ['h264', 'hevc', 'av1', 'vp9']
const langOptions = [
  { value: 'zh', label: '中文' },
  { value: 'en', label: '英语' },
  { value: 'ja', label: '日语' },
  { value: 'ko', label: '韩语' },
]

function groupId(g: DuplicateGroupView) {
  return String(g.group_id || g.id || '')
}
function assetId(a: DuplicateAssetItem) {
  return Number(a.id || a.asset_id || 0)
}
function assetItems(g: DuplicateGroupView) {
  return g.assets?.length ? g.assets : (g.candidates || [])
}
function assetPath(a: DuplicateAssetItem) {
  return a.path || a.file_path || ''
}
function assetName(a: DuplicateAssetItem) {
  return a.file_name || assetPath(a).split('/').filter(Boolean).pop() || `资产 #${assetId(a)}`
}
function assetSize(a: DuplicateAssetItem) {
  return a.size ?? a.file_size ?? 0
}
function kindMeta(k: string) {
  if (k === 'exact') return { label: '内容相同', cls: 'failed' }
  if (k === 'similar') return { label: '疑似相似', cls: 'warn' }
  if (k === 'hardlink') return { label: '同一硬链接', cls: 'info' }
  return { label: k, cls: '' }
}

function isRecommended(g: DuplicateGroupView, a: DuplicateAssetItem) {
  const rec = g.preferred_asset_id || g.recommended_asset_id
  return rec != null && rec === assetId(a)
}

function chosenKeep(g: DuplicateGroupView) {
  const gid = groupId(g)
  const items = assetItems(g)
  const picked = keptMap.value[gid]
  if (picked && items.some(a => assetId(a) === picked)) return picked
  const auto = g.preferred_asset_id || g.recommended_asset_id || assetId(items[0] || ({} as DuplicateAssetItem))
  keptMap.value[gid] = auto
  return auto
}

async function loadGroups() {
  loading.value = true
  await run(async () => {
    const res = await api<{
      items: DuplicateGroupView[]
      summary?: { logical_bytes: number; physical_bytes: number; reclaimable_bytes: number }
    }>(`duplicates/groups?kind=${kind.value}`)
    groups.value = res.items || []
    summary.value = res.summary || { logical_bytes: 0, physical_bytes: 0, reclaimable_bytes: 0 }
  })
  loading.value = false
}

async function loadPolicies() {
  await run(async () => {
    const [d, q] = await Promise.all([
      api<DedupPolicy>('dedup/policy'),
      api<QualityPolicy>('duplicates/quality-policy'),
    ])
    dedup.value = d
    quality.value = q
    codecsText.value = (q.preferred_codecs || []).join(', ')
    langsText.value = (q.required_languages || []).join(', ')
  })
}

async function saveDedup() {
  if (savingPolicy.value) return
  savingPolicy.value = true
  await run(async () => {
    dedup.value = await put<DedupPolicy>('dedup/policy', { ...dedup.value })
  }, dedup.value.mode === 'hardlink' ? '已启用同卷硬链接复用策略' : '已设为仅提示去重模式')
  savingPolicy.value = false
}

function toggleCodec(c: string, checked: boolean) {
  const set = new Set(codecsText.value.split(',').map(s => s.trim()).filter(Boolean))
  if (checked) set.add(c)
  else set.delete(c)
  codecsText.value = [...set].join(', ')
}

async function saveQuality() {
  if (savingPolicy.value) return
  savingPolicy.value = true
  await run(async () => {
    const codecs = codecsText.value.split(',').map(s => s.trim().toLowerCase()).filter(Boolean)
    const langs = langsText.value.split(',').map(s => s.trim().toLowerCase()).filter(Boolean)
    quality.value = await put<QualityPolicy>('duplicates/quality-policy', {
      ...quality.value,
      preferred_height: Number(quality.value.preferred_height) || 0,
      preferred_codecs: codecs,
      required_languages: langs,
    })
    codecsText.value = (quality.value.preferred_codecs || []).join(', ')
    langsText.value = (quality.value.required_languages || []).join(', ')
  }, '高清保留策略已保存')
  savingPolicy.value = false
}

async function runSimilarityScan() {
  if (scanning.value) return
  scanning.value = true
  await run(async () => {
    const res = await post<{ job_id: string; scanned_assets: number; pairs_found: number; ffmpeg_available: boolean }>('duplicates/similarity-scan')
    if (!res.ffmpeg_available) notify('未检测到 FFmpeg，已完成基础筛查但无法抽帧比对画面相似度', true)
    else notify(`相似画面扫描已提交（任务 ${res.job_id || '完成'}），扫描资产 ${res.scanned_assets} 个，发现相似对 ${res.pairs_found} 组`)
    await loadGroups()
  })
  scanning.value = false
}

async function recommend(g: DuplicateGroupView) {
  const gid = groupId(g)
  if (busyGroup.value === gid) return
  busyGroup.value = gid
  await run(async () => {
    const res = await post<{ group_id: string; preferred_asset_id: number; explanation: string; candidates: number[] }>(`duplicates/${encodeURIComponent(gid)}/recommend`)
    if (res.preferred_asset_id) keptMap.value[gid] = res.preferred_asset_id
    g.preferred_asset_id = res.preferred_asset_id || g.preferred_asset_id
    explainMap.value[gid] = res.explanation || '已根据清晰度、编码兼容性与保护约束给出推荐。'
  })
  busyGroup.value = ''
}

async function preparePlan(g: DuplicateGroupView, action: GroupAction) {
  const gid = groupId(g)
  const items = assetItems(g)
  let keepId = action === 'keep_all' || action === 'ignore' ? undefined : chosenKeep(g)

  if (action === 'trash' && items.filter(a => assetId(a) !== keepId && !a.protected).length === 0) {
    notify('没有可安全回收的非保护副本（被保护文件不会被自动回收）', true)
    return
  }
  if (action === 'trash' || action === 'hardlink') {
    const ok = await ask(
      action === 'trash'
        ? `确定将组内未保留且未受保护的副本生成“移入回收站”预览吗？回收站仍占用空间，清空后才会释放容量。`
        : `确定将组内其他同卷副本生成“改为硬链接”预览吗？系统将确保至少保留一份健康副本。`,
    )
    if (!ok) return
  }

  const others = items.map(assetId).filter(id => id && id !== keepId)
  const planned: PlannedAction = {
    group_id: gid,
    action,
    ...(keepId ? { keep_asset_id: keepId } : {}),
    ...(others.length && (action === 'trash' || action === 'hardlink') ? { target_asset_ids: others } : {}),
  }
  const titles: Record<GroupAction, string> = {
    ignore: '忽略这组（这两部不同）',
    keep_all: '保留该组全部副本',
    hardlink: '同卷改硬链接',
    trash: '移入回收站',
  }
  planTitle.value = titles[action]
  await run(async () => {
    planPreview.value = await post<PlanPreview>('duplicates/plans', { actions: [planned] })
  })
}

async function commitPlan() {
  if (!planPreview.value || committing.value) return
  committing.value = true
  await run(async () => {
    const requestId = crypto.randomUUID ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(36).slice(2)}`
    await post(`duplicates/plans/${planPreview.value!.plan_id}/commit`, {
      request_id: requestId,
      revision: planPreview.value!.revision,
    })
    planPreview.value = undefined
    await loadGroups()
  }, '重复文件处理计划已执行完成')
  committing.value = false
}

onMounted(() => {
  void loadPolicies()
  void loadGroups()
})
</script>

<template>
  <div class="stack dup-panel">
    <!-- #21 文件哈希去重策略 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Copy />文件哈希去重策略</h2>
        <span class="pill" :class="dedup.mode === 'hardlink' ? 'completed' : ''">
          {{ dedup.mode === 'hardlink' ? '同卷硬链接复用' : '仅提示' }}
        </span>
      </div>
      <small>下载后完成校验时按大小与 SHA-256 比对本地已有文件。同一文件被重新上传仍会消耗下载流量，明确另存与网盘直传不参与自动合并。</small>

      <div class="dedup-modes">
        <button
          type="button"
          class="choice-card"
          :class="{ chosen: dedup.mode === 'notify_only' }"
          @click="dedup.mode = 'notify_only'"
        >
          <strong>仅提示</strong>
          <small>新文件正常独立保存，仅在重复管理页汇总提示，由你决定是否合并。</small>
        </button>
        <button
          type="button"
          class="choice-card"
          :class="{ chosen: dedup.mode === 'hardlink' }"
          @click="dedup.mode = 'hardlink'"
        >
          <strong>同卷硬链接复用</strong>
          <small>同卷且文件系统支持时自动复用物理文件，每条消息仍保留独立可访问路径与伴生文件。</small>
        </button>
      </div>

      <div class="row split wrap">
        <label class="check"><input v-model="dedup.cross_account_summary" type="checkbox">在汇总中展示跨账号已授权的重复统计（不跨账号改文件）</label>
        <button type="button" class="primary" :disabled="savingPolicy" @click="saveDedup">保存去重策略</button>
      </div>
    </section>

    <!-- #22 / #23 高清保留与画面相似度扫描 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><ShieldCheck />高清保留策略与相似画面扫描</h2>
        <button type="button" :disabled="scanning" @click="runSimilarityScan">
          <ScanSearch />{{ scanning ? '提交扫描中…' : '扫描相似画面视频' }}
        </button>
      </div>
      <small>相似度扫描在 10%–90% 片长抽取 9 帧计算差值哈希，仅给出候选，绝不因画面相似自动删除文件。</small>

      <div class="grid3-form">
        <label>首选分辨率
          <select v-model.number="quality.preferred_height">
            <option :value="0">不限分辨率</option>
            <option :value="2160">4K · 2160p</option>
            <option :value="1440">2K · 1440p</option>
            <option :value="1080">1080p 高清</option>
            <option :value="720">720p 标清优先小体积</option>
          </select>
        </label>
        <label>编码偏好（逗号分隔，左优先）
          <input v-model="codecsText" placeholder="hevc, h264, av1">
        </label>
        <label>必需音轨语言（逗号分隔，可留空）
          <input v-model="langsText" placeholder="zh, en">
        </label>
      </div>

      <div class="row wrap gap-16">
        <div class="row wrap gap-8">
          <small>快捷编码：</small>
          <label v-for="c in codecOptions" :key="c" class="check">
            <input
              type="checkbox"
              :checked="codecsText.toLowerCase().split(',').map(s => s.trim()).includes(c)"
              @change="toggleCodec(c, ($event.target as HTMLInputElement).checked)"
            >
            {{ c.toUpperCase() }}
          </label>
        </div>
        <label class="check"><input v-model="quality.require_subtitle" type="checkbox">优先保留带字幕版本</label>
      </div>
      <div class="row wrap gap-16">
        <small>常用语言快速填入：</small>
        <button v-for="l in langOptions" :key="l.value" type="button" class="chip-btn" @click="langsText = langsText ? (langsText.includes(l.value) ? langsText.replace(l.value, '').replace(/^,\s*|,\s*$/g, '') : langsText + ', ' + l.value) : l.value">
          + {{ l.label }} ({{ l.value }})
        </button>
      </div>

      <div class="inset row split wrap">
        <div>
          <strong>允许自动回收已确认的同片低质副本</strong>
          <div><small>受保护、独有音轨、必需字幕及不同剪辑版本永远不会被自动回收。</small></div>
        </div>
        <label class="check">
          <input v-model="quality.auto_recycle_confirmed" type="checkbox">
          允许自动回收
        </label>
      </div>

      <div class="row end">
        <button type="button" class="primary" :disabled="savingPolicy" @click="saveQuality">保存高清保留策略</button>
      </div>
    </section>

    <!-- #27 重复文件管理 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><HardDrive />重复文件管理</h2>
        <button type="button" class="plain" :disabled="loading" @click="loadGroups">
          <RefreshCw :class="{ spinning: loading }" />刷新列表
        </button>
      </div>

      <div class="nav tabs dup-tabs">
        <button type="button" :class="{ chosen: kind === 'all' }" @click="kind = 'all'; loadGroups()">全部</button>
        <button type="button" :class="{ chosen: kind === 'exact' }" @click="kind = 'exact'; loadGroups()">内容相同</button>
        <button type="button" :class="{ chosen: kind === 'similar' }" @click="kind = 'similar'; loadGroups()">疑似相似</button>
        <button type="button" :class="{ chosen: kind === 'hardlink' }" @click="kind = 'hardlink'; loadGroups()">同一硬链接</button>
      </div>

      <div class="kpi-grid dup-summary">
        <div class="kpi-card static-card">
          <div class="kpi-meta grow"><small>逻辑容量（按路径累加）</small><b class="kpi-val">{{ bytes(summary.logical_bytes) }}</b></div>
        </div>
        <div class="kpi-card static-card">
          <div class="kpi-meta grow"><small>物理占用（按卷/inode 去重）</small><b class="kpi-val">{{ bytes(summary.physical_bytes) }}</b></div>
        </div>
        <div class="kpi-card static-card">
          <div class="kpi-meta grow"><small>预计可释放空间</small><b class="kpi-val" :style="{ color: 'var(--green)' }">{{ bytes(summary.reclaimable_bytes) }}</b></div>
        </div>
      </div>
      <small>说明：同一硬链接的多条路径指向同一物理文件，回收多余路径本身释放空间为 0；移入回收站的文件在永久清空之前仍占用物理容量。</small>

      <div v-if="!groups.length && !loading" class="empty">
        <Copy />
        <span>当前分类下没有发现重复文件组。</span>
      </div>

      <div class="stack group-list">
        <article v-for="g in groups" :key="groupId(g)" class="inset stack group-card">
          <div class="row split wrap">
            <div class="row gap-8 wrap">
              <span class="pill" :class="kindMeta(g.kind).cls">{{ kindMeta(g.kind).label }}</span>
              <strong>共 {{ assetItems(g).length }} 个路径</strong>
              <small v-if="g.logical_bytes">逻辑 {{ bytes(g.logical_bytes) }}</small>
              <small v-if="g.physical_bytes">物理 {{ bytes(g.physical_bytes) }}</small>
              <small v-if="g.reclaimable_bytes" class="ok-text">可释放 {{ bytes(g.reclaimable_bytes) }}</small>
            </div>
            <button type="button" class="plain" :disabled="busyGroup === groupId(g)" @click="recommend(g)">
              <Sparkles />{{ busyGroup === groupId(g) ? '分析中…' : '智能推荐保留版' }}
            </button>
          </div>

          <div v-if="explainMap[groupId(g)] || g.explanation || g.reason" class="notice">
            <Sparkles />
            <span>{{ explainMap[groupId(g)] || g.explanation || g.reason }}</span>
          </div>

          <div class="asset-table-wrap">
            <table class="asset-table">
              <thead>
                <tr>
                  <th style="width:48px">保留</th>
                  <th>文件与路径</th>
                  <th>分辨率 / 编码</th>
                  <th>大小</th>
                  <th>音轨 / 字幕</th>
                  <th>状态</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="a in assetItems(g)"
                  :key="assetId(a)"
                  :class="{ 'row-keep': chosenKeep(g) === assetId(a) }"
                >
                  <td>
                    <input
                      type="radio"
                      :name="'keep-' + groupId(g)"
                      :checked="chosenKeep(g) === assetId(a)"
                      @change="keptMap[groupId(g)] = assetId(a)"
                    >
                  </td>
                  <td>
                    <div class="row gap-6 wrap">
                      <strong class="asset-name">{{ assetName(a) }}</strong>
                      <span v-if="isRecommended(g, a)" class="pill completed">推荐</span>
                    </div>
                    <small class="mono path-text" :title="assetPath(a)">{{ assetPath(a) || `资产 #${assetId(a)}` }}</small>
                  </td>
                  <td>
                    <span v-if="a.width || a.height" class="mono">{{ a.width || '?' }}×{{ a.height || '?' }}</span>
                    <span v-else class="muted">未知分辨率</span>
                    <div class="row wrap gap-4 mt-2">
                      <span v-if="a.codec" class="pill debug">{{ a.codec }}</span>
                      <span v-for="c in (a.codecs || [])" :key="c" class="pill debug">{{ c }}</span>
                    </div>
                  </td>
                  <td class="mono">{{ bytes(assetSize(a)) }}</td>
                  <td>
                    <small>音轨：{{ (a.languages || a.audio_languages || []).join(', ') || '未知' }}</small>
                    <div><small>字幕：{{ a.has_subtitle ? ((a.subtitle_languages || []).join(', ') || '有') : '无' }}</small></div>
                  </td>
                  <td>
                    <div class="stack tight">
                      <span v-if="a.protected" class="pill vip">已保护</span>
                      <span v-else class="pill">普通</span>
                      <small v-if="(a.hardlink_count || a.links || 1) > 1">链接数 {{ a.hardlink_count || a.links }}</small>
                      <small v-if="a.similarity" class="muted">相似 {{ Math.round(a.similarity > 1 ? a.similarity : a.similarity * 100) }}%</small>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div class="row wrap group-actions">
            <button type="button" :disabled="Boolean(busyGroup)" @click="preparePlan(g, 'ignore')">
              这两部不同（忽略）
            </button>
            <button type="button" :disabled="Boolean(busyGroup)" @click="preparePlan(g, 'keep_all')">保留全部</button>
            <button type="button" :disabled="Boolean(busyGroup)" @click="preparePlan(g, 'hardlink')">
              <Link2 />同卷改硬链接
            </button>
            <button type="button" class="btn-danger" :disabled="Boolean(busyGroup)" @click="preparePlan(g, 'trash')">
              <Trash2 />移入回收站
            </button>
          </div>
        </article>
      </div>
    </section>

    <!-- 计划预览确认 -->
    <div v-if="planPreview" class="modal-scrim" @click.self="planPreview = undefined">
    <div class="two-factor dup-modal" role="dialog" aria-modal="true" aria-label="重复文件处理计划预览">
      <div class="stack">
        <div class="modal-header">
          <h2>确认处理方案 · {{ planTitle }}</h2>
          <span class="pill active">预览未执行</span>
        </div>
        <div class="inset stack tight">
          <div class="row split"><span>涉及内容逻辑容量</span><b>{{ bytes(planPreview.logical_bytes) }}</b></div>
          <div class="row split"><span>本次立即释放空间</span><b class="ok-text">{{ bytes(planPreview.immediate_free_bytes) }}</b></div>
          <div class="row split"><span>永久清空后预计最终释放</span><b class="ok-text">{{ bytes(planPreview.eventual_free_bytes) }}</b></div>
          <div class="row split"><span>计划明细条目</span><b>{{ planPreview.items?.length || 0 }} 项</b></div>
        </div>
        <div class="notice warn">
          <TriangleAlert />
          <span>执行前系统会再次校验保留副本健康、保护状态及跨账号引用。回收站中的文件仍可随时恢复。</span>
        </div>
        <div class="modal-footer">
          <button type="button" :disabled="committing" @click="planPreview = undefined">取消</button>
          <button type="button" class="primary" :disabled="committing" @click="commitPlan">
            {{ committing ? '执行中…' : '确认执行计划' }}
          </button>
        </div>
      </div>
    </div>
    </div>
  </div>
</template>

<style scoped>
.dedup-modes { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.grid3-form { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
.chip-btn { padding: 3px 10px; font-size: 12px; border-radius: 999px; }
.dup-tabs { width: fit-content; max-width: 100%; }
.dup-summary { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.group-card { gap: 12px; }
.asset-table-wrap { overflow-x: auto; border-radius: var(--radius-sm); border: 0.5px solid var(--edge); }
.asset-table { width: 100%; border-collapse: collapse; font-size: 13px; min-width: 680px; background: var(--panel); }
.asset-table th, .asset-table td { padding: 9px 11px; text-align: left; border-bottom: 0.5px solid var(--edge); vertical-align: top; }
.asset-table th { background: var(--soft); color: var(--muted); font-weight: 600; font-size: 12px; }
.asset-table tr:last-child td { border-bottom: none; }
.row-keep { background: color-mix(in srgb, var(--solid) 6%, transparent); }
.asset-name { word-break: break-all; }
.path-text { display: block; word-break: break-all; color: var(--muted); font-size: 11.5px; max-width: 340px; }
.ok-text { color: var(--green); }
.modal-scrim {
  position: fixed; inset: 0; z-index: 120;
  background: var(--scrim-bg); backdrop-filter: blur(4px);
  display: flex; align-items: center; justify-content: center; padding: 16px;
}
.dup-modal { width: min(560px, 94vw); max-height: 90vh; overflow-y: auto; }
.spinning { animation: dup-spin 1s linear infinite; }
@keyframes dup-spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
@media (max-width: 820px) {
  .dedup-modes, .grid3-form, .dup-summary { grid-template-columns: minmax(0, 1fr); }
}
</style>
