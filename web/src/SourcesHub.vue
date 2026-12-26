<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Compass, History, Plus, Radio, SkipForward } from 'lucide-vue-next'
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
const route = useRoute()
const router = useRouter()

watch(
  [() => route.query.action, () => props.tab],
  async ([val, tab]) => {
    if ((val === 'add' && tab === 'sources') || (val === 'scan' && tab === 'scans')) {
      await nextTick()
      if (val === 'add') void sourcesRef.value?.add()
      else scansRef.value?.openNew()
      const rest = { ...route.query }
      delete rest.action
      void router.replace({ path: route.path, query: rest })
    }
  },
  { immediate: true },
)

const tabs = computed<PageTabItem[]>(() => [
  { to: '/sources', label: '订阅源', icon: Radio, count: dashboard.value?.sources?.length || 0 },
  { to: '/sources/scans', label: '历史扫描', icon: History },
  { to: '/sources/skips', label: '已跳过', icon: SkipForward },
])

const existingPeerKeys = computed(() => {
  return sourcesRef.value?.getPeerKeys() || []
})
</script>
<template>
  <div class="stack page-view">
    <div v-if="props.tab !== 'catalog'" class="hub-bar">
      <PageTabs :items="tabs" aria-label="频道订阅分段" />

      <div class="hub-actions">
        <template v-if="props.tab === 'sources'">
          <button type="button" @click="batchOpen = true"><Plus />批量订阅</button>
          <button type="button" class="primary" @click="sourcesRef?.add()"><Plus />添加订阅</button>
        </template>
        <button v-else-if="props.tab === 'scans'" type="button" class="primary" @click="scansRef?.openNew()">
          <Plus />新建扫描
        </button>
      </div>
    </div>

    <section v-if="props.tab === 'catalog'" class="panel catalog-head-panel">
      <div class="row split wrap">
        <div class="row catalog-head-title">
          <Compass />
          <div>
            <h2>订阅频道中的可下载视频</h2>
            <small class="muted">从已订阅频道的本地索引中搜索、筛选并批量挑选视频加入下载队列</small>
          </div>
        </div>
        <RouterLink to="/sources/scans" class="button"><History />历史扫描</RouterLink>
      </div>
    </section>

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

<style scoped>
.catalog-head-panel {
  padding: 18px 22px;
}
.catalog-head-title {
  gap: 12px;
}
.catalog-head-title > svg {
  width: 24px;
  height: 24px;
  color: var(--blue);
}
.catalog-head-panel h2 {
  font-size: 18px;
  margin-bottom: 4px;
}
@media (max-width: 660px) {
  .catalog-head-panel { padding: 14px; }
  .catalog-head-title { flex-wrap: nowrap; }
  .catalog-head-title > svg { flex: none; }
  .catalog-head-panel h2 { font-size: 16px; }
  .catalog-head-panel .button { width: 100%; }
}
</style>
