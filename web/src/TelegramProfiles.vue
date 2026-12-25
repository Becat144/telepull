<script setup lang="ts">
import { nextTick, onMounted, ref } from 'vue'
import { Plus, Users } from 'lucide-vue-next'
import { api, profileBase, profileId, profiles, refreshProfiles, run, type TelegramProfile } from './api'
import { ask } from './confirm'

const dedup = ref<boolean>()
onMounted(() => run(async () => {
  dedup.value = (await api<{enabled:boolean}>('profiles/dedup')).enabled
}))
async function toggleDedup() {
  busy.value = true
  await run(async () => {
    dedup.value = (await api<{enabled:boolean}>('profiles/dedup', 'PUT', {enabled: !dedup.value})).enabled
  })
  busy.value = false
}
const editing = ref<string>()
const name = ref('')
const input = ref<HTMLInputElement>()
const busy = ref(false)
async function edit(p?: TelegramProfile) {
  editing.value = p?.id || ''
  name.value = p?.name || ''
  await nextTick()
  input.value?.focus()
}
async function submit() {
  if (busy.value || editing.value === undefined || !name.value.trim()) return
  const id = editing.value
  busy.value = true
  await run(async () => {
    const saved = await api<{ id: string }>(id ? 'profiles/' + id : 'profiles', id ? 'PUT' : 'POST', { name: name.value.trim() })
    editing.value = undefined
    if (!id) location.assign(profileBase(saved.id) + 'connect/account')
    else await refreshProfiles()
  })
  busy.value = false
}
async function toggle(p: TelegramProfile) {
  if (busy.value) return
  if (p.running && !await ask('停用“' + p.name + '”会停止该账号的扫描和下载。登录会话、订阅和任务会保留，其他账号继续运行。')) return
  busy.value = true
  await run(async () => {
    await api('profiles/' + p.id, 'PUT', { enabled: !p.running })
    await refreshProfiles()
  })
  busy.value = false
}
async function remove(p: TelegramProfile) {
  if (busy.value || p.id === 'main') return
  const tip = p.running
    ? `删除“${p.name}”会立即停止该账号的扫描和下载，并清除其登录会话、订阅与任务记录。已下载的视频文件不会被删除。`
    : `删除“${p.name}”将清除其登录会话、订阅与任务记录，且不可恢复。已下载的视频文件不会被删除。`
  if (!await ask(tip)) return
  busy.value = true
  await run(async () => {
    await api('profiles/' + p.id, 'DELETE')
    if (p.id === profileId) {
      location.assign(profileBase('main') + 'connect/account')
      return
    }
    await refreshProfiles()
  }, `已删除账号“${p.name}”`)
  busy.value = false
}
</script>

<template>
  <section class="panel stack">
    <div class="panel-head">
      <h2 class="heading-with-icon"><Users />多账号管理</h2>
      <button type="button" class="primary" :disabled="busy || editing !== undefined" @click="edit()"><Plus />添加账号</button>
    </div>
    <small>各账号独立订阅和下载，切换后其他账号继续运行。可在新标签页打开其他账号。</small>
    <div class="inset row split">
      <div class="grow"><strong>跨账号视频去重</strong>
        <small>新任务按 Telegram 文件标识比对运行中账号的队列和入库记录。跳过重复项，保留已有任务和手动重下。</small>
      </div>
      <div class="row gap-8 flex-nowrap">
        <small class="dedup-state">{{ dedup === undefined ? '读取中' : dedup ? '已开启' : '已关闭' }}</small>
        <button type="button" role="switch" aria-label="跨账号视频去重" class="switch" :aria-checked="!!dedup" :disabled="busy || dedup === undefined" @click="toggleDedup" />
      </div>
    </div>
    <div class="record-list">
      <div v-for="p in profiles" :key="p.id" class="record profile-row">
        <div class="grow">
          <div class="row">
            <strong>{{ p.name }}</strong>
            <span class="pill" :class="p.online ? 'completed' : p.enabled ? 'warn' : ''">
              {{ p.online ? '在线' : p.running ? '待登录' : p.enabled ? '启动失败' : '已停用' }}
            </span>
            <span v-if="p.id === profileId" class="pill downloading">当前</span>
          </div>
          <small v-if="p.running">
            <template v-if="p.user_id">ID {{ p.user_id }} · </template>下载中 {{ p.downloading }} · 等待 {{ p.pending }}
          </small>
        </div>
        <div class="actions profile-actions">
          <button class="plain" type="button" :disabled="busy || editing !== undefined" @click="edit(p)">改名</button>
          <button v-if="p.id !== 'main' && p.id !== profileId" class="plain" type="button" :disabled="busy" @click="toggle(p)">
            {{ p.running ? '停用' : '启用' }}
          </button>
          <a v-if="p.running && p.id !== profileId" class="button plain" :href="profileBase(p.id) + 'connect/account'">{{ p.online ? '切换' : '去登录' }}</a>
          <button v-if="p.id !== 'main'" class="plain danger" type="button" :disabled="busy || editing !== undefined" @click="remove(p)">删除</button>
        </div>
      </div>
    </div>
    <form v-if="editing !== undefined" class="inset stack tight" @submit.prevent="submit">
      <label>账号备注
        <input ref="input" v-model="name" required maxlength="32" placeholder="例如：个人账号、工作账号">
      </label>
      <small v-if="!editing">新账号会复制主账号当前的代理设置，使用独立的默认下载目录。创建后请登录另一个 Telegram 账号。</small>
      <div class="row end">
        <button type="button" :disabled="busy" @click="editing = undefined">取消</button>
        <button class="primary" :disabled="busy || !name.trim()">{{ editing ? '保存' : '创建并登录' }}</button>
      </div>
    </form>
  </section>
</template>

<style scoped>
.profile-row { flex-wrap: wrap; gap: 6px 12px }
.profile-row .grow { flex-basis: 210px; overflow-wrap: anywhere }
.profile-actions { margin-left: auto; gap: 4px }
.profile-row .row { gap: 6px }
.dedup-state { white-space: nowrap }
</style>
