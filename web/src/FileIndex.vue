<script setup lang="ts">
import { ask } from './confirm'
import { onMounted, ref } from 'vue'
import { FileSearch, RotateCcw, Search } from 'lucide-vue-next'
import { bytes, post, query, run, usePage, when } from './api'
import type { FileRecord, Page } from './models'
import Pager from './Pager.vue'

const q = ref('')
const { rows, page, pages, total, load, loading } = usePage<FileRecord>(() => 'index' + query({ q: q.value }))
const missing = ref<Page<FileRecord> & { unavailable: number }>()
const busy = ref(false)
onMounted(() => load())

async function check() {
  busy.value = true
  await run(async () => { missing.value = await post('index/check-missing') })
  busy.value = false
}
async function retry(row: FileRecord) {
  if (!await ask('确定将此文件重新加入下载队列？\n' + row.final_path)) return
  busy.value = true
  await run(() => post('index/' + row.id + '/redownload'), '已加入下载队列')
  busy.value = false
}
</script>
<template>
  <section class="panel">
    <form class="toolbar" @submit.prevent="missing = undefined; load(1)">
      <label class="search"><Search /><input v-model.trim="q" aria-label="检索文件索引" placeholder="搜索文件路径或对话"></label>
      <button class="primary" :disabled="loading || busy">检索</button>
      <button class="push" type="button" :disabled="busy" @click="check"><FileSearch />检查全部缺失文件</button>
    </form>
    <div v-if="missing" class="notice row split" style="margin-top:14px">
      <span>缺失 {{ missing.total }} 个文件，{{ missing.unavailable || 0 }} 个文件无法检查。</span>
      <button @click="missing = undefined">返回索引</button>
    </div>
    <div v-for="r in (missing ? missing.items : rows)" :key="r.id" class="record">
      <div class="grow">
        <strong class="path-line" style="color:var(--fg);font-size:12.5px">{{ r.final_path }}</strong>
        <small class="mono">{{ r.peer_key }} · 消息 #{{ r.msg_id }} · {{ bytes(r.file_size) }} · {{ when(r.created_at) }}</small>
      </div>
      <button :disabled="busy" @click="retry(r)"><RotateCcw />强制重下</button>
    </div>
    <div v-if="!missing && !rows.length" class="empty">
      <FileSearch />
      <span>{{ loading ? '读取索引中…' : '暂无匹配的归档文件' }}</span>
    </div>
    <Pager v-if="!missing" :page :pages :total @change="load" />
  </section>
</template>
