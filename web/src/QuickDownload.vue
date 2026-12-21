<script setup lang="ts">
import { ref } from 'vue'
import { CheckCircle2, CloudDownload, Link2, Search } from 'lucide-vue-next'
import { bytes, duration, notify, post, refresh, run } from './api'
import { layouts, type QuickLinkItem } from './models'
import Drawer from './Drawer.vue'
import Directory from './Directory.vue'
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

async function parse() {
  if (!links.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{ items: QuickLinkItem[] }>('quick-download/parse', {
      links: links.value,
      include_group: includeGroup.value,
      target_dir: targetDir.value,
      media_mode: mediaMode.value,
      category: category.value,
      priority: boost.value ? 10 : 0,
    })
    parsed.value = res.items || []
  })
  busy.value = false
}

async function submit() {
  if (!links.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    const res = await post<{ enqueued: number; skipped_duplicate: number }>('quick-download', {
      links: links.value,
      include_group: includeGroup.value,
      target_dir: targetDir.value,
      media_mode: mediaMode.value,
      category: category.value,
      priority: boost.value ? 10 : 0,
    })
    await refresh()
    const dupMsg = res.skipped_duplicate ? `（跳过重复 ${res.skipped_duplicate} 条）` : ''
    notify(`已加入下载队列 ${res.enqueued} 个视频${dupMsg}`)
    emit('close')
    if (res.enqueued > 0) void router.push('/tasks')
  })
  busy.value = false
}
</script>
<template>
  <Drawer title="单链接随手下" @close="emit('close')">
    <div class="stack">
      <small>
        无需订阅整个频道，粘贴一条或多条 Telegram 视频链接（支持公开频道 <code>https://t.me/频道名/123</code> 及已加入的私有频道 <code>https://t.me/c/123456/78</code>），自动套用 #标签 分类并归档。
      </small>

      <label>Telegram 视频消息链接（支持多行批量粘贴，最多 50 条）
        <textarea
          v-model="links"
          rows="4"
          placeholder="https://t.me/example_channel/1024&#10;https://t.me/c/1234567890/88"
          @input="parsed = undefined"
        />
      </label>

      <div class="row" style="gap:16px;flex-wrap:wrap">
        <label class="check">
          <input v-model="includeGroup" type="checkbox" @change="parsed = undefined">
          若属于多视频合集，一并拉取整组视频
        </label>
        <label class="check">
          <input v-model="boost" type="checkbox">
          优先置顶下载
        </label>
      </div>

      <details>
        <summary>可选 · 指定本次归档目录、分类或影视布局（留空自动按 #标签 路由）</summary>
        <div class="stack" style="margin-top:10px">
          <Directory v-model="targetDir" optional />
          <div class="grid2">
            <label>指定分类子目录
              <input v-model.trim="category" placeholder="留空自动识别 #标签" @input="parsed = undefined">
            </label>
            <label>归档布局
              <select v-model="mediaMode" @change="parsed = undefined">
                <option value="">跟随频道/全局默认</option>
                <option v-for="(text, k) in layouts" :key="k" :value="k">{{ text }}</option>
              </select>
            </label>
          </div>
        </div>
      </details>

      <div v-if="parsed" class="inset stack tight">
        <div class="row split">
          <strong>解析到 {{ parsed.length }} 个视频（共 {{ bytes(parsed.reduce((s, i) => s + i.file_size, 0)) }}）</strong>
          <span class="pill completed"><CheckCircle2 style="width:13px;height:13px" />可入队</span>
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
          <small class="mono path-line">目标：{{ item.resolved_target }}{{ item.matched_category ? ' / ' + item.matched_category : '' }} ({{ layouts[item.resolved_mode] || item.resolved_mode }})</small>
        </article>
      </div>
    </div>

    <template #footer>
      <button type="button" :disabled="busy || !links.trim()" @click="parse">
        <Search />{{ busy && !parsed ? '解析中…' : '解析预览' }}
      </button>
      <button class="primary" type="button" :disabled="busy || !links.trim()" @click="submit">
        <CloudDownload /><Link2 v-if="false" />{{ busy && parsed ? '入队中…' : '立即加入下载队列' }}
      </button>
    </template>
  </Drawer>
</template>
