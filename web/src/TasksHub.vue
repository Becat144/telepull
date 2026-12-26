<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  CheckCircle2, CloudDownload, Film, FileSearch, FolderSearch, FolderSync,
  Pause, Play, RefreshCw, RotateCcw, Trash2,
} from 'lucide-vue-next'
import { dashboard } from './api'
import PageTabs, { type PageTabItem } from './PageTabs.vue'
import Queue from './Queue.vue'
import FileIndex from './FileIndex.vue'
import MediaLibrary from './MediaLibrary.vue'

type Tab = 'active' | 'history' | 'library' | 'index'
const props = withDefaults(defineProps<{ tab?: Tab }>(), { tab: 'active' })

const route = useRoute()
const router = useRouter()
const queueRef = ref<InstanceType<typeof Queue>>()
const indexRef = ref<InstanceType<typeof FileIndex>>()

// 兼容旧链接 /tasks?status=completed 或 ?status=cancelled 自动切到「已完成」分段
watch(
  () => [props.tab, route.query.status] as const,
  ([tab, status]) => {
    const st = typeof status === 'string' ? status : ''
    if (tab === 'active' && ['completed', 'cancelled'].includes(st)) {
      void router.replace({ path: '/tasks/history', query: route.query })
    }
  },
  { immediate: true },
)

const activeTotal = computed(() => {
  const c = dashboard.value?.counts || {}
  return (c.downloading || 0) + (c.moving || 0) + (c.pending || 0) + (c.paused || 0) + (c.failed || 0)
})
const historyTotal = computed(() => {
  const c = dashboard.value?.counts || {}
  return (c.completed || 0) + (c.cancelled || 0)
})

const tabs = computed<PageTabItem[]>(() => [
  { to: '/tasks', label: '进行中', icon: CloudDownload, count: activeTotal.value },
  { to: '/tasks/history', label: '已完成', icon: CheckCircle2, count: historyTotal.value },
  { to: '/tasks/library', label: '媒体库', icon: Film },
  { to: '/tasks/index', label: '归档查缺', icon: FolderSearch },
])

const busy = computed(() => Boolean(queueRef.value?.busy || indexRef.value?.busy))
const loading = computed(() => Boolean(queueRef.value?.loading))
</script>
<template>
  <div class="stack page-view">
    <div class="hub-bar">
      <PageTabs :items="tabs" aria-label="下载与文件分段" />

      <div v-if="tab === 'active'" class="hub-actions">
        <button v-if="dashboard?.download_paused" class="primary" :disabled="busy" @click="queueRef?.clickGlobalPause()">
          <Play />{{ dashboard.download_pausing ? '取消待暂停' : '继续下载' }}
        </button>
        <button v-else class="btn-warn" :disabled="busy" @click="queueRef?.clickGlobalPause()">
          <Pause />暂停队列
        </button>
        <button v-if="(dashboard?.counts?.failed || 0) > 0" :disabled="busy" @click="queueRef?.retryAllFailed()">
          <RotateCcw />重试失败 ({{ dashboard?.counts?.failed }})
        </button>
        <button class="icon" title="刷新队列" aria-label="刷新队列" :disabled="loading" @click="queueRef?.reload()">
          <RefreshCw />
        </button>
      </div>

      <div v-else-if="tab === 'history'" class="hub-actions">
        <button v-if="(dashboard?.counts?.completed || 0) > 0" :disabled="busy" @click="queueRef?.previewReorg()">
          <FolderSync />按规则整理
        </button>
        <button v-if="(dashboard?.counts?.completed || 0) > 0" class="btn-danger" :disabled="busy" @click="queueRef?.clearAllCompletedRecords()">
          <Trash2 />清空记录
        </button>
        <button class="icon" title="刷新历史" aria-label="刷新历史" :disabled="loading" @click="queueRef?.reload()">
          <RefreshCw />
        </button>
      </div>

      <div v-else-if="tab === 'index'" class="hub-actions">
        <button :disabled="busy" @click="indexRef?.check()"><FileSearch />检查缺失文件</button>
        <button :disabled="busy" @click="indexRef?.previewReorg()"><FolderSync />按规则整理</button>
      </div>
    </div>

    <FileIndex v-if="tab === 'index'" ref="indexRef" embedded />
    <Queue v-else-if="tab !== 'library'" ref="queueRef" embedded :forced-scope="tab" />
    <MediaLibrary v-else />
  </div>
</template>
