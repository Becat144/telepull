<script setup lang="ts">
import { ChevronDown } from 'lucide-vue-next'
import { layouts } from './models'

const layout = defineModel<string>('layout', { required: true })
const template = defineModel<string>('template', { required: true })
defineProps<{
  hideTemplate?: boolean
  collapseTemplate?: boolean
}>()

const layoutHints: Record<string, string> = {
  tvshow: '频道为剧名、年份为季，适配飞牛影视「电视剧」库',
  movie: '每个视频独立子文件夹，适配飞牛影视「电影」库',
  flat: '直接平铺在频道目录下，适合短视频或按文件夹浏览',
}
</script>
<template>
  <label>归档布局
    <select v-model="layout">
      <option v-for="(name, id) in layouts" :key="id" :value="id">{{ name }}</option>
    </select>
    <small>{{ layoutHints[layout] || '' }}</small>
  </label>
  <details v-if="!hideTemplate && collapseTemplate" class="disclosure-inline" :open="Boolean(template)">
    <summary>
      <span>自定义文件名模板（可选）</span>
      <span class="summary-meta">
        <span>{{ template ? '已自定义' : '默认智能命名' }}</span>
        <ChevronDown class="disclosure-chevron" />
      </span>
    </summary>
    <label>文件名模板
      <input v-model.trim="template" placeholder="留空使用布局默认命名">
      <small>可用变量 <code>{channel}</code> <code>{category}</code> <code>{year}</code> <code>{month}</code> <code>{date}</code> <code>{msg_id}</code> <code>{tag}</code> <code>{title}</code> <code>{filename}</code> <code>{part}</code> <code>{ext}</code>。留空默认使用 <code>[标签] 智能清洗标题_消息ID</code>。</small>
    </label>
  </details>
  <label v-else-if="!hideTemplate">文件名模板
    <input v-model.trim="template" placeholder="留空使用布局默认命名">
    <small>可用变量 <code>{channel}</code> <code>{category}</code> <code>{year}</code> <code>{month}</code> <code>{date}</code> <code>{msg_id}</code> <code>{tag}</code> <code>{title}</code> <code>{filename}</code> <code>{part}</code> <code>{ext}</code>。留空默认使用 <code>[标签] 智能清洗标题_消息ID</code>。</small>
  </label>
</template>
