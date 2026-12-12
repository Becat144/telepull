<script setup lang="ts">
import { ref } from 'vue'
import { ArrowUp, Folder, FolderOpen } from 'lucide-vue-next'
import { api, post, query, run } from './api'
import type { Directory } from './models'
defineProps<{optional?:boolean}>()
const path = defineModel<string>({required:true})
const listing = ref<Directory>()
const busy = ref(false)
async function browse(value='') {
  busy.value=true
  await run(async () => { listing.value=await api<Directory>('fs/browse'+query({path:value})) })
  busy.value=false
}
async function probe(value:string, select=false) {
  busy.value=true
  await run(async () => {
    await post('fs/probe',{path:value})
    if (select) { path.value=value; listing.value=undefined }
  },'目录可写')
  busy.value=false
}
</script>
<template>
  <div class="stack tight">
    <label>目标目录<input v-model.trim="path" :required="!optional" placeholder="请选择已授权的共享目录"></label>
    <div class="row">
      <button type="button" :disabled="busy" @click="browse()"><FolderOpen/>浏览目录</button>
      <button type="button" :disabled="busy||!path" @click="probe(path)">测试写入</button>
    </div>
    <div v-if="listing" class="inset stack tight">
      <strong>{{ listing.path || '已授权目录' }}</strong>
      <div class="folders">
        <button v-if="listing.path" type="button" :disabled="busy" @click="browse(listing.parent)"><ArrowUp/>上一级</button>
        <button v-for="dir in listing.items" :key="dir.path" type="button" :disabled="busy" @click="browse(dir.path)"><Folder/>{{ dir.name || dir.path }}</button>
        <small v-if="!listing.items?.length">没有可浏览的子目录</small>
      </div>
      <div class="row end"><button type="button" @click="listing=undefined">收起</button><button type="button" :disabled="busy||!listing.path" class="primary" @click="probe(listing.path,true)">验证并选用</button></div>
    </div>
  </div>
</template>
