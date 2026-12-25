<script setup lang="ts">
import type { Rule } from './models'
const rules = defineModel<Partial<Rule>>({required:true})
const props=defineProps<{ override?:boolean }>()
const thresholds = [
  ['min_size_mb','最小体积 (MB)'],['max_size_mb','最大体积 (MB)'],
  ['min_duration_sec','最短时长 (秒)'],['max_duration_sec','最长时长 (秒)'],['min_height','最低高度 (px)']
] as const
const words = [['include_keywords','包含任一关键词'],['exclude_keywords','排除关键词']] as const
function update(key:keyof Rule,value:unknown) {
  const next = {...rules.value,[key]:value}
  if (value==='' && props.override) delete next[key]
  else if (value==='' && key.endsWith('keywords')) Object.assign(next,{[key]:[]})
  rules.value = next
}
</script>
<template>
  <div class="stack">
    <small>{{ override ? '留空继承全局设置，填写 0 可取消对应限制。' : '填写 0 可取消对应限制。' }}关键词用逗号分隔。</small>
    <div class="grid2">
      <label v-for="[key,name] in thresholds" :key="key">{{ name }}
        <input type="number" min="0" :step="key.includes('duration') ? 'any' : 1" :required="!override" :placeholder="override ? '继承' : '不限'" :value="rules[key]" @input="update(key,($event.target as HTMLInputElement).value==='' ? '' : ($event.target as HTMLInputElement).valueAsNumber)">
      </label>
      <label>动图
        <select :value="String(rules.allow_animated)" @change="update('allow_animated',($event.target as HTMLSelectElement).value==='undefined' ? '' : ($event.target as HTMLSelectElement).value==='true')">
          <option v-if="override" value="undefined">继承</option><option value="false">跳过</option><option value="true">允许</option>
        </select>
      </label>
    </div>
    <label v-for="[key,name] in words" :key="key">{{ name }}
      <input :value="rules[key]?.join('，')" :placeholder="override ? '继承' : '不限'" @change="update(key,($event.target as HTMLInputElement).value.trim() ? ($event.target as HTMLInputElement).value.split(/[,，]/).map(s=>s.trim()).filter(Boolean) : '')">
    </label>
    <label>排除正则表达式<input :value="rules.exclude_regex" :placeholder="override ? '继承' : '不限'" @input="update('exclude_regex',($event.target as HTMLInputElement).value)"></label>
    <div v-if="override" class="row end">
      <button type="button" class="plain" @click="rules={}">全部恢复继承</button>
    </div>
  </div>
</template>
