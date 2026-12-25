<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ArrowUp, Folder, FolderOpen } from 'lucide-vue-next'
import { api, post, query, run } from './api'
import type { Directory, DirectoryItem } from './models'
defineProps<{optional?:boolean}>()
const path = defineModel<string>({required:true})
const listing = ref<Directory>()
const roots = ref<DirectoryItem[]>([])
const busy = ref(false)
let browseSeq = 0

onMounted(async () => {
  try {
    const res = await api<Directory>('fs/browse')
    roots.value = res.items || []
  } catch {
    roots.value = []
  }
})

async function browse(value='') {
  if (busy.value) return
  const seq = ++browseSeq
  busy.value=true
  try {
    await run(async () => {
      const res = await api<Directory>('fs/browse'+query({path:value}))
      if (seq === browseSeq) {
        listing.value = res
        if (!value) roots.value = res.items || []
      }
    })
  } finally {
    if (seq === browseSeq) busy.value = false
  }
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
    <div v-if="roots.length" class="choices">
      <button
        v-for="dir in roots"
        :key="dir.path"
        type="button"
        :disabled="busy || dir.writable === false"
        :class="{ primary: path === dir.path }"
        :title="dir.writable === false ? '当前无写入权限，请在 NAS 文件夹权限中授予读写权限' : dir.path"
        @click="probe(dir.path, true)"
      >
        <Folder/>{{ dir.name || dir.path }}
        <span class="pill" :class="dir.writable === false ? 'failed' : dir.authorized ? 'completed' : ''">
          {{ dir.writable === false ? '不可写' : dir.authorized ? '已授权' : '默认共享' }}
        </span>
      </button>
    </div>
    <div v-if="listing" class="inset stack tight">
      <strong>{{ listing.path || '已授权目录' }}</strong>
      <div class="folders">
        <button v-if="listing.path" type="button" :disabled="busy" @click="browse(listing.parent)"><ArrowUp/>上一级</button>
        <button v-for="dir in listing.items" :key="dir.path" type="button" :disabled="busy" @click="browse(dir.path)">
          <Folder/>{{ dir.name || dir.path }}
          <span v-if="!listing.path && dir.authorized" class="pill completed">已授权</span>
        </button>
        <small v-if="!listing.items?.length">没有可浏览的子目录</small>
      </div>
      <div class="row end"><button type="button" @click="listing=undefined">收起</button><button type="button" :disabled="busy||!listing.path" class="primary" @click="probe(listing.path,true)">验证并选用</button></div>
    </div>
  </div>
</template>
