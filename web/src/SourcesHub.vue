<script setup lang="ts">
import { computed, ref } from 'vue'
import { History, Plus, Radio } from 'lucide-vue-next'
import { dashboard } from './api'
import PageTabs, { type PageTabItem } from './PageTabs.vue'
import Sources from './Sources.vue'
import Scans from './Scans.vue'

type Tab = 'sources' | 'scans'
const props = withDefaults(defineProps<{ tab?: Tab }>(), { tab: 'sources' })

const sourcesRef = ref<InstanceType<typeof Sources>>()
const scansRef = ref<InstanceType<typeof Scans>>()

const tabs = computed<PageTabItem[]>(() => [
  { to: '/sources', label: '订阅源', icon: Radio, count: dashboard.value?.sources?.length || 0 },
  { to: '/sources/scans', label: '历史扫描', icon: History },
])
</script>
<template>
  <div class="stack page-view">
    <div class="hub-bar">
      <PageTabs :items="tabs" aria-label="订阅与扫描分段" />

      <div class="hub-actions">
        <button v-if="props.tab === 'sources'" class="primary" @click="sourcesRef?.add()">
          <Plus />添加订阅
        </button>
        <button v-else class="primary" @click="scansRef?.openNew()">
          <Plus />新建扫描
        </button>
      </div>
    </div>

    <Scans v-if="props.tab === 'scans'" ref="scansRef" embedded />
    <Sources v-else ref="sourcesRef" embedded />
  </div>
</template>
