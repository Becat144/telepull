<script setup lang="ts">
import { ArrowDown, ArrowUp, FolderSync, FolderTree, Plus, Trash2 } from 'lucide-vue-next'
import type { CategoryConfig, CategoryRule } from './models'

const config = defineModel<CategoryConfig>({ required: true })
const props = defineProps<{ busy?: boolean }>()
const emit = defineEmits<{ reorg: [] }>()

function parseList(raw: string, stripHash = false) {
  return raw
    .split(/[,，\n]/)
    .map(s => (stripHash ? s.trim().replace(/^#+/, '') : s.trim()))
    .filter(Boolean)
}
function addRule() {
  config.value = {
    ...config.value,
    rules: [...(config.value.rules || []), { name: '', tags: [], keywords: [] }],
  }
}
function patchRule(i: number, patch: Partial<CategoryRule>) {
  const next = [...(config.value.rules || [])]
  next[i] = { ...next[i], ...patch }
  config.value = { ...config.value, rules: next }
}
function moveRule(i: number, delta: number) {
  const next = [...(config.value.rules || [])]
  const j = i + delta
  if (j < 0 || j >= next.length) return
  ;[next[i], next[j]] = [next[j], next[i]]
  config.value = { ...config.value, rules: next }
}
function removeRule(i: number) {
  const next = [...(config.value.rules || [])]
  next.splice(i, 1)
  config.value = { ...config.value, rules: next }
}
</script>
<template>
  <section class="panel stack span2">
    <div class="row split">
      <h2 class="heading-with-icon"><FolderTree />#标签 分类归档</h2>
      <label class="check">
        <input v-model="config.enabled" type="checkbox">
        启用分类子目录
      </label>
    </div>
    <small>启用后，下载归档时按规则顺序命中第一个分类目录（如 <code>频道/分类名/视频</code>），完整原始标签仍保留在 <code>.nfo</code> 中。</small>
    <div class="grid2">
      <label>未命中兜底策略
        <select v-model="config.fallback_mode">
          <option value="uncategorized">归入未分类目录</option>
          <option value="primary_tag">按首个 #标签 建目录</option>
          <option value="none">不建子目录（留在频道根目录）</option>
        </select>
      </label>
      <label v-if="config.fallback_mode !== 'none'">未分类目录名
        <input v-model.trim="config.uncategorized" placeholder="未分类" required>
      </label>
    </div>
    <div v-for="(item, i) in config.rules" :key="i" class="rule-card stack tight">
      <div class="row split">
        <span class="pill completed">规则 #{{ i + 1 }}</span>
        <div class="actions">
          <button type="button" class="icon" title="上移" aria-label="上移" :disabled="i === 0" @click="moveRule(i, -1)"><ArrowUp /></button>
          <button type="button" class="icon" title="下移" aria-label="下移" :disabled="i === config.rules.length - 1" @click="moveRule(i, 1)"><ArrowDown /></button>
          <button type="button" class="icon danger" title="删除" aria-label="删除" @click="removeRule(i)"><Trash2 /></button>
        </div>
      </div>
      <div class="grid2">
        <label>分类目录名
          <input :value="item.name" placeholder="例如：风光摄影" required @input="patchRule(i, { name: ($event.target as HTMLInputElement).value.trim() })">
        </label>
        <label>匹配 #标签（逗号分隔，可不带 #）
          <input :value="(item.tags || []).join('，')" placeholder="例如：风光，延时，航拍" @change="patchRule(i, { tags: parseList(($event.target as HTMLInputElement).value, true) })">
        </label>
      </div>
      <label>匹配关键词（可选，逗号分隔，匹配文案与文件名）
        <input :value="(item.keywords || []).join('，')" placeholder="留空仅按 #标签 匹配" @change="patchRule(i, { keywords: parseList(($event.target as HTMLInputElement).value) })">
      </label>
    </div>
    <div class="row split">
      <button type="button" @click="addRule"><Plus />添加分类规则</button>
      <button type="button" :disabled="props.busy" @click="emit('reorg')"><FolderSync />保存并整理已下载文件</button>
    </div>
  </section>
</template>
