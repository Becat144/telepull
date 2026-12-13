<script setup lang="ts">
import { layouts } from './models'
const layout = defineModel<string>('layout', { required: true })
const template = defineModel<string>('template', { required: true })
</script>
<template>
  <label>归档布局
    <select v-model="layout">
      <option v-for="(name, id) in layouts" :key="id" :value="id">{{ name }}</option>
    </select>
  </label>
  <label>文件名模板
    <input v-model.trim="template" placeholder="留空使用布局默认命名">
    <small>可用变量 <code>{channel}</code> <code>{category}</code> <code>{year}</code> <code>{month}</code> <code>{date}</code> <code>{msg_id}</code> <code>{tag}</code> <code>{title}</code> <code>{filename}</code> <code>{part}</code> <code>{ext}</code>。留空默认使用 <code>[标签] 智能清洗标题_消息ID</code>。</small>
  </label>
</template>
