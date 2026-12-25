<script setup lang="ts">
import { ref } from 'vue'
import { ArrowUpRight, CheckCircle2, CloudDownload, Link2, Search } from 'lucide-vue-next'
import { bytes, duration, notify, post, refresh, run } from './api'
import { layouts, type QuickLinkEntryResult, type QuickLinkItem } from './models'
import Drawer from './Drawer.vue'
import Directory from './Directory.vue'
import { videoStorage } from './videoStorage'
import { useRouter } from 'vue-router'

const emit = defineEmits<{ close: [] }>()
const router = useRouter()

const links = ref('')
const includeGroup = ref(true)
const targetDir = ref('')
const mediaMode = ref('')
const category = ref('')
const boost = ref(true)
const busy = ref(false)
const parsed = ref<QuickLinkItem[]>()
const results = ref<QuickLinkEntryResult[]>()

const entryStatusText: Record<QuickLinkEntryResult['status'], string> = {
  ready: '可入队',
  duplicate: '已归档过',
  no_video: '无视频',
  no_access: '无权限/未加入',
  invalid: '格式无效',
}
const entryStatusClass: Record<QuickLinkEntryResult['status'], string> = {
  ready: 'completed',
  duplicate: 'warn',
  no_video: 'failed',
  no_access: 'failed',
  invalid: 'failed',
}

async function parse() {
  if (!links.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{ items: QuickLinkItem[]; results?: QuickLinkEntryResult[] }>('quick-download/parse', {
      links: links.value,
      include_group: includeGroup.value,
      target_dir: targetDir.value,
      media_mode: mediaMode.value,
      category: category.value,
      priority: boost.value ? 10 : 0,
      allow_partial: true,
    })
    parsed.value = res.items || []
    results.value = res.results || []
  })
  busy.value = false
}

async function submit() {
  if (!links.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{
      enqueued: number
      skipped_duplicate: number
      failed_count?: number
      results?: QuickLinkEntryResult[]
    }>('quick-download', {
      links: links.value,
      include_group: includeGroup.value,
      target_dir: targetDir.value,
      media_mode: mediaMode.value,
      category: category.value,
      priority: boost.value ? 10 : 0,
      allow_partial: true,
    })
    results.value = res.results || []
    await refresh()
    const failed = (res.results || []).filter(r => ['invalid', 'no_access', 'no_video'].includes(r.status))
    const dupMsg = res.skipped_duplicate ? `，跳过重复 ${res.skipped_duplicate} 条` : ''
    if (failed.length) {
      links.value = failed.map(r => r.raw_link).join('\n')
      parsed.value = undefined
      notify(`已入队 ${res.enqueued} 个${dupMsg}，${failed.length} 条链接解析失败，已保留在输入框`, res.enqueued === 0)
      return
    }
    notify(`已加入下载队列 ${res.enqueued} 个视频${dupMsg}`)
    emit('close')
    if (res.enqueued > 0) void router.push('/tasks')
  })
  busy.value = false
}
function openShortcutSettings() {
  emit('close')
  void router.push('/settings/security')
}
</script>
<template>
  <Drawer title="单链接随手下" @close="emit('close')">
    <div class="stack">
      <div class="row split gap-8">
        <small class="grow">
          粘贴一条或多条 Telegram 视频链接（公开频道 <code>t.me/频道名/123</code> 或私有频道 <code>t.me/c/频道ID/78</code>），自动套用 #标签 分类归档。
        </small>
        <button type="button" class="plain link" @click="openShortcutSettings">
          <Link2 />快捷指令令牌<ArrowUpRight />
        </button>
      </div>

      <label>Telegram 视频消息链接（支持多行批量粘贴，最多 50 条）
        <textarea
          v-model="links"
          rows="4"
          placeholder="https://t.me/example_channel/1024&#10;https://t.me/c/1234567890/88"
          @input="parsed = undefined; results = undefined"
        />
      </label>

      <div class="row gap-16">
        <label class="check">
          <input v-model="includeGroup" type="checkbox" @change="parsed = undefined; results = undefined">
          若属于多视频合集，一并拉取整组视频
        </label>
        <label class="check">
          <input v-model="boost" type="checkbox">
          优先置顶下载
        </label>
      </div>

      <details>
        <summary>可选 · 指定本次归档目录、分类或影视布局（留空自动按 #标签 路由）</summary>
        <div class="stack mt-2">
          <Directory v-model="targetDir" optional />
          <div class="grid2">
            <label>指定分类子目录
              <input v-model.trim="category" placeholder="留空自动识别 #标签" @input="parsed = undefined; results = undefined">
            </label>
            <label>归档布局
              <select v-model="mediaMode" @change="parsed = undefined; results = undefined">
                <option value="">跟随频道/全局默认</option>
                <option v-for="(text, k) in layouts" :key="k" :value="k">{{ text }}</option>
              </select>
            </label>
          </div>
        </div>
      </details>

      <div v-if="results?.some(r => ['invalid', 'no_access', 'no_video'].includes(r.status))" class="inset stack tight">
        <strong>逐条解析结果（{{ results.filter(r => r.status === 'ready').length }} 条可入队 · {{ results.filter(r => ['invalid', 'no_access', 'no_video'].includes(r.status)).length }} 条失败）</strong>
        <div v-for="(r, idx) in results" :key="idx" class="row split gap-8">
          <code class="path-line link-code">{{ r.raw_link }}</code>
          <div class="row gap-6">
            <span class="pill" :class="entryStatusClass[r.status]">{{ entryStatusText[r.status] }}</span>
            <small v-if="r.reason" class="danger">{{ r.reason }}</small>
          </div>
        </div>
      </div>

      <div v-if="parsed?.length" class="inset stack tight">
        <div class="row split">
          <strong>解析到 {{ parsed.length }} 个视频（共 {{ bytes(parsed.reduce((s, i) => s + i.file_size, 0)) }}）</strong>
          <span class="pill completed"><CheckCircle2 />可入队</span>
        </div>
        <article v-for="item in parsed" :key="item.peer_key + ':' + item.msg_id" class="rule-card stack tight">
          <div class="row split">
            <strong class="clip">{{ item.title }}</strong>
            <span v-if="item.already_exists" class="pill warn">已归档过</span>
            <span v-else-if="item.matched_category" class="pill completed">#{{ item.matched_category }}</span>
          </div>
          <small>
            {{ item.channel_title }} · #{{ item.msg_id }}
            <template v-if="item.part_total > 1"> · 合集 P{{ item.part_index }}/{{ item.part_total }}</template>
            · {{ bytes(item.file_size) }}
            <template v-if="item.duration_sec"> · {{ duration(item.duration_sec) }}</template>
            <template v-if="item.height"> · {{ item.height }}p</template>
          </small>
          <small v-if="item.destination?.issue" class="warning">{{ item.destination.issue }}</small>
          <small v-else-if="item.destination?.provider">预计直传至 {{ videoStorage('', item.destination.provider).label }}</small>
          <small v-else class="mono path-line">{{ videoStorage(item.resolved_target).label }} · {{ item.resolved_target }}{{ item.matched_category ? ' / ' + item.matched_category : '' }} ({{ layouts[item.resolved_mode] || item.resolved_mode }})</small>
        </article>
      </div>
    </div>

    <template #footer>
      <button type="button" :disabled="busy || !links.trim()" @click="parse">
        <Search />{{ busy && !parsed ? '解析中…' : '解析预览' }}
      </button>
      <button class="primary" type="button" :disabled="busy || !links.trim()" @click="submit">
        <CloudDownload />{{ busy && parsed ? '入队中…' : '立即加入下载队列' }}
      </button>
    </template>
  </Drawer>
</template>

<style scoped>
.link-code { font-size: 12px }
</style>
