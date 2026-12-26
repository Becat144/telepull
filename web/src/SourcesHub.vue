<script setup lang="ts">
import { computed, ref } from 'vue'
import { History, Library, Plus, Radio, SkipForward, SquarePlay } from 'lucide-vue-next'
import { dashboard } from './api'
import PageTabs, { type PageTabItem } from './PageTabs.vue'
import Sources from './Sources.vue'
import Scans from './Scans.vue'
import CatalogBrowser from './CatalogBrowser.vue'
import SkippedVideos from './SkippedVideos.vue'
import SourceBatchImportDrawer from './SourceBatchImportDrawer.vue'

type Tab = 'sources' | 'scans' | 'catalog' | 'skips'
const props = withDefaults(defineProps<{ tab?: Tab }>(), { tab: 'sources' })

const sourcesRef = ref<InstanceType<typeof Sources>>()
const scansRef = ref<InstanceType<typeof Scans>>()
const batchOpen = ref(false)

const tabs = computed<PageTabItem[]>(() => [
  { to: '/sources', label: '订阅源', icon: Radio, count: dashboard.value?.sources?.length || 0 },
  { to: '/sources/scans', label: '历史扫描', icon: History },
  { to: '/sources/catalog', label: '资源浏览', icon: SquarePlay },
  { to: '/sources/skips', label: '已跳过', icon: SkipForward },
])

const existingPeerKeys = computed(() => {
  return sourcesRef.value?.getPeerKeys() || []
})
</script>
<template>
  <div class="stack page-view">
    <div class="hub-bar">
      <PageTabs :items="tabs" aria-label="订阅与扫描分段" />

      <div class="hub-actions">
        <template v-if="props.tab === 'sources'">
          <button type="button" @click="batchOpen = true"><Library />批量订阅</button>
          <button type="button" class="primary" @click="sourcesRef?.add()"><Plus />添加订阅</button>
        </template>
        <button v-else-if="props.tab === 'scans'" type="button" class="primary" @click="scansRef?.openNew()">
          <Plus />新建扫描
        </button>
      </div>
    </div>

    <Scans v-if="props.tab === 'scans'" ref="scansRef" embedded />
    <Sources v-else-if="props.tab === 'sources'" ref="sourcesRef" embedded />
    <CatalogBrowser v-else-if="props.tab === 'catalog'" />
    <SkippedVideos v-else />

    <SourceBatchImportDrawer
      v-if="batchOpen"
      :existing-peer-keys="existingPeerKeys"
      @close="batchOpen = false"
      @committed="sourcesRef?.reload?.()"
    />
  </div>
</template>
