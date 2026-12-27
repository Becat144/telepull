<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Download, FileText, Search } from 'lucide-vue-next'
import { appUrl, query, usePage, when } from './api'
import { appEyebrow, currentPlatform } from './platform'
import type { Log } from './models'
import Pager from './Pager.vue'

const props = defineProps<{ embedded?: boolean }>()
const eyebrow = computed(() => `${appEyebrow(currentPlatform.value)} · 诊断追踪`)
const q = ref('')
const { rows, page, pages, total, load, loading } = usePage<Log>(() => 'logs' + query({ q: q.value }), 30)
onMounted(() => load())
</script>
<template>
  <div class="stack" :class="{ 'page-view': !props.embedded }">
    <div v-if="!props.embedded" class="page-head">
      <div>
        <span class="eyebrow">{{ eyebrow }}</span>
        <h2>系统日志</h2>
      </div>
      <a class="button" :href="appUrl('api/logs/export')" download><Download />下载脱敏诊断包</a>
    </div>

    <section class="panel">
      <form class="toolbar" @submit.prevent="load(1)">
        <label class="search"><Search /><input v-model.trim="q" placeholder="搜索分类或日志内容" aria-label="搜索日志"></label>
        <button class="primary" :disabled="loading">查询</button>
        <span class="pill push">共 {{ total }} 条</span>
        <a v-if="props.embedded" class="button" :href="appUrl('api/logs/export')" download><Download />导出诊断包</a>
      </form>
      <div v-for="log in rows" :key="log.id" class="record log">
        <span class="log-time">{{ when(log.created_at) }}</span>
        <span class="pill" :class="log.level.toLowerCase()">{{ log.level }}</span>
        <div class="grow">
          <strong>{{ log.category }}</strong> {{ log.message }}
          <details v-if="log.detail_json && log.detail_json !== '{}'">
            <summary>查看结构化详情</summary>
            <code>{{ log.detail_json }}</code>
          </details>
        </div>
      </div>
      <div v-if="!rows.length" class="empty">
        <FileText />
        <strong>{{ loading ? '正在加载日志…' : '暂无匹配的运行日志' }}</strong>
        <small v-if="!loading">可更换搜索关键词，或导出诊断包排查问题。</small>
      </div>
      <Pager :page :pages :total @change="load" />
    </section>
  </div>
</template>
