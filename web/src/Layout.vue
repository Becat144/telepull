<script setup lang="ts">
import { layouts } from './models'
const layout = defineModel<string>('layout',{required:true})
const template = defineModel<string>('template',{required:true})
</script>
<template>
  <label>归档布局<select v-model="layout"><option v-for="(name,id) in layouts" :key="id" :value="id">{{ name }}</option></select></label>
  <label>文件名模板<input v-model.trim="template" placeholder="留空使用布局默认命名">
    <small>可用变量 {channel} {year} {month} {date} {msg_id} {title} {part} {ext}。扩展名放在末尾。</small>
  </label>
</template>
