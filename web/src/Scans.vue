<script setup lang="ts">
import { ask } from './confirm'
import { computed, onMounted, ref, watch } from 'vue'
import { History, Pause, Play, Plus, X } from 'lucide-vue-next'
import { bytes, dashboard, onPush, post, repeat, run, usePage, when } from './api'
import { modes, reasons, statuses, type Preview, type Scan } from './models'
import Drawer from './Drawer.vue'

const { rows, load, loading } = usePage<Scan>(() => 'scans')
const selected = Number(new URLSearchParams(location.search).get('source'))
const open = ref(!!selected)
const form = ref({ source_id: selected || dashboard.value?.sources?.[0]?.id || 0, mode: 'recent_n', recent: 100, from_id: 1, to_id: 100, from: '', to: '' })
const preview = ref<Preview>()
const busy = ref(false)
const payload = computed(() => {
  const { source_id, mode, from, to, recent, from_id, to_id } = form.value
  const base = { source_id, mode }
  if (mode === 'date_range') return { ...base, from_date: new Date(from + 'T00:00:00').getTime() / 1000, to_date: new Date(to + 'T23:59:59').getTime() / 1000 }
  if (mode === 'msg_id_range') return { ...base, from_id, to_id }
  if (mode === 'recent_n') return { ...base, recent }
  return base
})
watch(payload, () => { preview.value = undefined })
onMounted(() => load())
onPush(({ type }) => { if (type === 'scan_progress' && !loading.value) void load() })
repeat(() => { if (!loading.value && !document.hidden) void load() }, 4000)

async function submit() {
  if (busy.value || !form.value.source_id) return
  busy.value = true
  const start = !!preview.value
  const body = payload.value
  await run(async () => {
    if (start) {
      await post('scans', body)
      open.value = false
      preview.value = undefined
      await load(1)
    } else {
      const result = await post<Preview>('scans/preview', body)
      if (body === payload.value && open.value) preview.value = result
    }
  }, start ? '历史扫描已创建' : undefined)
  busy.value = false
}
async function act(id: number, action: string) {
  if (action === 'cancel' && !await ask('取消此扫描？已进入下载队列的任务会保留。')) return
  busy.value = true
  await run(async () => { await post('scans/' + id + '/' + action); await load() })
  busy.value = false
}
</script>
<template>
  <div class="stack page-view">
    <div class="page-head">
      <div>
        <span class="eyebrow">飞牛应用 · 历史回溯</span>
        <h2>扫描任务</h2>
      </div>
      <button class="primary" @click="open = true; preview = undefined"><Plus />新建扫描</button>
    </div>

    <section class="panel">
      <div class="toolbar">
        <h2 class="heading-with-icon"><History />扫描记录</h2>
        <span class="pill push">共 {{ rows.length }} 条记录</span>
      </div>
      <article v-for="s in rows" :key="s.id" class="scan">
        <div class="row">
          <strong>{{ dashboard?.sources?.find(a => a.id === s.source_id)?.title || '订阅 #' + s.source_id }}</strong>
          <span class="pill" :class="s.status">{{ statuses[s.status] || s.status }}</span>
          <div v-if="!['cancelled', 'completed'].includes(s.status)" class="actions push">
            <button v-if="s.status === 'paused'" :disabled="busy" @click="act(s.id, 'resume')"><Play />恢复</button>
            <button v-else :disabled="busy" @click="act(s.id, 'pause')"><Pause />暂停</button>
            <button :disabled="busy" @click="act(s.id, 'cancel')"><X />取消</button>
          </div>
        </div>
        <small>#{{ s.id }} · {{ modes[s.mode] }} · {{ when(s.created_at) }}</small>
        <progress max="100" :value="s.progress" />
        <div class="row" style="gap:8px">
          <span class="pill downloading">{{ Math.round(s.progress) }}%</span>
          <span class="pill">已扫描 {{ s.scanned_count }}</span>
          <span class="pill completed">匹配 {{ s.matched_count }}</span>
          <span class="pill">跳过 {{ s.skipped_count }}</span>
        </div>
        <div v-if="s.skipped && Object.keys(s.skipped).length" class="row" style="margin-top:8px;gap:6px">
          <small v-for="(count, reason) in s.skipped" :key="reason" class="pill">{{ reasons[reason] || reason }} {{ count }}</small>
        </div>
        <p v-if="s.error_msg" class="danger" style="margin-top:6px">{{ s.error_msg }}</p>
      </article>
      <div v-if="!rows.length" class="empty">
        <History />
        <span>{{ loading ? '正在读取记录…' : '尚无扫描记录。先预览匹配结果，再将历史视频加入队列。' }}</span>
        <button class="primary" @click="open = true; preview = undefined"><Plus />新建扫描</button>
      </div>
    </section>

  <Drawer v-if="open" title="新建历史扫描" @close="open = false">
    <div v-if="!dashboard?.sources?.length" class="empty">
      <History />
      <span>请先添加至少一个订阅源</span>
      <RouterLink to="/sources" class="button primary">前往订阅源</RouterLink>
    </div>
    <form v-else id="scan" class="stack" @submit.prevent="submit">
      <label>订阅源
        <select v-model="form.source_id" required>
          <option v-for="s in dashboard.sources" :key="s.id" :value="s.id">{{ s.title }}</option>
        </select>
      </label>
      <label>扫描范围
        <select v-model="form.mode">
          <option v-for="(text, mode) in modes" :key="mode" :value="mode">{{ text }}</option>
        </select>
      </label>
      <label v-if="form.mode === 'recent_n'">最近消息条数<input v-model.number="form.recent" type="number" min="1" required></label>
      <div v-if="form.mode === 'date_range'" class="grid2">
        <label>开始日期<input v-model="form.from" type="date" required></label>
        <label>结束日期<input v-model="form.to" type="date" :min="form.from" required></label>
      </div>
      <div v-if="form.mode === 'msg_id_range'" class="grid2">
        <label>起始消息 ID<input v-model.number="form.from_id" type="number" min="1" required></label>
        <label>结束消息 ID<input v-model.number="form.to_id" type="number" :min="form.from_id" required></label>
      </div>
      <div v-if="preview" class="inset stack tight">
        <h2>预计匹配 {{ preview.matched }} 条 · {{ bytes(preview.bytes) }}</h2>
        <span>已扫描 {{ preview.scanned }} 条，消息上界 #{{ preview.upper_bound_msg_id }}</span>
        <div class="row" style="gap:6px">
          <span v-for="(count, reason) in preview.skipped" :key="reason" class="pill">{{ reasons[reason] || reason }} {{ count }}</span>
        </div>
        <small>预览未写入队列。实际入队数量会受新消息和重复文件影响。</small>
      </div>
      <small v-else>预览只统计匹配结果。消息较多时可能需要几分钟。</small>
    </form>
    <template #footer>
      <button type="button" @click="open = false">关闭</button>
      <button class="primary" form="scan" :disabled="busy || !form.source_id">{{ busy ? '处理中…' : preview ? '确认扫描并入队' : '预览结果' }}</button>
    </template>
  </Drawer>
  </div>
</template>
