<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  Captions, CheckCircle2, Copy, ExternalLink, Film, Image as ImageIcon,
  Link2, Play, RefreshCw, Scissors, Shield, Star, Trash2,
} from 'lucide-vue-next'
import { api, appUrl, bytes, del, duration, errorText, notify, patch, post, when } from './api'
import type {
  AssetCardView, AssetDetailView, MediaProbeStream, MediaProbeView,
  StoryboardView, SubtitleCandidateView, TranscodePreset,
} from './models'
import Drawer from './Drawer.vue'

const props = defineProps<{
  assetId: number
  initial?: Partial<AssetCardView>
}>()
const emit = defineEmits<{ close: []; updated: [asset: AssetCardView] }>()

const detail = ref<AssetDetailView>()
const loading = ref(false)
const busy = ref(false)
const probeBusy = ref(false)
const storyboard = ref<StoryboardView>()
const storyboardBusy = ref(false)
const storyboardError = ref('')
const activeFrame = ref<number>()
const transcodePreset = ref<TranscodePreset>('remux')
const transcodeBusy = ref(false)
const candidates = ref<SubtitleCandidateView[]>([])
const candidatesLoading = ref(false)
const subtitleLang = ref<Record<number, string>>({})
const subtitleBusy = ref<number>()
const videoEl = ref<HTMLVideoElement>()
const playerWrap = ref<HTMLElement>()

const streamUrl = computed(() => appUrl('api/assets/' + props.assetId + '/stream'))
const filePath = computed(() => detail.value?.final_path || detail.value?.path || '')
const fileSize = computed(() => detail.value?.file_size ?? detail.value?.size ?? 0)
const isRemote = computed(() => detail.value?.kind === 'external' && !filePath.value.startsWith('/'))

const sourceViews = computed(() => {
  const d = detail.value
  const src = (d?.source || {}) as Record<string, unknown>
  const title = (src.title as string) || d?.source_title || (src.channel_title as string) || d?.peer_key || ''
  const msgId = (src.msg_id as number) || d?.msg_id
  const link = d?.telegram_link || d?.message_link || d?.link || (src.link as string) || (src.url as string) || ''
  return { title, msgId, link }
})

function resolveMediaUrl(u?: string, fallback = '') {
  if (!u) return fallback
  if (/^https?:\/\//i.test(u) || u.startsWith('/') || u.startsWith('data:')) return u
  return appUrl(u)
}

const storyboardImg = ref('')
function setStoryboardImage(view?: StoryboardView) {
  storyboard.value = view
  storyboardImg.value = view
    ? resolveMediaUrl(view.image_url, appUrl('api/assets/' + props.assetId + '/storyboard/image'))
    : ''
}
function onStoryboardImgError() {
  const fallback = appUrl('api/assets/' + props.assetId + '/storyboard/image')
  if (storyboardImg.value !== fallback) storyboardImg.value = fallback
}

const frames = computed(() => {
  const list = storyboard.value?.frames || []
  if (list.length) return list
  const dur = detail.value?.duration_sec || 0
  if (!storyboardImg.value) return []
  return Array.from({ length: 9 }, (_, i) => ({ index: i, timestamp_sec: dur > 0 ? Math.round(dur * (i + 0.5) / 9) : 0 }))
})

async function loadDetail() {
  loading.value = true
  try {
    const res = await api<AssetDetailView>('assets/' + props.assetId)
    detail.value = { ...props.initial, ...res }
  } catch (e) {
    notify(errorText(e), true)
    if (!detail.value && props.initial) detail.value = { ...props.initial } as AssetDetailView
  } finally {
    loading.value = false
  }
}

async function loadStoryboard() {
  try {
    const res = await api<StoryboardView>('assets/' + props.assetId + '/storyboard')
    if (res && (res.image_url || res.frames?.length)) setStoryboardImage(res)
  } catch { /* 尚未生成九宫格 */ }
}

async function loadCandidates() {
  candidatesLoading.value = true
  try {
    const res = await api<{ items: SubtitleCandidateView[] }>('assets/' + props.assetId + '/subtitle-candidates')
    candidates.value = res.items || []
    for (const c of candidates.value) {
      const key = c.candidate_id || c.id
      if (subtitleLang.value[key] === undefined) subtitleLang.value[key] = c.lang || c.language || 'zh'
    }
  } catch {
    candidates.value = []
  } finally {
    candidatesLoading.value = false
  }
}

async function toggleFlag(field: 'favorite' | 'protected') {
  if (busy.value || !detail.value) return
  const next = !detail.value[field]
  busy.value = true
  try {
    const res = await patch<AssetDetailView>('assets/' + props.assetId, { [field]: next })
    detail.value = { ...detail.value, ...res, [field]: res?.[field] ?? next }
    emit('updated', detail.value)
    notify(field === 'favorite' ? (next ? '已加入收藏' : '已取消收藏') : (next ? '已设为保护资产' : '已取消保护'))
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    busy.value = false
  }
}

async function runProbe() {
  if (probeBusy.value) return
  probeBusy.value = true
  try {
    const res = await post<MediaProbeView>('assets/' + props.assetId + '/probe')
    if (detail.value) detail.value = { ...detail.value, probe: res }
    notify('已完成本地媒体参数探测')
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    probeBusy.value = false
  }
}

function formatFps(s?: MediaProbeStream | string) {
  const raw = typeof s === 'string' ? s : s?.r_frame_rate || s?.avg_frame_rate
  if (!raw) return '未知帧率'
  const parts = raw.split('/').map(Number)
  if (parts.length === 2 && parts[1] > 0 && Number.isFinite(parts[0])) return (parts[0] / parts[1]).toFixed(2) + ' fps'
  const n = Number(raw)
  return Number.isFinite(n) && n > 0 ? n.toFixed(2) + ' fps' : '未知帧率'
}

function formatBitrate(bps?: number) {
  if (!bps || bps <= 0) return ''
  return bps >= 1_000_000 ? (bps / 1_000_000).toFixed(2) + ' Mbps' : (bps / 1000).toFixed(0) + ' kbps'
}

const probeVideoStreams = computed(() => {
  const p = detail.value?.probe
  if (!p) return []
  if (p.streams?.length) return p.streams.filter(s => s.codec_type === 'video')
  return p.video ? [p.video] : []
})
const probeAudioStreams = computed(() => {
  const p = detail.value?.probe
  if (!p) return []
  if (p.streams?.length) return p.streams.filter(s => s.codec_type === 'audio')
  return p.audio || []
})
const probeSubtitleStreams = computed(() => {
  const p = detail.value?.probe
  if (!p?.streams?.length) return []
  return p.streams.filter(s => s.codec_type === 'subtitle')
})
const probeDuration = computed(() => {
  const p = detail.value?.probe
  if (!p) return 0
  return p.duration_sec || (p.duration_ms ? p.duration_ms / 1000 : 0)
})

async function generateStoryboard() {
  if (storyboardBusy.value) return
  storyboardBusy.value = true
  storyboardError.value = ''
  try {
    const res = await post<StoryboardView>('assets/' + props.assetId + '/storyboard')
    setStoryboardImage(res)
    notify('九宫格预览已生成，点击任意格子可跳转播放')
  } catch (e) {
    storyboardError.value = errorText(e)
    notify(storyboardError.value, true)
  } finally {
    storyboardBusy.value = false
  }
}

function seekTo(sec: number, idx: number) {
  activeFrame.value = idx
  const el = videoEl.value
  if (!el) {
    notify('当前资产暂无可播放的本地视频流', true)
    return
  }
  el.currentTime = Math.max(0, sec)
  void el.play().catch(() => { /* 浏览器自动播放策略 */ })
  playerWrap.value?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
}

async function startTranscode() {
  if (transcodeBusy.value) return
  transcodeBusy.value = true
  try {
    const res = await post<{ job_id: string; derivative_id: number; status: string }>(
      'assets/' + props.assetId + '/transcodes',
      { preset: transcodePreset.value },
    )
    notify('转码任务已启动（' + (res.status || '排队中') + '）')
    window.setTimeout(() => { void loadDetail() }, 1200)
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    transcodeBusy.value = false
  }
}

const presetLabels: Record<string, string> = {
  remux: '仅换封装 MP4',
  h264_compat: 'H.264 兼容版',
  hevc_save: 'HEVC 省空间版',
}

const derivativeList = computed(() => {
  const list = detail.value?.derivatives || []
  return list.filter(d => d.kind === 'transcode' || d.preset || presetLabels[d.kind])
})

async function attachSubtitle(c: SubtitleCandidateView) {
  const key = c.candidate_id || c.id
  subtitleBusy.value = key
  try {
    await post('assets/' + props.assetId + '/subtitles', { candidate_id: key, lang: subtitleLang.value[key] || c.lang || 'zh' })
    notify('字幕已关联并写入视频同目录')
    await Promise.all([loadDetail(), loadCandidates()])
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    subtitleBusy.value = undefined
  }
}

const attachedSubtitles = computed(() => {
  const map = new Map<number, SubtitleCandidateView>()
  for (const s of detail.value?.subtitles || []) if (s.attached || s.local_path) map.set(s.id || s.candidate_id || 0, s)
  for (const c of candidates.value) if (c.attached) map.set(c.candidate_id || c.id, c)
  return [...map.values()].filter(s => (s.id || s.candidate_id))
})

async function detachSubtitle(s: SubtitleCandidateView) {
  const subId = s.id || s.candidate_id
  subtitleBusy.value = subId
  try {
    await del('assets/' + props.assetId + '/subtitles/' + subId)
    notify('已解除字幕关联')
    await Promise.all([loadDetail(), loadCandidates()])
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    subtitleBusy.value = undefined
  }
}

async function copyText(text: string, label: string) {
  try {
    await navigator.clipboard.writeText(text)
    notify(label + '已复制')
  } catch {
    notify(text)
  }
}

onMounted(async () => {
  detail.value = props.initial ? ({ ...props.initial } as AssetDetailView) : undefined
  await Promise.all([loadDetail(), loadStoryboard(), loadCandidates()])
  try {
    const policy = await api<{ preset?: TranscodePreset }>('transcode-policy')
    if (policy.preset) transcodePreset.value = policy.preset
  } catch { /* 默认 remux */ }
})
</script>

<template>
  <Drawer :title="detail?.title || detail?.file_name || '视频详情与预览'" @close="emit('close')">
    <div class="asset-detail stack">
      <div ref="playerWrap" class="player-wrap">
        <video
          ref="videoEl"
          class="video-player"
          controls
          preload="metadata"
          :src="streamUrl"
          playsinline
        />
        <div v-if="isRemote" class="notice warn remote-tip">
          该资产标记为外部/云端文件，若本地流不可用请通过来源链接访问。
        </div>
      </div>

      <div class="row split gap-8 flex-wrap">
        <div class="row gap-8">
          <button type="button" :class="{ primary: detail?.favorite }" :disabled="busy" @click="toggleFlag('favorite')">
            <Star />{{ detail?.favorite ? '已收藏' : '收藏' }}
          </button>
          <button type="button" :class="{ primary: detail?.protected }" :disabled="busy" @click="toggleFlag('protected')">
            <Shield />{{ detail?.protected ? '已保护（防清理）' : '设为保护' }}
          </button>
        </div>
        <div class="row gap-8">
          <a v-if="sourceViews.link" class="button" :href="sourceViews.link" target="_blank" rel="noopener noreferrer">
            <Link2 />原消息<ExternalLink />
          </a>
          <button type="button" :disabled="loading" @click="loadDetail"><RefreshCw />刷新</button>
        </div>
      </div>

      <section class="inset stack tight detail-section">
        <div class="row split">
          <strong><Film class="inline-icon" />来源与归档</strong>
          <small>ID #{{ assetId }}</small>
        </div>
        <div class="kv-grid">
          <span>订阅来源</span><b>{{ sourceViews.title || '外部导入 / 未关联' }}</b>
          <span v-if="sourceViews.msgId">消息编号</span><b>#{{ sourceViews.msgId }}</b>
          <span>文件大小</span><b>{{ bytes(fileSize) }}</b>
          <span>入库时间</span><b>{{ when(detail?.completed_at || detail?.created_at) }}</b>
          <span>SHA-256</span><b class="mono small-hash">{{ detail?.sha256 || '未记录' }}</b>
        </div>
        <div v-if="filePath" class="row">
          <code class="path-line grow">{{ filePath }}</code>
          <button type="button" class="plain link" @click="copyText(filePath, '路径')"><Copy />复制</button>
        </div>
        <p v-if="detail?.caption" class="caption-text">{{ detail.caption }}</p>
      </section>

      <section class="inset stack tight detail-section">
        <div class="row split">
          <strong><Scissors class="inline-icon" />媒体技术参数</strong>
          <button type="button" :disabled="probeBusy" @click="runProbe">
            <RefreshCw />{{ probeBusy ? '探测中…' : (detail?.probe ? '重新实测探测' : 'ffprobe 实测') }}
          </button>
        </div>
        <div class="grid2">
          <div class="probe-box">
            <small class="muted">来源声明（下载前）</small>
            <p>分辨率：{{ detail?.width && detail?.height ? detail.width + ' × ' + detail.height : '未知' }}</p>
            <p>时长：{{ detail?.duration_sec ? duration(detail.duration_sec) : '未知' }}</p>
            <p>编码：{{ detail?.codec || '未知' }} · 容器：{{ detail?.mime_type || '未知' }}</p>
          </div>
          <div class="probe-box">
            <small class="muted">本地实测（ffprobe）</small>
            <template v-if="detail?.probe && detail.probe.status !== 'failed' && !detail.probe.error">
              <p>封装：{{ detail.probe.format_long_name || detail.probe.format || detail.probe.format_name || '未知' }}</p>
              <p>时长：{{ probeDuration ? duration(probeDuration) : '未知' }} · 总码率：{{ formatBitrate(detail.probe.bit_rate) || '未知' }}</p>
            </template>
            <p v-else class="muted">{{ detail?.probe?.error || '尚未执行本地探测' }}</p>
          </div>
        </div>
        <div v-if="probeVideoStreams.length" class="stream-list stack tight">
          <small class="muted">视频流（{{ probeVideoStreams.length }}）</small>
          <div v-for="s in probeVideoStreams" :key="'v' + s.index" class="row gap-8 flex-wrap stream-row">
            <span class="pill completed">#{{ s.index }} {{ (s.codec_name || '').toUpperCase() }}</span>
            <span>{{ s.width }}×{{ s.height }}</span>
            <span>{{ formatFps(s) }}</span>
            <span v-if="s.pix_fmt">{{ s.pix_fmt }}</span>
            <span v-if="s.bit_rate">{{ formatBitrate(s.bit_rate) }}</span>
          </div>
        </div>
        <div v-if="probeAudioStreams.length" class="stream-list stack tight">
          <small class="muted">音轨（{{ probeAudioStreams.length }}）</small>
          <div v-for="s in probeAudioStreams" :key="'a' + s.index" class="row gap-8 flex-wrap stream-row">
            <span class="pill">#{{ s.index }} {{ (s.codec_name || '').toUpperCase() }}</span>
            <span v-if="s.language || s.tags?.language">{{ s.language || s.tags?.language }}</span>
            <span v-if="s.channels">{{ s.channels }} 声道</span>
            <span v-if="s.sample_rate">{{ s.sample_rate }} Hz</span>
            <span v-if="s.bit_rate">{{ formatBitrate(s.bit_rate) }}</span>
            <span v-if="s.title || s.tags?.title" class="muted">{{ s.title || s.tags?.title }}</span>
          </div>
        </div>
        <div v-if="probeSubtitleStreams.length" class="stream-list stack tight">
          <small class="muted">内嵌字幕流（{{ probeSubtitleStreams.length }}）</small>
          <div v-for="s in probeSubtitleStreams" :key="'s' + s.index" class="row gap-8 flex-wrap stream-row">
            <span class="pill">{{ (s.codec_name || '字幕').toUpperCase() }}</span>
            <span v-if="s.language || s.tags?.language">{{ s.language || s.tags?.language }}</span>
            <span v-if="s.title || s.tags?.title" class="muted">{{ s.title || s.tags?.title }}</span>
          </div>
        </div>
      </section>

      <section class="inset stack tight detail-section">
        <div class="row split">
          <strong><ImageIcon class="inline-icon" />九宫格多帧预览</strong>
          <button type="button" :disabled="storyboardBusy" @click="generateStoryboard">
            <ImageIcon />{{ storyboardBusy ? '正在生成截图…' : (storyboardImg ? '重新生成九宫格' : '生成九宫格预览') }}
          </button>
        </div>
        <small class="muted">点击任意画面格即可跳转到播放器对应时间点。</small>
        <small v-if="storyboardError" class="danger">{{ storyboardError }}</small>
        <div v-if="storyboardImg" class="storyboard-wrap">
          <img :src="storyboardImg" alt="视频九宫格预览" loading="lazy" @error="onStoryboardImgError">
          <div class="storyboard-grid">
            <button
              v-for="f in frames.slice(0, 9)"
              :key="f.index"
              type="button"
              class="storyboard-cell"
              :class="{ active: activeFrame === f.index }"
              :aria-label="'跳转到 ' + duration(f.timestamp_sec)"
              :title="'跳转到 ' + duration(f.timestamp_sec)"
              @click="seekTo(f.timestamp_sec, f.index)"
            >
              <span class="frame-time"><Play />{{ duration(f.timestamp_sec) }}</span>
            </button>
          </div>
        </div>
        <div v-else class="empty storyboard-empty">
          <ImageIcon />
          <span>还没有生成九宫格截图</span>
        </div>
      </section>

      <section class="inset stack tight detail-section">
        <div class="row split">
          <strong><Scissors class="inline-icon" />转码与兼容转换</strong>
        </div>
        <div class="row gap-8 transcode-row">
          <select v-model="transcodePreset" aria-label="转码预设" class="grow">
            <option value="remux">仅换封装 MP4（无重编码，最快）</option>
            <option value="h264_compat">H.264 兼容版（老设备通用）</option>
            <option value="hevc_save">HEVC 省空间版（高压缩）</option>
          </select>
          <button type="button" class="primary" :disabled="transcodeBusy" @click="startTranscode">
            <Scissors />{{ transcodeBusy ? '提交中…' : '启动转码' }}
          </button>
        </div>
        <div v-if="derivativeList.length" class="stack tight derivative-list">
          <small class="muted">衍生文件 / 转码产物</small>
          <div v-for="d in derivativeList" :key="d.id" class="row split derivative-item">
            <div class="grow">
              <strong>{{ presetLabels[d.preset || d.kind] || d.kind }}</strong>
              <small class="mono path-line">{{ d.relative_path || d.path || '#' + d.id }}</small>
            </div>
            <span v-if="d.size" class="muted">{{ bytes(d.size) }}</span>
            <span class="pill" :class="['done', 'completed', 'ready', 'success'].includes(d.status || '') ? 'completed' : 'active'">
              {{ d.status || '生成中' }}
            </span>
          </div>
        </div>
      </section>

      <section class="inset stack tight detail-section">
        <div class="row split">
          <strong><Captions class="inline-icon" />字幕关联</strong>
          <button type="button" class="plain link" :disabled="candidatesLoading" @click="loadCandidates">
            <RefreshCw />{{ candidatesLoading ? '查找中…' : '刷新候选' }}
          </button>
        </div>
        <div v-if="attachedSubtitles.length" class="stack tight">
          <small class="muted">已写入 / 已关联字幕</small>
          <div v-for="s in attachedSubtitles" :key="'att' + (s.id || s.candidate_id)" class="row split subtitle-row">
            <span class="grow clip">{{ s.file_name || s.local_path || '字幕 #' + (s.id || s.candidate_id) }}<small v-if="s.lang">（{{ s.lang }}）</small></span>
            <button type="button" class="btn-danger small-btn" :disabled="subtitleBusy === (s.id || s.candidate_id)" @click="detachSubtitle(s)">
              <Trash2 />解除
            </button>
          </div>
        </div>
        <div v-if="candidates.filter(x => !x.attached).length" class="stack tight">
          <small class="muted">候选字幕（来自相邻消息或合集）</small>
          <div v-for="c in candidates.filter(x => !x.attached)" :key="'cand' + (c.candidate_id || c.id)" class="subtitle-candidate stack tight">
            <div class="row split gap-8">
              <strong class="clip grow">{{ c.file_name || c.stem || ('候选 #' + (c.candidate_id || c.id)) }}</strong>
              <span class="pill">{{ c.lang || c.language || '默认语言' }}</span>
            </div>
            <small class="muted">
              匹配依据：{{ c.match_basis || c.reason || (c.score != null ? '匹配分 ' + Math.round(c.score) : '同组/同来源候选') }}
              <template v-if="c.size"> · {{ bytes(c.size) }}</template>
            </small>
            <div class="row gap-8">
              <input v-model="subtitleLang[c.candidate_id || c.id]" class="lang-input" placeholder="语言代码，如 zh / en" aria-label="字幕语言代码">
              <button type="button" :disabled="subtitleBusy === (c.candidate_id || c.id)" @click="attachSubtitle(c)">
                <CheckCircle2 />关联写入字幕
              </button>
            </div>
          </div>
        </div>
        <p v-else-if="!candidatesLoading && !attachedSubtitles.length" class="muted">暂未找到匹配的外挂字幕候选。</p>
      </section>
    </div>
  </Drawer>
</template>

<style scoped>
.asset-detail { gap: 14px }
.player-wrap { border-radius: var(--radius-md); overflow: hidden; background: #000; border: 0.5px solid var(--edge) }
.video-player { display: block; width: 100%; max-height: 340px; aspect-ratio: 16 / 9; background: #000 }
.remote-tip { border-radius: 0; border: none }
.inline-icon { width: 15px; height: 15px; vertical-align: -3px; margin-right: 6px }
.kv-grid { display: grid; grid-template-columns: auto 1fr; gap: 4px 14px; font-size: 12.5px }
.kv-grid > span { color: var(--muted) }
.small-hash { font-size: 11px; word-break: break-all; font-weight: 400 }
.caption-text { margin: 4px 0 0; white-space: pre-wrap; word-break: break-word; font-size: 12.5px }
.probe-box { background: var(--panel); border: 0.5px solid var(--edge); border-radius: var(--radius-sm); padding: 8px 10px }
.probe-box p { margin: 3px 0 0; font-size: 12px }
.stream-row { font-size: 12px }
.storyboard-wrap { position: relative; border-radius: var(--radius-sm); overflow: hidden; background: #000; line-height: 0 }
.storyboard-wrap img { display: block; width: 100%; height: auto }
.storyboard-grid {
  position: absolute;
  inset: 0;
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  grid-template-rows: repeat(3, 1fr);
}
.storyboard-cell {
  background: transparent;
  border: 1px solid rgba(255, 255, 255, 0.18);
  border-radius: 0;
  box-shadow: none;
  min-height: 0;
  padding: 4px;
  position: relative;
  display: flex;
  align-items: flex-end;
  justify-content: flex-end;
}
.storyboard-cell:hover, .storyboard-cell:focus-visible, .storyboard-cell.active {
  background: rgba(0, 113, 227, 0.18);
  outline: 2px solid #fff;
  outline-offset: -2px;
}
.frame-time {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  background: rgba(0, 0, 0, 0.68);
  color: #fff;
  font-size: 10.5px;
  padding: 2px 5px;
  border-radius: 5px;
  line-height: 1.3;
  opacity: 0.85;
}
.frame-time :deep(svg) { width: 10px; height: 10px }
.storyboard-cell:hover .frame-time { opacity: 1 }
.storyboard-empty { padding: 18px; min-height: 0 }
.storyboard-empty > svg { width: 26px; height: 26px }
.transcode-row select { min-width: 0 }
.derivative-item { padding: 6px 0; border-bottom: 0.5px solid var(--edge); gap: 8px }
.derivative-item small { display: block }
.subtitle-row, .subtitle-candidate { padding: 6px 0; border-bottom: 0.5px solid var(--edge) }
.lang-input { width: 140px; flex: none }
.small-btn { min-height: 28px; padding: 3px 9px; font-size: 12px }
</style>
