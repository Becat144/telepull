<script setup lang="ts">
import { computed } from 'vue'
import type { Rule } from './models'

const rules = defineModel<Partial<Rule>>({ required: true })
const props = defineProps<{ override?: boolean }>()

const thresholds = [
  ['min_size_mb', '最小体积 (MB)'], ['max_size_mb', '最大体积 (MB)'],
  ['min_duration_sec', '最短时长 (秒)'], ['max_duration_sec', '最长时长 (秒)'], ['min_height', '最低高度 (px)'],
] as const
const words = [['include_keywords', '包含任一关键词'], ['exclude_keywords', '排除关键词']] as const

const codecOptions = [
  { value: 'h264', label: 'H.264' },
  { value: 'hevc', label: 'HEVC' },
  { value: 'av1', label: 'AV1' },
  { value: 'vp9', label: 'VP9' },
]
const extensionPresets = ['mp4', 'mkv', 'mov', 'webm', 'ts']

const ratioInvalid = computed(() => {
  const min = rules.value.ratio_min
  const max = rules.value.ratio_max
  return min !== undefined && max !== undefined && min > 0 && max > 0 && min > max
})

function update(key: keyof Rule, value: unknown) {
  const next: Record<string, unknown> = { ...rules.value }
  if ((value === '' || value === undefined) && props.override) delete next[key]
  else if (value === '' && key.endsWith('keywords')) next[key] = []
  else if (value === undefined && key.endsWith('keywords')) next[key] = []
  else next[key] = value
  rules.value = next as Partial<Rule>
}

function toggleListItem(key: 'allowed_codecs' | 'extensions_allow' | 'extensions_deny', raw: string) {
  const value = key === 'allowed_codecs' ? raw.toLowerCase() : normalizeExt(raw)
  if (!value) return
  const current = [...(rules.value[key] || [])]
  const index = current.findIndex(item => item.toLowerCase().replace(/^\./, '') === value)
  if (index >= 0) current.splice(index, 1)
  else current.push(value)
  updateList(key, current)
}

function updateList(key: 'allowed_codecs' | 'extensions_allow' | 'extensions_deny', list: string[]) {
  const next = { ...rules.value }
  if (list.length) next[key] = list
  else delete next[key]
  rules.value = next
}

function hasListItem(key: 'allowed_codecs' | 'extensions_allow' | 'extensions_deny', value: string) {
  return (rules.value[key] || []).some(item => item.toLowerCase().replace(/^\./, '') === value)
}

function normalizeExt(raw: string) {
  return raw.trim().toLowerCase().replace(/^\.+/, '').replace(/[^a-z0-9]/g, '')
}

function setExtensions(key: 'extensions_allow' | 'extensions_deny', raw: string) {
  const list = [...new Set(raw.split(/[,，\s]+/).map(normalizeExt).filter(Boolean))]
  updateList(key, list)
}

const codecSummary = computed(() => {
  const list = rules.value.allowed_codecs || []
  return list.length ? list.map(c => codecLabel(c)).join(' / ') : '不限编码'
})

function codecLabel(value: string) {
  const key = value.toLowerCase()
  return codecOptions.find(c => c.value === key)?.label || value.toUpperCase()
}
</script>

<template>
  <div class="stack rules-editor">
    <small>{{ override ? '留空继承全局设置，填写 0 可取消对应数值限制。' : '填写 0 可取消对应数值限制。' }}关键词用逗号分隔。</small>
    <div class="grid2">
      <label v-for="[key, name] in thresholds" :key="key">{{ name }}
        <input type="number" min="0" :step="key.includes('duration') ? 'any' : 1" :required="!override" :placeholder="override ? '继承' : '不限'" :value="rules[key]" @input="update(key, ($event.target as HTMLInputElement).value === '' ? '' : ($event.target as HTMLInputElement).valueAsNumber)">
      </label>
      <label>动图
        <select :value="String(rules.allow_animated)" @change="update('allow_animated', ($event.target as HTMLSelectElement).value === 'undefined' ? '' : ($event.target as HTMLSelectElement).value === 'true')">
          <option v-if="override" value="undefined">继承</option><option value="false">跳过</option><option value="true">允许</option>
        </select>
      </label>
    </div>
    <label v-for="[key, name] in words" :key="key">{{ name }}
      <input :value="rules[key]?.join('，')" :placeholder="override ? '继承' : '不限'" @change="update(key, ($event.target as HTMLInputElement).value.trim() ? ($event.target as HTMLInputElement).value.split(/[,，]/).map(s => s.trim()).filter(Boolean) : '')">
    </label>
    <label>排除正则表达式<input :value="rules.exclude_regex" :placeholder="override ? '继承' : '不限'" @input="update('exclude_regex', ($event.target as HTMLInputElement).value)"></label>

    <section class="rule-subgroup inset stack tight">
      <div class="row split">
        <strong>画面方向与宽高比</strong>
        <span class="pill">横竖屏筛选</span>
      </div>
      <div class="grid2">
        <label>画面方向
          <select :value="rules.orientation ?? ''" @change="update('orientation', ($event.target as HTMLSelectElement).value)">
            <option value="">{{ override ? '继承全局方向设置' : '不限方向' }}</option>
            <option value="all">全部方向（取消方向限制）</option>
            <option value="landscape">横屏（宽大于高）</option>
            <option value="portrait">竖屏（高大于宽）</option>
            <option value="square">近方形（宽高比 0.95–1.05）</option>
          </select>
        </label>
        <label>未提供尺寸时
          <select :value="rules.unknown_dimensions ?? ''" @change="update('unknown_dimensions', ($event.target as HTMLSelectElement).value)">
            <option v-if="override" value="">继承</option>
            <option value="allow">允许（默认）</option>
            <option value="skip">跳过</option>
          </select>
        </label>
      </div>
      <div class="grid2">
        <label>自定义最小宽高比（宽 / 高）
          <input type="number" min="0.05" max="20" step="0.01" :value="rules.ratio_min ?? ''" placeholder="如 0.56（9:16）" @input="update('ratio_min', ($event.target as HTMLInputElement).value === '' ? undefined : ($event.target as HTMLInputElement).valueAsNumber)">
        </label>
        <label>自定义最大宽高比（宽 / 高）
          <input type="number" min="0.05" max="20" step="0.01" :value="rules.ratio_max ?? ''" placeholder="如 1.78（16:9）" @input="update('ratio_max', ($event.target as HTMLInputElement).value === '' ? undefined : ($event.target as HTMLInputElement).valueAsNumber)">
        </label>
      </div>
      <small class="muted">自定义范围与所选方向取交集；旋转视频按显示方向计算。</small>
      <small v-if="ratioInvalid" class="warning">最小宽高比不能大于最大宽高比，请调整后再保存。</small>
    </section>

    <section class="rule-subgroup inset stack tight">
      <div class="row split">
        <strong>视频编码</strong>
        <span class="pill" :class="rules.allowed_codecs?.length ? 'downloading' : ''">{{ codecSummary }}</span>
      </div>
      <div class="row codec-chips">
        <label v-for="codec in codecOptions" :key="codec.value" class="codec-chip check" :class="{ active: hasListItem('allowed_codecs', codec.value) }">
          <input type="checkbox" :checked="hasListItem('allowed_codecs', codec.value)" @change="toggleListItem('allowed_codecs', codec.value)">
          {{ codec.label }}
        </label>
        <button v-if="rules.allowed_codecs?.length" type="button" class="plain link" @click="updateList('allowed_codecs', [])">清空限制</button>
      </div>
      <label>未知编码处理
        <select :value="rules.unknown_codec ?? ''" @change="update('unknown_codec', ($event.target as HTMLSelectElement).value)">
          <option v-if="override" value="">继承全局设置</option>
          <option value="allow">默认允许（不拦截未知编码）</option>
          <option value="skip">直接跳过</option>
          <option value="probe_after_download">下载后 ffprobe 复核</option>
        </select>
      </label>
      <small class="muted">消息自带编码标签时可下载前判断；未标注编码的视频不会仅凭 MP4/MKV 后缀推断编码。</small>
      <div v-if="rules.unknown_codec === 'probe_after_download'" class="notice warn codec-hint">
        <strong>暂存空间提示</strong>
        <small>选择「下载后 ffprobe 复核」时，未标注编码的视频会先下载到本地暂存并占用磁盘空间；复核通过后才归档发布，未命中将暂停在「编码复核中」等待处理。纯网盘直传模式不支持该选项。</small>
      </div>
    </section>

    <section class="rule-subgroup inset stack tight">
      <div class="row split">
        <strong>文件扩展名</strong>
        <span class="pill">按原始文件名后缀匹配</span>
      </div>
      <div class="stack tight">
        <small class="muted">允许格式（点击快捷标签切换，或输入逗号分隔后缀）</small>
        <div class="row codec-chips">
          <button v-for="ext in extensionPresets" :key="'allow-' + ext" type="button" class="ext-chip" :class="{ primary: hasListItem('extensions_allow', ext) }" @click="toggleListItem('extensions_allow', ext)">.{{ ext }}</button>
        </div>
        <input :value="(rules.extensions_allow || []).join(', ')" placeholder="留空不限，如 mp4, mkv" @change="setExtensions('extensions_allow', ($event.target as HTMLInputElement).value)">
      </div>
      <div class="stack tight">
        <small class="muted">排除格式（黑名单优先于白名单）</small>
        <div class="row codec-chips">
          <button v-for="ext in extensionPresets" :key="'deny-' + ext" type="button" class="ext-chip" :class="hasListItem('extensions_deny', ext) ? 'deny-active' : ''" @click="toggleListItem('extensions_deny', ext)">.{{ ext }}</button>
        </div>
        <input :value="(rules.extensions_deny || []).join(', ')" placeholder="留空不排除，如 ts, webm" @change="setExtensions('extensions_deny', ($event.target as HTMLInputElement).value)">
      </div>
      <label>无扩展名处理
        <select :value="rules.missing_extension ?? ''" @change="update('missing_extension', ($event.target as HTMLSelectElement).value)">
          <option v-if="override" value="">继承</option>
          <option value="allow">允许（默认）</option>
          <option value="skip">跳过</option>
        </select>
      </label>
      <small class="muted">后缀自动去点、转小写并去重；同名允许与排除冲突时以排除为准。</small>
    </section>

    <div v-if="override" class="row end">
      <button type="button" class="plain" @click="rules = {}">全部恢复继承</button>
    </div>
  </div>
</template>

<style scoped>
.rule-subgroup { gap: 10px; }
.codec-chips { flex-wrap: wrap; gap: 8px; }
.codec-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 11px;
  border-radius: 999px;
  border: 1px solid var(--edge-strong);
  background: var(--soft);
  cursor: pointer;
  font-size: 13px;
  font-weight: 520;
  transition: background-color 0.16s ease, border-color 0.16s ease;
}
.codec-chip.active {
  background: var(--pale);
  border-color: var(--solid);
  color: var(--blue);
}
.ext-chip { font-family: var(--mono); font-size: 12.5px; padding: 5px 10px; }
.ext-chip.deny-active {
  background: var(--rose);
  border-color: var(--red);
  color: var(--red);
}
.codec-hint { display: grid; gap: 4px; }
</style>
