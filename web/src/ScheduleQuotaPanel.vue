<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  CalendarClock, Clock, Download, Gauge, Plus, RefreshCw, SlidersHorizontal, Sparkles, Trash2,
} from 'lucide-vue-next'
import { api, bytes, notify, profileId, put, rate, run, when } from './api'
import { currentProfile } from './api'
import type {
  AdaptiveConcurrencyConfig, BandwidthStatus, EffectiveSchedule,
  QuotaConfig, QuotaUsage, ScheduleConfig, ScheduleMode, ScheduleSlot, TranscodePolicy,
} from './models'

interface SlotRow {
  key: number
  weekday: number
  startText: string
  endText: string
  mode: ScheduleMode
  limitText: string
  maxMibText: string
}

const weekdays = [
  { value: 1, label: '周一' },
  { value: 2, label: '周二' },
  { value: 3, label: '周三' },
  { value: 4, label: '周四' },
  { value: 5, label: '周五' },
  { value: 6, label: '周六' },
  { value: 0, label: '周日' },
]
const weekdayLabel = (v: number) => weekdays.find(w => w.value === v)?.label || `星期${v}`

const timezonePresets = [
  'Local', 'Asia/Shanghai', 'Asia/Hong_Kong', 'Asia/Taipei', 'Asia/Tokyo',
  'Asia/Singapore', 'UTC', 'America/Los_Angeles', 'America/New_York', 'Europe/London',
]

const loading = ref(true)
const saving = ref<Record<string, boolean>>({})

const schedule = ref<ScheduleConfig>({ enabled: false, timezone: 'Asia/Shanghai', slots: [] })
const slotRows = ref<SlotRow[]>([])
const effective = ref<EffectiveSchedule>()
let rowKey = 1

const globalBw = ref<BandwidthStatus>({ global_max_bps: 0 })
const globalMib = ref('0')
const acctBw = ref<BandwidthStatus>({ global_max_bps: 0 })
const acctMib = ref('0')
const isMainProfile = profileId === 'main'
const activeNodeLabel = computed(() => currentProfile.value?.name || (isMainProfile ? '主实例' : '当前账号'))

const quota = ref<QuotaConfig>({ enabled: false, max_files_per_day: 0, max_bytes_per_day: 0 })
const quotaMaxGib = ref('0')
const quotaUsage = ref<QuotaUsage>()

const adaptive = ref<AdaptiveConcurrencyConfig>({
  enabled: false, min_limit: 1, max_limit: 4, current_limit: 0, next_recommended: 0, reason: '', next_evaluation_at: 0,
})

const transcode = ref<TranscodePolicy>({
  enabled: false, preset: 'h264_compat', schedule_only: true, allow_sw_fallback: true, keep_original: true,
})

function minToText(m: number) {
  const clamped = Math.max(0, Math.min(1440, Math.round(m)))
  const h = Math.floor(clamped / 60)
  const mm = clamped % 60
  return `${String(h).padStart(2, '0')}:${String(mm).padStart(2, '0')}`
}
function textToMin(text: string) {
  const match = /^(\d{1,2}):(\d{2})$/.exec(text.trim())
  if (!match) return NaN
  const h = Number(match[1])
  const m = Number(match[2])
  if (h < 0 || h > 24 || m < 0 || m > 59 || (h === 24 && m !== 0)) return NaN
  return h * 60 + m
}
function bpsToMib(bps = 0) {
  return bps > 0 ? String(Number((bps / 1048576).toFixed(3))) : '0'
}
function mibToBps(text: string) {
  const val = Number(text)
  if (!Number.isFinite(val) || val < 0) throw new Error('带宽上限必须是非负数字（MiB/s）')
  return Math.round(val * 1048576)
}

function fromSlot(slot: ScheduleSlot): SlotRow {
  return {
    key: rowKey++,
    weekday: slot.weekday,
    startText: minToText(slot.start_min),
    endText: minToText(slot.end_min === 1440 ? 1440 : slot.end_min),
    mode: slot.mode,
    limitText: slot.limit && slot.limit > 0 ? String(slot.limit) : '',
    maxMibText: slot.max_bps && slot.max_bps > 0 ? String(Number((slot.max_bps / 1048576).toFixed(3))) : '',
  }
}

function rowsToSlots(): ScheduleSlot[] {
  const result: ScheduleSlot[] = []
  for (const row of slotRows.value) {
    const start = textToMin(row.startText)
    const end = textToMin(row.endText)
    if (!Number.isFinite(start) || !Number.isFinite(end)) {
      throw new Error(`${weekdayLabel(row.weekday)} 的时间格式无效，请使用 HH:MM`)
    }
    if (start === end) throw new Error(`${weekdayLabel(row.weekday)} 的起止时间不能相同（如需全天请设为 00:00 至 24:00）`)
    const limit = row.limitText.trim() ? Number(row.limitText) : undefined
    if (limit !== undefined && (!Number.isInteger(limit) || limit < 1)) {
      throw new Error(`${weekdayLabel(row.weekday)} 的限速并发数必须是正整数`)
    }
    const maxBps = row.maxMibText.trim() ? mibToBps(row.maxMibText) : undefined
    if (maxBps === undefined && row.maxMibText.trim()) throw new Error('限速带宽无效')

    const base = { mode: row.mode, ...(limit ? { limit } : {}), ...(maxBps ? { max_bps: maxBps } : {}) }
    if (end > start) {
      result.push({ weekday: row.weekday, start_min: start, end_min: end, ...base })
    } else {
      // 跨午夜自动拆分为当天尾段与次日头段
      result.push({ weekday: row.weekday, start_min: start, end_min: 1440, ...base })
      const nextDay = (row.weekday + 1) % 7
      result.push({ weekday: nextDay, start_min: 0, end_min: end, ...base })
    }
  }
  // 检测同星期区间重叠，提前给出友好提示
  for (const wd of weekdays.map(w => w.value)) {
    const spans = result.filter(s => s.weekday === wd).sort((a, b) => a.start_min - b.start_min)
    for (let i = 1; i < spans.length; i++) {
      if (spans[i].start_min < spans[i - 1].end_min) {
        throw new Error(`${weekdayLabel(wd)} 存在重叠时段（${minToText(spans[i - 1].start_min)}–${minToText(spans[i - 1].end_min)} 与 ${minToText(spans[i].start_min)}–${minToText(spans[i].end_min)}），请调整后再保存`)
      }
    }
  }
  return result
}

function addSlot(weekday = 1) {
  slotRows.value.push({
    key: rowKey++, weekday, startText: '22:00', endText: '07:00', mode: 'limited', limitText: '', maxMibText: '10',
  })
}

function copyWeekdayToAll(sourceWeekday: number) {
  const source = slotRows.value.filter(r => r.weekday === sourceWeekday)
  if (!source.length) {
    notify('该星期暂无可复制的时段', true)
    return
  }
  const others = slotRows.value.filter(r => r.weekday !== sourceWeekday)
  const copied: SlotRow[] = []
  for (const wd of weekdays.map(w => w.value)) {
    for (const s of source) copied.push({ ...s, key: rowKey++, weekday: wd })
  }
  slotRows.value = [...others, ...copied]
  notify('已将该星期的时段应用到整周')
}

const modeLabel = (mode?: ScheduleMode) => mode === 'full' ? '全速下载' : mode === 'limited' ? '限速模式' : mode === 'paused' ? '停止领取' : '常规设置'
const modePill = (mode?: ScheduleMode) => mode === 'full' ? 'completed' : mode === 'limited' ? 'warn' : mode === 'paused' ? 'failed' : ''

const quotaFilePct = computed(() => {
  const u = quotaUsage.value
  if (!u || !u.max_files) return 0
  return Math.min(100, Math.round((((u.settled_files || 0) + (u.reserved_files || 0)) / u.max_files) * 100))
})
const quotaBytePct = computed(() => {
  const u = quotaUsage.value
  if (!u || !u.max_bytes) return 0
  return Math.min(100, Math.round((((u.settled_bytes || 0) + (u.reserved_bytes || 0)) / u.max_bytes) * 100))
})

async function loadAll(silent = false) {
  const work = async () => {
    const [sch, eff, gbw, abw, q, qu, ad, tc] = await Promise.all([
      api<ScheduleConfig>('schedule'),
      api<EffectiveSchedule>('schedule/effective'),
      api<BandwidthStatus>('profiles/bandwidth'),
      api<BandwidthStatus>('bandwidth'),
      api<QuotaConfig>('quota'),
      api<QuotaUsage>('quota/usage'),
      api<AdaptiveConcurrencyConfig>('adaptive-concurrency'),
      api<TranscodePolicy>('transcode-policy'),
    ])
    schedule.value = { ...sch, slots: sch.slots || [] }
    slotRows.value = (sch.slots || []).map(fromSlot)
    effective.value = eff
    globalBw.value = gbw
    globalMib.value = bpsToMib(gbw.global_max_bps)
    acctBw.value = abw
    acctMib.value = bpsToMib(abw.account_max_bps || 0)
    quota.value = q
    quotaMaxGib.value = q.max_bytes_per_day > 0 ? String(Number((q.max_bytes_per_day / 1073741824).toFixed(3))) : '0'
    quotaUsage.value = qu
    adaptive.value = ad
    transcode.value = tc
  }
  if (silent) {
    try { await work() } catch { /* 静默轮询失败不打扰用户 */ }
  } else {
    loading.value = true
    await run(work)
    loading.value = false
  }
}

async function refreshLiveStatus() {
  await run(async () => {
    const [eff, abw, qu, ad] = await Promise.all([
      api<EffectiveSchedule>('schedule/effective'),
      api<BandwidthStatus>('bandwidth'),
      api<QuotaUsage>('quota/usage'),
      api<AdaptiveConcurrencyConfig>('adaptive-concurrency'),
    ])
    effective.value = eff
    acctBw.value = abw
    quotaUsage.value = qu
    adaptive.value = ad
  }, '实时状态已刷新')
}

async function saveSchedule() {
  if (saving.value.schedule) return
  saving.value.schedule = true
  await run(async () => {
    const payload: ScheduleConfig = {
      enabled: schedule.value.enabled,
      timezone: schedule.value.timezone.trim() || 'Asia/Shanghai',
      slots: rowsToSlots(),
    }
    const saved = await put<ScheduleConfig>('schedule', payload)
    schedule.value = saved
    slotRows.value = (saved.slots || []).map(fromSlot)
    effective.value = await api<EffectiveSchedule>('schedule/effective')
  }, '分时段下载计划已保存并立即生效')
  saving.value.schedule = false
}

async function saveBandwidth() {
  if (saving.value.bandwidth) return
  saving.value.bandwidth = true
  await run(async () => {
    if (isMainProfile) {
      const globalBps = mibToBps(globalMib.value)
      await put('profiles/bandwidth', { global_max_bps: globalBps })
      globalBw.value = { ...globalBw.value, global_max_bps: globalBps }
    }
    const accountBps = mibToBps(acctMib.value)
    const updated = await put<BandwidthStatus>('bandwidth', { account_max_bps: accountBps })
    acctBw.value = updated
    acctMib.value = bpsToMib(updated.account_max_bps || accountBps)
    const eff = await api<EffectiveSchedule>('schedule/effective')
    effective.value = eff
  }, isMainProfile ? '实例与账号带宽上限已保存' : '账号带宽上限已保存')
  saving.value.bandwidth = false
}

async function saveQuota() {
  if (saving.value.quota) return
  saving.value.quota = true
  await run(async () => {
    const maxFiles = Math.max(0, Math.floor(Number(quota.value.max_files_per_day) || 0))
    const gib = Number(quotaMaxGib.value)
    if (!Number.isFinite(gib) || gib < 0) throw new Error('每日容量额度必须是非负数字（GiB）')
    quota.value = await put<QuotaConfig>('quota', {
      enabled: quota.value.enabled,
      max_files_per_day: maxFiles,
      max_bytes_per_day: Math.round(gib * 1073741824),
    })
    quotaMaxGib.value = quota.value.max_bytes_per_day > 0 ? String(Number((quota.value.max_bytes_per_day / 1073741824).toFixed(3))) : '0'
    quotaUsage.value = await api<QuotaUsage>('quota/usage')
  }, '每日下载额度已保存')
  saving.value.quota = false
}

async function saveAdaptive() {
  if (saving.value.adaptive) return
  saving.value.adaptive = true
  await run(async () => {
    const min = Math.floor(Number(adaptive.value.min_limit))
    const max = Math.floor(Number(adaptive.value.max_limit))
    if (!(min >= 1 && max >= min)) throw new Error('并发上下限无效：需满足 1 ≤ 下限 ≤ 上限')
    adaptive.value = await put<AdaptiveConcurrencyConfig>('adaptive-concurrency', {
      enabled: adaptive.value.enabled, min_limit: min, max_limit: max,
    })
  }, '智能并发调节设置已保存')
  saving.value.adaptive = false
}

async function saveTranscode() {
  if (saving.value.transcode) return
  saving.value.transcode = true
  await run(async () => {
    transcode.value = await put<TranscodePolicy>('transcode-policy', { ...transcode.value })
  }, '自动转码策略已保存')
  saving.value.transcode = false
}

function pickTimezone(tz: string) {
  schedule.value.timezone = tz
}

onMounted(() => { void loadAll() })

defineExpose({ reload: loadAll })
</script>

<template>
  <div class="stack sched-panel">
    <div class="row split wrap">
      <small>调度、限速、额度与后处理策略独立保存，保存后立即对新领取的批次生效。</small>
      <div class="row gap-8">
        <button type="button" class="plain" :disabled="loading" @click="loadAll()">
          <RefreshCw :class="{ spinning: loading }" />重新加载
        </button>
        <button type="button" class="plain" @click="refreshLiveStatus">刷新实时状态</button>
      </div>
    </div>

    <!-- #01 分时段下载 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><CalendarClock />分时段下载计划</h2>
        <label class="check">
          <input v-model="schedule.enabled" type="checkbox">
          <strong>启用分时段计划</strong>
        </label>
      </div>

      <div v-if="effective" class="inset row split wrap gap-10">
        <div class="row gap-8 wrap">
          <span class="pill" :class="modePill(effective.mode)">当前：{{ modeLabel(effective.mode) }}</span>
          <small>当前并发参考 <b>{{ effective.effective_limit || '常规' }}</b></small>
          <small>当前时段限速 <b>{{ effective.effective_bps ? rate(effective.effective_bps) : '不限' }}</b></small>
        </div>
        <div class="row gap-12 wrap">
          <small v-if="effective.next_change_at">下次变更：<b>{{ when(effective.next_change_at) }}</b></small>
          <span v-if="effective.pause_reason || effective.manual_paused" class="pill warn">
            {{ effective.pause_reason || (effective.manual_paused ? '处于手动暂停状态，计划不会自动恢复' : '') }}
          </span>
        </div>
      </div>
      <small v-if="effective">计划时区当前时间：{{ effective.now_local }} · 时区 {{ effective.timezone }}</small>

      <div class="grid2">
        <label>计划时区（IANA 时区名）
          <input v-model.trim="schedule.timezone" list="sched-tz-list" placeholder="Asia/Shanghai">
        </label>
        <div class="stack tight">
          <small>快捷时区</small>
          <div class="row wrap gap-6">
            <button
              v-for="tz in timezonePresets"
              :key="tz"
              type="button"
              class="tz-chip"
              :class="{ primary: schedule.timezone === tz }"
              @click="pickTimezone(tz)"
            >{{ tz }}</button>
          </div>
        </div>
      </div>
      <datalist id="sched-tz-list">
        <option v-for="tz in timezonePresets" :key="tz" :value="tz" />
      </datalist>

      <div class="stack tight">
        <div class="row split wrap">
          <strong>每周时段表（空白时段默认全速沿用常规设置，支持跨午夜自动拆分）</strong>
          <button type="button" class="plain" @click="addSlot(1)"><Plus />新增时段</button>
        </div>

        <div v-if="!slotRows.length" class="empty compact-empty">
          <Clock />
          <span>尚未配置专属时段，所有时间均按常规全速下载。</span>
        </div>

        <div v-else class="slot-list">
          <div v-for="row in slotRows" :key="row.key" class="slot-row inset">
            <select v-model.number="row.weekday" aria-label="星期">
              <option v-for="wd in weekdays" :key="wd.value" :value="wd.value">{{ wd.label }}</option>
            </select>
            <div class="row flex-nowrap time-range">
              <input v-model="row.startText" type="time" aria-label="开始时间">
              <span class="muted">至</span>
              <input v-model="row.endText" type="time" aria-label="结束时间">
            </div>
            <select v-model="row.mode" aria-label="下载模式">
              <option value="full">全速</option>
              <option value="limited">限速</option>
              <option value="paused">停止领取</option>
            </select>
            <template v-if="row.mode === 'limited'">
              <input v-model="row.limitText" type="number" min="1" max="32" placeholder="并发(可选)" title="并发上限（留空沿用常规并发）">
              <input v-model="row.maxMibText" type="number" min="0" step="0.5" placeholder="MiB/s(可选)" title="限速 MiB/s（留空或 0 不限速）">
            </template>
            <div class="row gap-6 push-left">
              <button type="button" class="icon" title="将此星期时段复制到整周" @click="copyWeekdayToAll(row.weekday)">
                <CalendarClock />
              </button>
              <button type="button" class="icon btn-danger" title="删除时段" @click="slotRows = slotRows.filter(r => r.key !== row.key)">
                <Trash2 />
              </button>
            </div>
          </div>
        </div>
        <small>说明：“限速”模式下并发与 MiB/s 留空表示该维度不设额外限制；手动暂停优先级高于计划，不会被计划自动恢复。</small>
      </div>

      <div class="row end">
        <button type="button" class="primary" :disabled="saving.schedule" @click="saveSchedule">
          {{ saving.schedule ? '保存中…' : '保存分时段计划' }}
        </button>
      </div>
    </section>

    <!-- #02 下载速度限制 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Gauge />下载速度限制</h2>
        <span class="pill" :class="acctBw.effective_bps ? 'warn' : 'completed'">
          当前生效上限：{{ acctBw.effective_bps ? rate(acctBw.effective_bps) : '不限速' }}
        </span>
      </div>
      <small>以 MiB/s 输入，保存为整数 B/s；填 0 表示不限制。仅限制下载数据通道（含协议开销），不影响网盘上传与控制会话。</small>

      <div class="grid2">
        <div class="inset stack tight">
          <label>全实例总带宽上限（MiB/s）
            <input v-model="globalMib" type="number" min="0" step="0.5" :disabled="!isMainProfile">
          </label>
          <small v-if="!isMainProfile">全实例总上限仅可在主账号（main）中修改，当前为只读视图。</small>
          <small v-else>所有账号共享的全局令牌桶上限，当前 {{ bytes(globalBw.global_max_bps) }}/s。</small>
        </div>
        <div class="inset stack tight">
          <label>当前账号带宽上限（MiB/s）· {{ activeNodeLabel }}
            <input v-model="acctMib" type="number" min="0" step="0.5">
          </label>
          <small>与当前分时段限速取非零最小值后生效，已连接传输动态调整。</small>
        </div>
      </div>

      <div class="row wrap gap-12">
        <span class="pill">时段限速：{{ acctBw.schedule_bps ? rate(acctBw.schedule_bps) : '无' }}</span>
        <span class="pill">全局上限：{{ acctBw.global_max_bps ? rate(acctBw.global_max_bps) : '不限' }}</span>
        <span class="pill info">生效值：{{ acctBw.effective_bps ? rate(acctBw.effective_bps) : '不限' }}</span>
      </div>

      <div class="row end">
        <button type="button" class="primary" :disabled="saving.bandwidth" @click="saveBandwidth">
          {{ saving.bandwidth ? '保存中…' : (isMainProfile ? '保存带宽限制' : '保存当前账号限速') }}
        </button>
      </div>
    </section>

    <!-- #08 每日下载额度 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Download />每日下载额度</h2>
        <label class="check">
          <input v-model="quota.enabled" type="checkbox">
          <strong>启用每日额度</strong>
        </label>
      </div>
      <small>按首次领取的本地日期记账，完成转为结算、取消释放预留。超大单文件超过整日预算时自动跳过并继续寻找可放行的任务。</small>

      <div class="grid2">
        <label>每日最多文件数（0 为不限）
          <input v-model.number="quota.max_files_per_day" type="number" min="0" step="1">
        </label>
        <label>每日最大流量额度（GiB，0 为不限）
          <input v-model="quotaMaxGib" type="number" min="0" step="0.5">
        </label>
      </div>

      <div v-if="quotaUsage" class="inset stack tight">
        <div class="row split wrap">
          <strong>今日用量（{{ quotaUsage.day }}）</strong>
          <small v-if="quotaUsage.next_reset_at">下次重置：{{ when(quotaUsage.next_reset_at) }}</small>
        </div>
        <div class="grid2">
          <div class="stack tight">
            <div class="row split"><small>文件数</small><small>{{ quotaFilePct }}%</small></div>
            <progress :value="Math.min(quotaUsage.settled_files + quotaUsage.reserved_files, quotaUsage.max_files || 1)" :max="quotaUsage.max_files || 1" />
            <div class="row wrap gap-8">
              <span class="pill">已结算 {{ quotaUsage.settled_files }}</span>
              <span class="pill warn">在途预留 {{ quotaUsage.reserved_files }}</span>
              <span class="pill info">剩余 {{ quotaUsage.remaining_files == null ? '不限' : quotaUsage.remaining_files }}</span>
            </div>
          </div>
          <div class="stack tight">
            <div class="row split"><small>容量（{{ quotaUsage.max_bytes ? bytes(quotaUsage.max_bytes) : '不限' }}）</small><small>{{ quotaBytePct }}%</small></div>
            <progress :value="Math.min(quotaUsage.settled_bytes + quotaUsage.reserved_bytes, quotaUsage.max_bytes || 1)" :max="quotaUsage.max_bytes || 1" />
            <div class="row wrap gap-8">
              <span class="pill">已结算 {{ bytes(quotaUsage.settled_bytes) }}</span>
              <span class="pill warn">预留 {{ bytes(quotaUsage.reserved_bytes) }}</span>
              <span class="pill info">剩余 {{ quotaUsage.remaining_bytes == null ? '不限' : bytes(quotaUsage.remaining_bytes) }}</span>
            </div>
          </div>
        </div>
        <div class="row split">
          <small>因超出单日剩余额度而跳过的超大文件：<b>{{ quotaUsage.oversized_skipped }}</b> 个</small>
        </div>
      </div>

      <div class="row end">
        <button type="button" class="primary" :disabled="saving.quota" @click="saveQuota">
          {{ saving.quota ? '保存中…' : '保存每日额度' }}
        </button>
      </div>
    </section>

    <div class="grid2 adaptive-transcode-grid">
      <!-- #43 智能并发调节 -->
      <section class="panel stack">
        <div class="panel-head">
          <h2 class="heading-with-icon"><Sparkles />智能并发调节</h2>
          <label class="check">
            <input v-model="adaptive.enabled" type="checkbox">
            <strong>自动调节</strong>
          </label>
        </div>
        <small>根据健康窗口、吞吐变化与限流信号在上下限内试探调节，不打断当前批次；关闭后恢复手动档位。</small>
        <div class="grid2">
          <label>并发下限<input v-model.number="adaptive.min_limit" type="number" min="1" max="32" :disabled="!adaptive.enabled"></label>
          <label>并发上限<input v-model.number="adaptive.max_limit" type="number" min="1" max="64" :disabled="!adaptive.enabled"></label>
        </div>
        <div class="inset stack tight">
          <div class="row split"><span>当前批次并发</span><b class="readout">{{ adaptive.current_limit || '—' }}</b></div>
          <div class="row split"><span>下一批建议</span><b class="readout">{{ adaptive.next_recommended || '—' }}</b></div>
          <small v-if="adaptive.reason">调节原因：{{ adaptive.reason }}</small>
          <small v-if="adaptive.next_evaluation_at">下次评估：{{ when(adaptive.next_evaluation_at) }}</small>
        </div>
        <div class="row end">
          <button type="button" class="primary" :disabled="saving.adaptive" @click="saveAdaptive">
            {{ saving.adaptive ? '保存中…' : '保存智能并发' }}
          </button>
        </div>
      </section>

      <!-- #35 自动转码策略 -->
      <section class="panel stack">
        <div class="panel-head">
          <h2 class="heading-with-icon"><SlidersHorizontal />自动转码策略</h2>
          <label class="check">
            <input v-model="transcode.enabled" type="checkbox">
            <strong>自动后处理</strong>
          </label>
        </div>
        <small>视频入库后生成独立衍生文件并合并刷新媒体库，不影响原视频下载成功状态。</small>
        <label>转码预设
          <select v-model="transcode.preset">
            <option value="remux">只换封装（Remux · 无损极速）</option>
            <option value="h264_compat">H.264 兼容版（全设备通用播放）</option>
            <option value="hevc_save">HEVC 节省空间版（高压缩率）</option>
          </select>
        </label>
        <div class="stack tight">
          <label class="check"><input v-model="transcode.schedule_only" type="checkbox">仅在分时段计划允许的窗口内执行转码</label>
          <label class="check"><input v-model="transcode.allow_sw_fallback" type="checkbox">硬件编码不可用时允许回退软件编码</label>
          <label class="check"><input v-model="transcode.keep_original" type="checkbox">保留原始文件（强烈推荐）</label>
        </div>
        <div class="row end">
          <button type="button" class="primary" :disabled="saving.transcode" @click="saveTranscode">
            {{ saving.transcode ? '保存中…' : '保存转码策略' }}
          </button>
        </div>
      </section>
    </div>
  </div>
</template>

<style scoped>
.slot-list { display: flex; flex-direction: column; gap: 8px; }
.slot-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.slot-row select { width: auto; min-width: 96px; flex: 0 1 auto; }
.slot-row input[type="time"] { width: 112px; }
.slot-row input[type="number"] { width: 116px; }
.time-range { gap: 6px; }
.tz-chip { padding: 4px 10px; font-size: 12px; border-radius: 999px; }
.compact-empty { padding: 16px 10px; min-height: 0; gap: 8px; flex-direction: row; }
.compact-empty svg { width: 18px; height: 18px; }
.adaptive-transcode-grid { align-items: stretch; }
progress { width: 100%; height: 8px; }
.spinning { animation: sched-spin 1s linear infinite; }
@keyframes sched-spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
@media (max-width: 640px) {
  .slot-row select, .slot-row input[type="number"] { flex: 1 1 120px; width: auto; }
}
</style>
