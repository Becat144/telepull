<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ArrowRight, Check, CheckCircle2, CloudDownload, FolderCheck, Globe, KeyRound, Link2, Search } from 'lucide-vue-next'
import { api, bytes, dashboard, notify, post, refresh, run } from './api'
import { currentMediaLibraryName } from './platform'
import { layouts, type QuickLinkEntryResult, type QuickLinkItem, type Settings } from './models'
import ProxyForm from './Proxy.vue'
import Account from './Account.vue'
import Directory from './Directory.vue'
import Layout from './Layout.vue'

const emit = defineEmits<{ close: [] }>()

const step = ref(1)
const busy = ref(false)
const settings = ref<Settings>()
const targetDir = ref('')
const mediaMode = ref('tvshow')
const namingTemplate = ref('')
const sampleLink = ref('')
const sampleItems = ref<QuickLinkItem[]>()
const sampleResults = ref<QuickLinkEntryResult[]>()
const sampleEnqueued = ref(false)

const proxyDone = computed(() => Boolean(dashboard.value?.onboarding?.proxy_ok))
const tgDone = computed(() => Boolean(dashboard.value?.telegram?.online))
const dirDone = computed(() => Boolean(dashboard.value?.onboarding?.target_writable))
const firstDone = computed(() => sampleEnqueued.value || Boolean(dashboard.value?.onboarding?.has_completed_task))

onMounted(() => {
  if (tgDone.value && !dirDone.value) step.value = 3
  else if (tgDone.value && dirDone.value) step.value = 4
  void loadSettings()
})

watch(tgDone, (online, prev) => {
  if (online && !prev && step.value === 2) {
    step.value = 3
    void loadSettings()
  }
})

async function loadSettings() {
  await run(async () => {
    const s = await api<Settings>('settings')
    settings.value = s
    targetDir.value = s.default_target || ''
    mediaMode.value = s.media_mode || 'tvshow'
    namingTemplate.value = s.naming_template || ''
  })
}

async function saveDirectoryAndNext() {
  if (!settings.value || busy.value) return
  if (!targetDir.value.trim()) {
    notify('请先选择一个已授权的可写共享目录', true)
    return
  }
  busy.value = true
  const ok = await run(async () => {
    await post('fs/probe', { path: targetDir.value })
    const updated = await api<Settings>('settings', 'PUT', {
      ...settings.value,
      default_target: targetDir.value,
      media_mode: mediaMode.value,
      naming_template: namingTemplate.value,
      frame_ancestors: undefined,
    })
    settings.value = updated
    await refresh()
  }, '归档目录探测通过并已保存')
  busy.value = false
  if (ok) step.value = 4
}

async function parseAndDownloadSample() {
  if (!sampleLink.value.trim() || busy.value) return
  busy.value = true
  await run(async () => {
    const p = await post<{ items: QuickLinkItem[]; results: QuickLinkEntryResult[] }>('quick-download/parse', {
      links: sampleLink.value,
      include_group: true,
      allow_partial: true,
      priority: 10,
    })
    sampleItems.value = p.items || []
    sampleResults.value = p.results || []
    if (!sampleItems.value.length) {
      const reason = sampleResults.value[0]?.reason || '未解析到可下载的视频'
      notify(reason, true)
      return
    }
    const res = await post<{ enqueued: number; skipped_duplicate: number }>('quick-download', {
      links: sampleLink.value,
      include_group: true,
      allow_partial: true,
      priority: 10,
    })
    sampleEnqueued.value = res.enqueued > 0 || res.skipped_duplicate > 0
    await refresh()
    notify(res.enqueued > 0 ? `已将 ${res.enqueued} 个测试视频加入下载队列` : '该测试视频已在队列或已归档')
  })
  busy.value = false
}
</script>
<template>
  <div class="stack">
    <div class="steps">
      <button type="button" :class="{ active: step === 1 }" @click="step = 1">
        <b><Check v-if="proxyDone && step > 1" /><template v-else>1</template></b>
        网络与代理
      </button>
      <button type="button" :class="{ active: step === 2 }" @click="step = 2">
        <b><Check v-if="tgDone" /><template v-else>2</template></b>
        Telegram 授权
      </button>
      <button type="button" :class="{ active: step === 3 }" @click="step = 3">
        <b><Check v-if="dirDone && step > 3" /><template v-else>3</template></b>
        归档目录
      </button>
      <button type="button" :class="{ active: step === 4 }" @click="step = 4">
        <b><Check v-if="firstDone" /><template v-else>4</template></b>
        首片入库
      </button>
    </div>

    <!-- Step 1: 网络与代理 -->
    <div v-if="step === 1" class="stack">
      <div class="inset dialog-section">
        <span class="heading-with-icon"><Globe /><strong>第 1 步：配置网络与代理</strong></span>
        <small>配置直连、外部代理或内置代理核心，测试连通后进入授权。</small>
      </div>
      <ProxyForm wizard @next="step = 2" />
      <div class="row end">
        <button type="button" class="primary" @click="step = 2">下一步：授权 Telegram <ArrowRight /></button>
      </div>
    </div>

    <!-- Step 2: Telegram 授权 -->
    <div v-else-if="step === 2" class="stack">
      <div class="inset dialog-section">
        <span class="heading-with-icon"><KeyRound /><strong>第 2 步：授权 Telegram 账号</strong></span>
        <small>默认仅需扫码登录 1 次；短时断线支持 20 秒内自动重连恢复。</small>
      </div>
      <Account />
      <div class="modal-footer">
        <button type="button" @click="step = 1">上一步</button>
        <button type="button" class="primary" :disabled="!tgDone" @click="step = 3; loadSettings()">
          下一步：设置归档目录 <ArrowRight />
        </button>
      </div>
    </div>

    <!-- Step 3: 归档目录与布局 -->
    <div v-else-if="step === 3" class="stack">
      <div class="inset dialog-section">
        <span class="heading-with-icon"><FolderCheck /><strong>第 3 步：选择归档共享目录与媒体库布局</strong></span>
        <small>保存前会自动探测目录可写性与原子防覆盖发布能力。</small>
      </div>
      <Directory v-model="targetDir" />
      <Layout v-model:layout="mediaMode" v-model:template="namingTemplate" collapse-template />
      <div class="modal-footer">
        <button type="button" @click="step = 2">上一步</button>
        <button type="button" @click="step = 4">跳过此步</button>
        <button type="button" class="primary" :disabled="busy || !settings" @click="saveDirectoryAndNext">
          {{ busy ? '正在探测并保存…' : '检测目录并保存' }} <ArrowRight />
        </button>
      </div>
    </div>

    <!-- Step 4: 首片入库 -->
    <div v-else class="stack">
      <div class="inset dialog-section">
        <span class="heading-with-icon"><CloudDownload /><strong>第 4 步：首片入库体验（可选）</strong></span>
        <small>粘贴一条短视频消息链接验证「解析 → 下载 → NFO 生成」全链路。</small>
      </div>

      <label>测试视频消息链接
        <input v-model.trim="sampleLink" placeholder="https://t.me/频道名/123 或 https://t.me/c/频道ID/45">
      </label>

      <div v-if="sampleItems?.length" class="inset stack tight">
        <div class="row split wrap">
          <strong>已解析 {{ sampleItems.length }} 个视频（{{ bytes(sampleItems.reduce((s, i) => s + i.file_size, 0)) }}）</strong>
          <span class="pill completed"><CheckCircle2 />{{ sampleEnqueued ? '已入队' : '可入队' }}</span>
        </div>
        <small v-for="item in sampleItems" :key="item.peer_key + ':' + item.msg_id" class="mono path-line">
          {{ item.title }} → {{ item.resolved_target }} ({{ layouts[item.resolved_mode] || item.resolved_mode }})
        </small>
      </div>

      <div class="notice ok stack tight">
        <strong class="notice-title"><Link2 />媒体库添加指引</strong>
        <small>视频将归档到 <code>{{ targetDir || dashboard?.onboarding?.target_dir || '已授权共享目录' }}</code>。在{{ currentMediaLibraryName }}中添加该目录的读取权限，并开启本地 NFO 元数据读取即可自动展示标题与海报。</small>
      </div>

      <div class="modal-footer">
        <button type="button" @click="step = 3">上一步</button>
        <button type="button" :disabled="busy || !sampleLink" @click="parseAndDownloadSample">
          <Search />{{ busy ? '处理中…' : '解析并试下载' }}
        </button>
        <button type="button" class="primary" @click="emit('close')">
          {{ firstDone ? '完成向导，进入管理台' : '暂不下载，进入管理台' }}
        </button>
      </div>
    </div>
  </div>
</template>
