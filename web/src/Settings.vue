<script setup lang="ts">
import { ask } from './confirm'
import { onMounted, ref } from 'vue'
import { Filter, FolderSearch, Globe, HardDrive, KeyRound, LockKeyhole, ShieldCheck, SlidersHorizontal } from 'lucide-vue-next'
import { api, notify, post, refresh, run, signOut, transportSecure } from './api'
import type { ReorgSummary, Settings } from './models'
import Directory from './Directory.vue'
import Layout from './Layout.vue'
import Rules from './Rules.vue'
import Categories from './Categories.vue'
import Account from './Account.vue'
import ProxyForm from './Proxy.vue'
import FileIndex from './FileIndex.vue'

const tabs = [
  { name: '下载与归档', icon: HardDrive },
  { name: '网络与代理', icon: Globe },
  { name: 'Telegram 账号', icon: KeyRound },
  { name: '文件索引', icon: FolderSearch },
  { name: '管理安全', icon: ShieldCheck },
]
const tab = ref(0)
const values = ref<Settings>()
const origins = ref('')
const current = ref('')
const password = ref('')
const confirmPassword = ref('')
const busy = ref(false)

onMounted(() => run(async () => {
  values.value = await api<Settings>('settings')
  if (!values.value.categories) values.value.categories = { enabled: false, fallback_mode: 'uncategorized', uncategorized: '未分类', rules: [] }
  origins.value = (values.value.frame_ancestors || []).join('\n')
}))
async function save() {
  if (!values.value || busy.value) return
  busy.value = true
  await run(async () => {
    const body = tab.value === 4 ? { frame_ancestors: origins.value.split('\n').map(s => s.trim()).filter(Boolean) } : { ...values.value, frame_ancestors: undefined }
    const updated = await api<Settings>('settings', 'PUT', body)
    if (tab.value !== 4) values.value = updated
    await refresh()
  }, '设置已保存')
  busy.value = false
}
async function reorg() {
  if (!values.value || busy.value) return
  if (!await ask('将先保存当前设置，再按最新命名与 #标签 分类规则移动已下载完成的视频和 .nfo（不会重复下载）。继续？')) return
  busy.value = true
  await run(async () => {
    const updated = await api<Settings>('settings', 'PUT', { ...values.value, frame_ancestors: undefined })
    values.value = updated
    const res = await post<ReorgSummary>('archive/reorg', { dry_run: false })
    await refresh()
    notify(`整理完成：移动 ${res.renamed} 项，刷新 NFO ${res.refreshed} 项，跳过 ${res.skipped} 项`)
  })
  busy.value = false
}
async function logout(all: boolean) {
  if (busy.value || (all && !await ask('确定让所有设备退出管理台，包括此设备？'))) return
  busy.value = true
  await run(async () => {
    if (!all && password.value !== confirmPassword.value) throw new Error('两次新密码输入不一致')
    if (all) await post('auth/logout-all')
    else await post('auth/password', { old_password: current.value, new_password: password.value })
    signOut()
  }, all ? '已退出全部设备' : '密码已修改，请重新登录')
  busy.value = false
}
</script>
<template>
  <div class="stack">
    <div v-if="!transportSecure" class="notice warn">当前使用 HTTP，管理员密码、代理地址和验证码会明文传输，建议通过 HTTPS 访问。</div>

    <div class="row">
      <nav class="tabs" aria-label="系统设置分组">
        <button v-for="(item, i) in tabs" :key="item.name" :class="{ chosen: tab === i }" :aria-pressed="tab === i" @click="tab = i">
          <component :is="item.icon" /><span>{{ item.name }}</span>
        </button>
      </nav>
    </div>

    <form v-if="tab === 0 && values" class="settings-grid" @submit.prevent="save">
      <section class="panel stack">
        <h2 class="heading-with-icon"><SlidersHorizontal />下载与存储</h2>
        <div class="grid2">
          <label>同时下载数<input v-model.number="values.limit" min="1" max="32" type="number" required></label>
          <label>单文件线程数<input v-model.number="values.threads" min="1" max="64" type="number" required></label>
        </div>
        <label>磁盘预留空间 (MB)<input v-model.number="values.min_free_mb" type="number" min="0" required></label>
        <Directory v-model="values.default_target" optional />
        <Layout v-model:layout="values.media_mode" v-model:template="values.naming_template" />
        <label>FFmpeg 路径<input v-model.trim="values.ffmpeg_path" placeholder="留空自动查找"></label>
        <small>目录、布局和模板用于新订阅。修改后不会自动迁移已有文件（可在下方手动整理）。</small>
      </section>
      <section class="panel stack">
        <h2 class="heading-with-icon"><Filter />全局过滤规则</h2>
        <Rules v-model="values.rule" />
        <div class="row end">
          <button class="primary" :disabled="busy">保存下载与归档设置</button>
        </div>
      </section>
      <Categories v-model="values.categories" :busy="busy" @reorg="reorg" />
    </form>

    <ProxyForm v-if="tab === 1" />

    <section v-if="tab === 2" class="panel stack">
      <h2 class="heading-with-icon"><KeyRound />Telegram 账号与会话</h2>
      <Account />
    </section>

    <FileIndex v-if="tab === 3" />

    <div v-if="tab === 4" class="settings-grid">
      <form class="panel stack" @submit.prevent="logout(false)">
        <h2 class="heading-with-icon"><LockKeyhole />修改管理员密码</h2>
        <label>当前密码<input v-model="current" autocomplete="current-password" type="password" required></label>
        <label>新密码<input v-model="password" autocomplete="new-password" type="password" required></label>
        <label>确认新密码<input v-model="confirmPassword" autocomplete="new-password" type="password" required></label>
        <small>修改后所有设备需要重新登录。</small>
        <div class="row split">
          <button class="btn-danger danger" type="button" :disabled="busy" @click="logout(true)">退出全部设备</button>
          <button class="primary" :disabled="busy">修改密码</button>
        </div>
      </form>
      <form class="panel stack" @submit.prevent="save">
        <h2 class="heading-with-icon"><ShieldCheck />飞牛内嵌访问</h2>
        <label>可信来源<textarea v-model="origins" rows="5" placeholder="https://nas.example.com"></textarea></label>
        <small>每行填写一个完整来源，包含协议和非默认端口。留空仅允许同源内嵌。</small>
        <div class="row end">
          <button class="primary" :disabled="busy || !values">保存可信来源</button>
        </div>
      </form>
    </div>
  </div>
</template>
