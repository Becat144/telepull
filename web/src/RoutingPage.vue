<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ChevronDown } from 'lucide-vue-next'
import { api, notify, post, refresh, run } from './api'
import { defaultRoutingConfig, type ReorgSummary, type Settings } from './models'
import RoutingRules from './RoutingRules.vue'
import ReorgDialog from './ReorgDialog.vue'
import Rules from './Rules.vue'
import RuleTemplatesPanel from './RuleTemplatesPanel.vue'
import type { Rule } from './models'

const values = ref<Settings>()
const savedSnapshot = ref('')
const busy = ref(false)
const reorgPreview = ref<ReorgSummary>()
const templateFilterRules = ref<Partial<Rule>>({})
const showTemplateFilter = ref(false)

const dirty = computed(() => Boolean(values.value && JSON.stringify(values.value.routing) !== savedSnapshot.value))

async function load() {
  const s = await api<Settings>('settings')
  if (!s.routing) s.routing = defaultRoutingConfig(true)
  if (!s.routing.saved_context_tag) {
    s.routing.saved_context_tag = { enabled: false, ttl_minutes: 10, reset_tags: ['结束', '重置', 'clear'] }
  }
  values.value = s
  savedSnapshot.value = JSON.stringify(s.routing)
  templateFilterRules.value = { ...s.rule }
}

onMounted(() => run(load))

async function save() {
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    const updated = await api<Settings>('settings', 'PUT', {
      ...values.value,
      frame_ancestors: undefined,
    })
    values.value = updated
    savedSnapshot.value = JSON.stringify(updated.routing)
    await refresh()
  }, '智能路由规则已保存')
  busy.value = false
}

async function previewGlobalReorg() {
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    reorgPreview.value = await post<ReorgSummary>('archive/reorg', {
      dry_run: true,
      source_id: 0,
      draft_routing: values.value!.routing,
    })
  })
  busy.value = false
}

async function confirmGlobalReorg() {
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<ReorgSummary>('archive/reorg', {
      dry_run: false,
      source_id: 0,
      plan_hash: reorgPreview.value?.plan_hash || '',
      apply_draft: true,
      draft_routing: values.value!.routing,
    })
    reorgPreview.value = res
    await load()
    await refresh()
    notify(`全局归档整理完成：移动 ${res.renamed} 项，刷新 ${res.refreshed} 项，跳过 ${res.skipped} 项${res.conflicts ? `，冲突 ${res.conflicts} 项` : ''}`)
  })
  busy.value = false
}
</script>
<template>
  <div class="stack page-view">
    <form v-if="values" class="stack" @submit.prevent="save">
      <RoutingRules v-model="values.routing" global :busy="busy" @reorg="previewGlobalReorg" />
      <div class="save-bar">
        <small v-if="dirty" class="warning">有未保存的路由规则改动</small>
        <small v-else>规则对新入库任务即时生效，存量视频可点击「预览并整理已下载文件」一键归档。</small>
        <button class="primary" :disabled="busy">{{ busy ? '保存中…' : '保存分类与路由规则' }}</button>
      </div>
    </form>

    <details class="disclosure-panel template-filter-box" :open="showTemplateFilter" @toggle="showTemplateFilter = ($event.target as HTMLDetailsElement).open">
      <summary>
        <span>模板附带的物理过滤条件（可选）</span>
        <span class="summary-meta">
          <span class="pill">{{ Object.keys(templateFilterRules).length ? '自定义过滤' : '引用全局过滤' }}</span>
          <ChevronDown class="disclosure-chevron" />
        </span>
      </summary>
      <Rules v-model="templateFilterRules" override />
    </details>

    <RuleTemplatesPanel
      :filter-rules="showTemplateFilter && Object.keys(templateFilterRules).length ? templateFilterRules : values?.rule"
      :routing="values?.routing"
    />

    <ReorgDialog
      :summary="reorgPreview"
      title="全局已下载文件整理"
      :busy="busy"
      :has-draft="true"
      @confirm="confirmGlobalReorg"
      @close="reorgPreview = undefined"
    />
  </div>
</template>
