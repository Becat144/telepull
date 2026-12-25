<script setup lang="ts">
import { ask } from './confirm'
import { onMounted, ref } from 'vue'
import { FileSearch, FolderSync, RotateCcw, Search } from 'lucide-vue-next'
import { bytes, notify, post, query, refresh, run, usePage, when } from './api'
import type { FileRecord, Page, ReorgSummary } from './models'
import Pager from './Pager.vue'
import { videoStorage } from './videoStorage'
import ReorgDialog from './ReorgDialog.vue'

const props = defineProps<{ embedded?: boolean }>()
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
  if (busy.value) return
  busy.value = true
  await run(async () => { missing.value = await post('index/check-missing') })
  busy.value = false
}
async function retry(row: FileRecord) {
  if (busy.value || !await ask('确定将此文件重新加入下载队列？\n' + row.final_path)) return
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
    const res = await post<ReorgSummary>('archive/reorg', {
      dry_run: false,
      source_id: 0,
      plan_hash: reorgPreview.value?.plan_hash || '',
    })
    reorgPreview.value = res
    await load()
    await refresh()
    notify(`已下载文件整理完成：移动 ${res.renamed} 项，刷新 ${res.refreshed} 项，跳过 ${res.skipped} 项${res.conflicts ? `，冲突 ${res.conflicts} 项` : ''}`)
  })
  busy.value = false
}

defineExpose({
  busy,
  check,
  previewReorg,
})
</script>
<template>
  <section class="panel">
    <form class="toolbar" @submit.prevent="missing = undefined; load(1)">
      <label class="search"><Search /><input v-model.trim="q" aria-label="检索文件索引" placeholder="搜索归档路径、规则名或对话"></label>
      <button class="primary" :disabled="loading || busy">检索</button>
      <span class="pill push">共 {{ missing ? missing.total : total }} 项</span>
      <template v-if="!props.embedded">
        <button type="button" :disabled="busy" @click="previewReorg"><FolderSync />按规则预览并整理</button>
        <button type="button" :disabled="busy" @click="check"><FileSearch />检查全部缺失文件</button>
      </template>
    </form>
    <div v-if="missing" class="notice row split file-notice">
      <span>缺失 {{ missing.total }} 个文件，{{ missing.unavailable || 0 }} 个文件无法检查。</span>
      <button type="button" @click="missing = undefined">返回索引</button>
    </div>
    <div v-for="r in (missing ? missing.items : rows)" :key="r.id" class="record">
      <div class="grow min-w-0">
        <div class="row gap-6 file-tags">
          <strong class="path-line file-path" :title="r.final_path">{{ r.final_path }}</strong>
          <span v-if="r.matched_rule_name" class="pill completed">{{ r.matched_rule_name }}</span>
          <span v-if="r.resolved_category" class="pill active">#{{ r.resolved_category }}</span>
          <span v-for="tag in parsedTags(r.matched_tags_json).filter(x => x !== r.resolved_category).slice(0, 3)" :key="tag" class="pill">#{{ tag }}</span>
        </div>
        <small class="mono">{{ videoStorage(r.final_path).label }} · {{ r.peer_key }} · 消息 #{{ r.msg_id }} · {{ bytes(r.file_size) }} · {{ when(r.created_at) }}</small>
      </div>
      <button type="button" :disabled="busy" @click="retry(r)"><RotateCcw />强制重下</button>
    </div>
    <div v-if="!missing && !rows.length" class="empty">
      <FileSearch />
      <strong>{{ loading ? '读取索引中…' : '暂无匹配的归档文件' }}</strong>
      <small v-if="!loading">可尝试更换搜索关键词，或到「订阅与扫描」触发历史扫描。</small>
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

<style scoped>
.file-notice { margin-top: 14px }
.file-tags { margin-bottom: 3px }
.file-path { color: var(--fg); font-size: 12.5px; word-break: break-all }
</style>
