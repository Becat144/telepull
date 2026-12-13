<script setup lang="ts">
import { ask } from './confirm'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ArrowLeft, Check, LogOut, QrCode, Smartphone } from 'lucide-vue-next'
import { api, connected, dashboard, notify, onPush, post, refresh, repeat, run } from './api'
import ProxyForm from './Proxy.vue'
import QR from './QR.vue'
import TwoFactor from './TwoFactor.vue'

const props = defineProps<{ wizard?: boolean }>()
const emit = defineEmits<{ finish: [] }>()
const step = ref(props.wizard ? 1 : 2)
const telegram = computed(() => dashboard.value?.telegram)
const ns = ref(telegram.value?.online && telegram.value.dual_session ? 'download' : 'control')
const busy = ref(false)
const active = ref(false)
const waiting = ref('')
const input = ref('')
const qr = ref('')
const accounts = ref<string[]>([])
const path = ref('')
const file = ref<File>()
const remaining = ref(0)
const prompts: Record<string, string> = { phone: '手机号（含国家区号）', code: 'Telegram 验证码', password: '两步验证云密码', account: '选择 Desktop 账号' }

function clear() {
  active.value = false
  input.value = qr.value = waiting.value = ''
  accounts.value = []
}
async function cancel() {
  if (!active.value) return
  clear()
  await run(() => post('telegram/login/cancel'))
}
repeat(() => {
  if (active.value && --remaining.value <= 0) {
    void cancel()
    notify('登录超时，请重新发起', true)
  }
}, 1000)
watch(connected, online => {
  if (!online && active.value) {
    void cancel()
    notify('实时连接已断开，请在恢复后重新登录', true)
  }
})
onBeforeUnmount(() => { if (dashboard.value) void cancel() })
onPush(({ type, data }) => {
  if (!active.value || !type.startsWith('login_')) return
  qr.value = input.value = waiting.value = ''
  if (type === 'login_qr') qr.value = String(data)
  if (type === 'login_code_prompt') waiting.value = data === 'phone' ? 'phone' : 'code'
  if (type === 'login_need_2fa') waiting.value = 'password'
  if (type === 'login_account_select') {
    waiting.value = 'account'
    try { accounts.value = Array.isArray(data) ? data.map(String) : JSON.parse(String(data)).map(String) }
    catch { accounts.value = [] }
  }
  if (type === 'login_done') {
    clear()
    void run(async () => {
      await refresh()
      if (telegram.value?.dual_session && !telegram.value.download_online) ns.value = 'download'
      else if (telegram.value?.online && data !== 'download') emit('finish')
    }, 'Telegram 登录成功')
  }
  if (type === 'login_error') {
    clear()
    notify(typeof data === 'string' && data || 'Telegram 登录失败，请检查账号与网络', true)
  }
})
async function start(method: string) {
  if (busy.value || !connected.value || active.value) return
  let body: unknown = { namespace: ns.value }
  if (method === 'desktop') {
    if (file.value) {
      if (!file.value.size || file.value.size > 50 * 1024 * 1024) return notify('ZIP 必须非空且不能超过 50 MB', true)
      const form = new FormData()
      form.append('namespace', ns.value)
      form.append('file', file.value)
      body = form
    } else body = { namespace: ns.value, path: path.value }
  }
  file.value = undefined
  path.value = ''
  active.value = busy.value = true
  remaining.value = 180
  if (!await run(() => post('telegram/login/' + method, body))) clear()
  busy.value = false
}
async function respond() {
  if (!input.value || busy.value) return
  const last = waiting.value
  // 下一步提示可能先于本次 HTTP 响应抵达，提交后不能再清空新输入。
  const answer = input.value
  waiting.value = input.value = ''
  busy.value = true
  const ok = await run(() => post('telegram/login/input', { input: answer }))
  if (!ok && active.value && !waiting.value) waiting.value = last
  busy.value = false
}
async function dual() {
  if (!telegram.value?.dual_session && !telegram.value?.download_online) {
    ns.value = 'download'
    notify('请先登录下载会话，再开启独立下载')
    return
  }
  busy.value = true
  await run(async () => {
    await api('telegram/dual-session', 'PUT', { enabled: !telegram.value?.dual_session })
    await refresh()
    ns.value = telegram.value?.dual_session && telegram.value.online ? 'download' : 'control'
  })
  busy.value = false
}
async function logout(namespace: string) {
  if (!await ask('退出此 Telegram 会话？相关任务可能暂停。')) return
  busy.value = true
  await run(async () => {
    await post('telegram/logout', { namespace })
    ns.value = namespace
    await refresh()
  }, '会话已退出')
  busy.value = false
}
</script>
<template>
  <div v-if="wizard" class="steps">
    <span :class="{ active: step === 1 }"><b><Check v-if="step === 2" /><template v-else>1</template></b> 网络连接</span>
    <span :class="{ active: step === 2 }"><b>2</b> 登录 Telegram</span>
  </div>
  <ProxyForm v-if="step === 1" wizard @next="step = 2" />
  <template v-else-if="telegram">
    <div class="row split">
      <div>
        <strong>独立下载会话</strong>
        <small>控制会话负责检查消息。先用同一账号登录两个会话，再开启独立下载。</small>
      </div>
      <button role="switch" :aria-checked="telegram.dual_session" aria-label="独立下载会话" class="switch" :disabled="active || busy || (!telegram.dual_session && !telegram.online)" @click="dual" />
    </div>

    <div v-for="key in (telegram.online || telegram.dual_session || ns === 'download' ? ['control', 'download'] : ['control'])" :key="key" class="row split inset">
      <strong>{{ key === 'control' ? '控制会话' : '下载会话' }}</strong>
      <template v-if="key === 'control' ? telegram.online : telegram.download_online">
        <span class="pill completed mono">已连接 · {{ telegram.bound_telegram_user_id }}</span>
        <button class="plain danger" :disabled="busy || active" @click="logout(key)"><LogOut />退出</button>
      </template>
      <button v-else :disabled="active || busy" :class="{ chosen: ns === key }" @click="ns = key">
        {{ ns === key ? '等待登录' : '登录此会话' }}
      </button>
    </div>

    <p v-if="telegram.error" class="danger">{{ telegram.error }}</p>

    <template v-if="active">
      <div class="row split">
        <span>正在登录{{ ns === 'control' ? '控制' : '下载' }}会话 · <strong>{{ remaining }} 秒</strong></span>
        <button @click="cancel">取消登录</button>
      </div>
      <template v-if="qr">
        <div class="qr-frame"><QR :value="qr" /></div>
        <p class="muted" style="text-align:center">打开 Telegram，前往「设置 → 设备 → 连接桌面设备」扫码确认。</p>
      </template>
      <TwoFactor v-else-if="waiting === 'password'" :remaining :busy @cancel="cancel" @submit="input = $event; respond()" />
      <form v-else-if="waiting" class="stack" @submit.prevent="respond">
        <label>{{ prompts[waiting] }}
          <select v-if="waiting === 'account' && accounts.length" v-model="input" required>
            <option value="" disabled>请选择账号</option>
            <option v-for="id in accounts" :key="id">{{ id }}</option>
          </select>
          <input v-else v-model="input" :type="waiting === 'phone' ? 'tel' : 'text'" :autocomplete="waiting === 'code' ? 'one-time-code' : 'off'" :placeholder="waiting === 'phone' ? '+86…' : ''" required>
        </label>
        <button class="primary" :disabled="busy">继续登录</button>
      </form>
      <small v-else>正在等待 Telegram 响应…</small>
    </template>

    <template v-else-if="ns === 'control' ? !telegram.online : !telegram.download_online">
      <p v-if="!connected" class="notice warn">正在连接实时服务，恢复后即可登录。</p>
      <div class="grid2">
        <button class="primary big" :disabled="busy || !connected" @click="start('qr')"><QrCode />扫码登录</button>
        <button class="big" :disabled="busy || !connected" @click="start('code')"><Smartphone />手机号登录</button>
      </div>
      <details>
        <summary>高级 · 导入 Telegram Desktop</summary>
        <div class="stack">
          <small>仅支持未设置本地锁屏密码的 tdata。任选一种方式导入，保留原文件和原会话。ZIP 最多 50 MB，解压后最多 200 MB、500 个文件。</small>
          <label>上传 ZIP<input type="file" accept=".zip" @change="file = ($event.target as HTMLInputElement).files?.[0]"></label>
          <label>NAS 共享目录<input v-model.trim="path" :disabled="!!file" placeholder="/共享目录/tdata"></label>
          <button :disabled="busy || !connected || (!file && !path)" @click="start('desktop')">导入会话</button>
        </div>
      </details>
    </template>

    <button v-if="wizard && !active" class="plain" @click="step = 1"><ArrowLeft />返回网络设置</button>
  </template>
</template>
