<script setup lang="ts">
import { ask } from './confirm'
import { onMounted, ref } from 'vue'
import { FileSearch, FolderSync, RotateCcw, Search } from 'lucide-vue-next'
import { bytes, notify, post, query, refresh, run, usePage, when } from './api'
import type { FileRecord, Page, ReorgSummary } from './models'
import Pager from './Pager.vue'
import ReorgDialog from './ReorgDialog.vue'

const q = ref('')
const { rows, page, pages, total, load, loading } = usePage<FileRecord>(() => 'index' + query({ q: q.value }))
const missing = ref<Page<FileRecord> & { unavailable: number }>()
const reorgPreview = ref<ReorgSummary>()
const busy = ref(false)
onMounted(() => load())

function parsedTags(raw?: string): string[] {
  if (!raw) return []
  try {
    const arr = JSON.parse(raw)
    return Array.isArray(arr) ? arr.filter((x): x is string => typeof x === 'string' && x.length > 0) : []
  } catch {
    return []
  }
}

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
async function previewReorg() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    reorgPreview.value = await post<ReorgSummary>('archive/reorg', { dry_run: true, source_id: 0 })
  })
  busy.value = false
}
async function executeReorg() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<ReorgSummary>('archive/reorg', { dry_run: false, source_id: 0 })
    reorgPreview.value = res
    await load()
    await refresh()
    notify(`已下载文件整理完成：移动 ${res.renamed} 项，刷新 ${res.refreshed} 项，跳过 ${res.skipped} 项`)
  })
  busy.value = false
}
</script>
<template>
  <section class="panel">
    <form class="toolbar" @submit.prevent="missing = undefined; load(1)">
      <label class="search"><Search /><input v-model.trim="q" aria-label="检索文件索引" placeholder="搜索文件路径或对话"></label>
      <button class="primary" :disabled="loading || busy">检索</button>
      <button class="push" type="button" :disabled="busy" @click="previewReorg"><FolderSync />按规则预览并整理</button>
      <button type="button" :disabled="busy" @click="check"><FileSearch />检查全部缺失文件</button>
    </form>
    <div v-if="missing" class="notice row split" style="margin-top:14px">
      <span>缺失 {{ missing.total }} 个文件，{{ missing.unavailable || 0 }} 个文件无法检查。</span>
      <button @click="missing = undefined">返回索引</button>
    </div>
    <div v-for="r in (missing ? missing.items : rows)" :key="r.id" class="record">
      <div class="grow">
        <div class="row" style="gap:6px;flex-wrap:wrap;margin-bottom:2px">
          <strong class="path-line" style="color:var(--fg);font-size:12.5px">{{ r.final_path }}</strong>
          <span v-if="r.matched_rule_name" class="pill completed">{{ r.matched_rule_name }}</span>
          <span v-if="r.resolved_category" class="pill active">#{{ r.resolved_category }}</span>
          <span v-for="tag in parsedTags(r.matched_tags_json).filter(x => x !== r.resolved_category).slice(0, 3)" :key="tag" class="pill">#{{ tag }}</span>
        </div>
        <small class="mono">{{ r.peer_key }} · 消息 #{{ r.msg_id }} · {{ bytes(r.file_size) }} · {{ when(r.created_at) }}</small>
      </div>
      <button :disabled="busy" @click="retry(r)"><RotateCcw />强制重下</button>
    </div>
    <div v-if="!missing && !rows.length" class="empty">
      <FileSearch />
      <span>{{ loading ? '读取索引中…' : '暂无匹配的归档文件' }}</span>
    </div>
    <Pager v-if="!missing" :page :pages :total @change="load" />
    <ReorgDialog
      :summary="reorgPreview"
      title="已下载文件按规则整理"
      :busy="busy"
      @confirm="executeReorg"
      @close="reorgPreview = undefined"
    />
  </section>
</template>
