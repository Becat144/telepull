<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { FolderSync } from 'lucide-vue-next'
import type { ReorgItemRecord, ReorgSummary } from './models'

const props = defineProps<{
  summary?: ReorgSummary
  title: string
  busy?: boolean
  hasDraft?: boolean
}>()
const emit = defineEmits<{
  confirm: []
  close: []
}>()

const dialogRef = ref<HTMLDialogElement>()
const statusFilter = ref<'all' | 'renamed' | 'inplace' | 'skipped' | 'conflict'>('all')

watch(() => props.summary, val => {
  statusFilter.value = 'all'
  if (val) {
    if (!dialogRef.value?.open) dialogRef.value?.showModal()
  } else if (dialogRef.value?.open) {
    dialogRef.value.close()
  }
})

const inplaceCount = computed(() => (props.summary?.refreshed || 0) + (props.summary?.unchanged || 0))

const filteredItems = computed<ReorgItemRecord[]>(() => {
  const items = props.summary?.items || []
  switch (statusFilter.value) {
    case 'renamed':
      return items.filter(i => i.status === 'renamed')
    case 'inplace':
      return items.filter(i => i.status === 'refreshed' || i.status === 'unchanged')
    case 'skipped':
      return items.filter(i => i.status === 'skipped')
    case 'conflict':
      return items.filter(i => i.status === 'conflict')
    default:
      return items
  }
})

const statusText: Record<ReorgItemRecord['status'], string> = {
  renamed: '移动重命名',
  refreshed: '原位刷新',
  unchanged: '路径未变',
  skipped: '已跳过',
  conflict: '路径冲突',
}

const statusClass: Record<ReorgItemRecord['status'], string> = {
  renamed: 'completed',
  refreshed: 'active',
  unchanged: '',
  skipped: 'failed',
  conflict: 'failed',
}

const actionLabel: Record<string, string> = {
  download: '规则命中',
  fallback: '兜底归类',
  skip: '规则跳过',
  conflict: '路径冲突',
  error: '异常',
}

function onBackdrop(e: MouseEvent) {
  const dlg = dialogRef.value
  if (!dlg || e.target !== dlg) return
  const rect = dlg.getBoundingClientRect()
  if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
    emit('close')
  }
}
</script>
<template>
  <dialog ref="dialogRef" class="two-factor reorg-modal" :aria-label="title" @cancel.prevent="emit('close')" @click="onBackdrop">
    <div v-if="summary" class="stack">
      <div class="modal-header">
        <h2 class="heading-with-icon"><FolderSync />{{ title }}</h2>
        <span class="pill" :class="summary.dry_run ? 'active' : 'completed'">
          {{ summary.dry_run ? (hasDraft ? '草稿试跑预览（未保存规则，未改动文件）' : '试跑预览（未改动文件）') : '已执行完成' }}
        </span>
      </div>

      <div class="row gap-8">
        <span class="pill">共扫描 {{ summary.total }} 项</span>
        <span class="pill completed">移动重命名 {{ summary.renamed }}</span>
        <span class="pill active">
          {{ summary.dry_run ? '无需移动' : '原位刷新' }} {{ inplaceCount }}
        </span>
        <span class="pill" :class="summary.skipped ? 'failed' : ''">跳过 {{ summary.skipped }}</span>
        <span v-if="summary.conflicts" class="pill failed">冲突 {{ summary.conflicts }}</span>
      </div>

      <div v-if="summary.rule_stats?.length" class="inset stack tight">
        <strong>规则命中统计</strong>
        <div class="reorg-stats-list">
          <div v-for="(st, idx) in summary.rule_stats" :key="idx" class="row split reorg-stat-row">
            <div class="row gap-6">
              <span class="pill" :class="st.action === 'skip' || st.action === 'error' || st.action === 'conflict' ? 'failed' : 'completed'">
                {{ actionLabel[st.action] || st.action }}
              </span>
              <strong>{{ st.rule_name }}</strong>
              <small v-if="st.category" class="inline">目录：<code>{{ st.category }}</code></small>
            </div>
            <small class="mono inline">
              命中 {{ st.matched }} · 移动 {{ st.renamed }} · 原位 {{ st.refreshed + st.unchanged }} · 跳过 {{ st.skipped }}<template v-if="st.conflicts"> · 冲突 {{ st.conflicts }}</template>
            </small>
          </div>
        </div>
      </div>

      <div v-if="summary.items?.length" class="stack tight">
        <div class="row split wrap gap-8">
          <strong>文件与规则明细（{{ filteredItems.length }}/{{ summary.items.length }}）</strong>
          <div class="reorg-filters" role="group" aria-label="按整理结果筛选">
            <button type="button" class="reorg-filter" :class="{ active: statusFilter === 'all' }" :aria-pressed="statusFilter === 'all'" @click="statusFilter = 'all'">全部</button>
            <button type="button" class="reorg-filter" :class="{ active: statusFilter === 'renamed' }" @click="statusFilter = 'renamed'">移动 ({{ summary.renamed }})</button>
            <button type="button" class="reorg-filter" :class="{ active: statusFilter === 'inplace' }" @click="statusFilter = 'inplace'">原位 ({{ inplaceCount }})</button>
            <button type="button" class="reorg-filter" :class="{ active: statusFilter === 'skipped' }" @click="statusFilter = 'skipped'">跳过 ({{ summary.skipped }})</button>
            <button v-if="summary.conflicts" type="button" class="reorg-filter" :class="{ active: statusFilter === 'conflict' }" @click="statusFilter = 'conflict'">冲突 ({{ summary.conflicts }})</button>
          </div>
        </div>

        <div class="inset stack tight reorg-items-box">
          <div v-for="item in filteredItems" :key="item.task_id" class="reorg-item stack tight">
            <div class="row split gap-8">
              <div class="row gap-6">
                <span class="pill" :class="statusClass[item.status]">{{ statusText[item.status] }}</span>
                <strong class="item-name">{{ item.file_name || ('任务 #' + item.task_id) }}</strong>
                <small v-if="item.source_title" class="inline">{{ item.source_title }}</small>
                <small class="mono inline">#{{ item.task_id }} · 消息 {{ item.msg_id }}</small>
              </div>
              <div class="row gap-6">
                <span v-if="item.rule_name" class="pill">{{ item.rule_name }}</span>
                <span v-for="tag in (item.matched_tags || [])" :key="tag" class="pill active">#{{ tag }}</span>
                <span v-if="item.metadata_updated" class="pill completed">已更新规则记录</span>
                <span v-if="item.nfo_refreshed" class="pill">已刷新 NFO</span>
              </div>
            </div>
            <small v-if="item.reason">{{ item.reason }}</small>
            <code v-if="item.status === 'renamed' && item.old_path && item.new_path" class="path-line">
              {{ item.old_path }} → {{ item.new_path }}
            </code>
            <code v-else-if="item.old_path" class="path-line">{{ item.old_path }}</code>
          </div>
          <small v-if="!filteredItems.length">当前筛选条件下暂无记录。</small>
        </div>
        <small v-if="summary.truncated">明细仅展示前 500 条记录，完整统计已包含全部扫描文件。</small>
      </div>
      <small v-else>暂无已完成的归档文件需要整理。</small>

      <div class="modal-footer">
        <button type="button" @click="emit('close')">关闭</button>
        <button v-if="summary.dry_run" class="primary" type="button" :disabled="busy" @click="emit('confirm')">
          {{ hasDraft ? '保存规则并执行整理' : '确认执行整理' }}
        </button>
      </div>
    </div>
  </dialog>
</template>

<style scoped>
.item-name { font-size: 12.5px; word-break: break-all }
.reorg-filters {
  display: inline-flex;
  flex-wrap: wrap;
  gap: 3px;
  padding: 3px;
  border-radius: var(--radius-sm);
  background: var(--subtle);
}
.reorg-filters .reorg-filter {
  border: 0;
  box-shadow: none;
  background: transparent;
  min-height: 26px;
  border-radius: 8px;
}
.reorg-filters .reorg-filter.active {
  background: var(--segment-active);
  color: var(--fg);
  box-shadow: var(--shadow-segment);
}
</style>
