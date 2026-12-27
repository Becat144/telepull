<script setup lang="ts">
import { ask } from './confirm'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ArrowLeft, ArrowUpRight, Check, ChevronDown, Crown, Gauge, Globe, LogOut, QrCode, RefreshCw, Smartphone, Zap } from 'lucide-vue-next'
import { useRouter } from 'vue-router'
import { api, bytes, connected, dashboard, duration, notify, onPush, post, refresh, refreshProfiles, repeat, run, when } from './api'
import { currentPlatform, examplePath } from './platform'
import { proxyModeLabel, proxyStateMeta } from './proxyApi'
import ProxyForm from './Proxy.vue'
import QR from './QR.vue'
import TwoFactor from './TwoFactor.vue'

const props = defineProps<{ wizard?: boolean }>()
const emit = defineEmits<{ finish: [] }>()
const router = useRouter()
const step = ref(props.wizard ? 1 : 2)
const telegram = computed(() => dashboard.value?.telegram)
const proxyModeText = computed(() => proxyModeLabel(telegram.value?.proxy_mode))
const proxyBadge = computed(() => {
  const mode = telegram.value?.proxy_mode
  if (mode === 'builtin') return proxyStateMeta(telegram.value?.proxy_state, true)
  if (mode === 'external') return { label: '已配置外部代理', pillClass: 'completed' }
  return { label: '直连', pillClass: 'debug' }
})
const builtinNeedsAttention = computed(() =>
  telegram.value?.proxy_mode === 'builtin'
  && telegram.value?.proxy_state
  && telegram.value.proxy_state !== 'running',
)
const profile = computed(() => telegram.value?.profile)
const stats = computed(() => telegram.value?.stats)
const ns = ref<'control' | 'download'>('control')
const busy = ref(false)
const active = ref(false)
const reconnecting = ref(false)
let disconnectTimer: number | undefined
const waiting = ref('')
const input = ref('')
const qr = ref('')
const accounts = ref<string[]>([])
const path = ref('')
const file = ref<File>()
const remaining = ref(0)
const nowSec = ref(Date.now() / 1000)
const prompts: Record<string, string> = { phone: '手机号（含国家区号）', code: 'Telegram 验证码', password: '两步验证云密码', account: '选择 Desktop 账号' }

const floodLeft = computed(() => Math.max(0, (stats.value?.flood_until || 0) - nowSec.value))
const displayTitle = computed(() => {
  if (profile.value?.display_name) return profile.value.display_name
  return telegram.value?.bound_telegram_user_id ? `Telegram 用户 ${telegram.value.bound_telegram_user_id}` : '未登录账号'
})
const avatarChar = computed(() => (displayTitle.value.trim()[0] || 'T').toUpperCase())

function clear() {
  if (disconnectTimer) {
    window.clearTimeout(disconnectTimer)
    disconnectTimer = undefined
  }
  reconnecting.value = false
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
  nowSec.value = Date.now() / 1000
  if (active.value && --remaining.value <= 0) {
    void cancel()
    notify('登录超时，请重新发起', true)
  }
}, 1000)
watch(connected, online => {
  if (!online && active.value) {
    if (!disconnectTimer) {
      reconnecting.value = true
      notify('实时连接短暂断开，正在 20 秒内自动重连并恢复登录…')
      disconnectTimer = window.setTimeout(() => {
        disconnectTimer = undefined
        if (!connected.value && active.value) {
          void cancel()
          notify('实时连接超时未恢复，请重新发起登录', true)
        }
      }, 20000)
    }
  } else if (online) {
    if (disconnectTimer) {
      window.clearTimeout(disconnectTimer)
      disconnectTimer = undefined
    }
    if (reconnecting.value) {
      reconnecting.value = false
      notify('实时连接已恢复，登录状态已继续')
    }
  }
})
onBeforeUnmount(() => {
  if (disconnectTimer) {
    window.clearTimeout(disconnectTimer)
    disconnectTimer = undefined
  }
  if (dashboard.value) void cancel()
})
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
      await Promise.all([refresh(), refreshProfiles()])
      if (props.wizard && telegram.value?.online) {
        emit('finish')
      } else {
        ns.value = 'control'
      }
    }, 'Telegram 登录成功')
  }
  if (type === 'login_error') {
    clear()
    notify(typeof data === 'string' && data || 'Telegram 登录失败，请检查账号与网络', true)
  }
})

async function start(method: string, targetNS: 'control' | 'download' = ns.value) {
  if (busy.value || !connected.value || active.value) return
  if (targetNS === 'download' && (dashboard.value?.counts?.downloading || 0) > 0) {
    const ok = await ask(`当前有 ${dashboard.value?.counts?.downloading} 个任务正在下载，授权专用下载通道将暂停并重新调度活跃传输，确定继续？`)
    if (!ok) return
  }
  ns.value = targetNS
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
  const answer = input.value
  waiting.value = input.value = ''
  busy.value = true
  const ok = await run(() => post('telegram/login/input', { input: answer }))
  if (!ok && active.value && !waiting.value) waiting.value = last
  busy.value = false
}

async function refreshProfileInfo() {
  if (busy.value || !telegram.value?.online) return
  busy.value = true
  await run(async () => {
    await post('telegram/profile/refresh')
    await refresh()
  }, '账号资料与对话统计已更新')
  busy.value = false
}

async function togglePremiumMark() {
  if (busy.value) return
  const next = !profile.value?.is_premium
  busy.value = true
  await run(async () => {
    await api('telegram/profile/premium', 'PUT', { is_premium: next })
    await refresh()
  }, next ? '已标记为 Telegram Premium 会员账号' : '已切换为普通账号标识')
  busy.value = false
}

async function toggleDual() {
  if (!telegram.value?.dual_session && !telegram.value?.download_online) {
    ns.value = 'download'
    notify('请先在下方为专用下载通道扫码授权一次，即可开启并发加速')
    return
  }
  busy.value = true
  await run(async () => {
    await api('telegram/dual-session', 'PUT', { enabled: !telegram.value?.dual_session })
    await refresh()
    ns.value = 'control'
  }, telegram.value?.dual_session ? '已切回单通道共享模式' : '已开启并发加速双通道（边下边扫）')
  busy.value = false
}

async function logout(namespace: 'control' | 'download') {
  const label = namespace === 'control' ? '主账号会话' : '专用下载加速通道'
  if (!await ask(`确定退出${label}？正在运行的下载任务将自动暂停。`)) return
  busy.value = true
  await run(async () => {
    await post('telegram/logout', { namespace })
    ns.value = 'control'
    await Promise.all([refresh(), refreshProfiles()])
  }, '会话已安全退出')
  busy.value = false
}
</script>
<template>
  <div :class="wizard ? 'account-root' : 'account-root stack'">
    <div v-if="wizard" class="steps">
      <span :class="{ active: step === 1 }"><b><Check v-if="step === 2" /><template v-else>1</template></b> 网络连接</span>
      <span :class="{ active: step === 2 }"><b>2</b> 登录 Telegram（仅需一次）</span>
    </div>
    <ProxyForm v-if="step === 1" wizard @next="step = 2" />
    <template v-else-if="telegram">
    <!-- 已登录主账号画像卡片 -->
    <div v-if="telegram.online" class="profile-card stack">
      <div class="row split gap-12">
        <div class="row gap-12">
          <span class="avatar-badge">{{ avatarChar }}</span>
          <div>
            <div class="row gap-8">
              <strong class="profile-title">{{ displayTitle }}</strong>
              <span v-if="profile?.is_premium" class="pill vip"><Crown />Premium 会员</span>
              <span class="pill completed">在线</span>
              <span v-if="telegram.dual_session && telegram.download_online" class="pill downloading"><Zap />双通道并发</span>
            </div>
            <small class="mono">
              <template v-if="profile?.username">@{{ profile.username }} · </template>
              ID {{ telegram.bound_telegram_user_id }}
              <template v-if="profile?.last_rpc_at"> · 最近通信 {{ when(profile.last_rpc_at) }}</template>
            </small>
          </div>
        </div>
        <div class="row gap-8">
          <button v-if="profile?.premium_source !== 'auto'" type="button" :disabled="busy || active" @click="togglePremiumMark">
            <Crown />{{ profile?.is_premium ? '取消会员标记' : '我已开通会员' }}
          </button>
          <button type="button" :disabled="busy || active" @click="refreshProfileInfo"><RefreshCw />同步资料</button>
          <button type="button" class="btn-danger" :disabled="busy || active" @click="logout('control')"><LogOut />退出账号</button>
        </div>
      </div>

      <div v-if="!wizard" class="stats-strip">
        <div class="stat-box">
          <small>今日已入库</small>
          <strong>{{ stats?.today_files || 0 }} 个 · {{ bytes(stats?.today_bytes || 0) }}</strong>
        </div>
        <div class="stat-box">
          <small>累计归档总量</small>
          <strong>{{ stats?.total_files || 0 }} 个 · {{ bytes(stats?.total_bytes || 0) }}</strong>
        </div>
        <div class="stat-box">
          <small>可订阅对话缓存</small>
          <strong>{{ stats?.dialogs_count || 0 }} 个对话</strong>
        </div>
        <div class="stat-box">
          <small>限流与线路状态</small>
          <strong v-if="floodLeft > 0" class="danger">限流冷却 {{ duration(floodLeft) }}</strong>
          <strong v-else class="good">正常无限制</strong>
        </div>
      </div>

      <div v-if="!wizard" class="row split gap-8">
        <small class="muted">
          <template v-if="profile?.dc_region">
            数据中心与节点建议：<strong>{{ profile.dc_region }}</strong>
          </template>
          <template v-else>
            可按账号会员权益与节点带宽一键切换稳健 / 均衡 / 会员高速档。
          </template>
        </small>
        <RouterLink class="link" to="/settings/download">
          <Gauge />调整下载速度档位<ArrowUpRight />
        </RouterLink>
      </div>
    </div>

    <div v-else class="inset stack tight">
      <strong>尚未连接 Telegram 账号</strong>
      <small>只需扫码或手机号登录 1 次即可完成所有频道监听、历史扫描与自动归档，无需申请任何开发者 API 凭证。</small>
      <div class="proxy-inline-summary">
        <div class="row gap-8">
          <Globe class="text-blue" />
          <span>当前出站代理：<strong>{{ proxyModeText }}</strong></span>
          <span class="pill" :class="proxyBadge.pillClass">{{ proxyBadge.label }}</span>
        </div>
        <button
          type="button"
          class="plain link"
          @click="wizard ? (step = 1) : router.push('/connect/proxy')"
        >
          {{ wizard ? '调整网络设置' : '前往代理设置' }}
        </button>
      </div>
      <small v-if="builtinNeedsAttention" class="warning">
        内置代理当前处于「{{ proxyBadge.label }}」状态，如无法扫码或收不到验证码，请先检查或启动内置代理节点。
      </small>
    </div>

    <p v-if="telegram.error" class="danger">{{ telegram.error }}</p>

    <!-- 登录交互区（主账号未登录，或用户主动为第二加速通道扫码） -->
    <template v-if="active">
      <div class="inset stack">
        <div class="row split">
          <span>正在授权{{ ns === 'control' ? '主账号会话' : '专用下载加速通道' }} · <strong>剩余 {{ remaining }} 秒</strong></span>
          <button type="button" @click="cancel">取消登录</button>
        </div>
        <template v-if="qr">
          <div class="qr-frame"><QR :value="qr" /></div>
          <p class="muted text-center">打开手机 Telegram，前往「设置 → 设备 → 连接桌面设备」扫码确认。</p>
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
      </div>
    </template>

    <template v-else-if="!telegram.online">
      <p v-if="!connected" class="notice warn">正在连接实时服务，恢复后即可登录。</p>
      <div class="grid2">
        <button class="primary big" type="button" :disabled="busy || !connected" @click="start('qr', 'control')"><QrCode />扫码登录（推荐）</button>
        <button class="big" type="button" :disabled="busy || !connected" @click="start('code', 'control')"><Smartphone />手机号验证码登录</button>
      </div>
      <details>
        <summary>高级 · 导入无锁屏密码的 Telegram Desktop (tdata)</summary>
        <div class="stack">
          <small>仅支持未设置本地锁屏密码的 tdata。ZIP 最多 50 MB，只读导入绝不修改您的原文件。</small>
          <label>上传 ZIP<input type="file" accept=".zip" @change="file = ($event.target as HTMLInputElement).files?.[0]"></label>
          <label>或 tdata 目录路径<input v-model.trim="path" :disabled="!!file" :placeholder="examplePath(currentPlatform, 'tdata')"></label>
          <button type="button" :disabled="busy || !connected || (!file && !path)" @click="start('desktop', 'control')">导入会话</button>
        </div>
      </details>
    </template>

    <!-- 高级可选折叠区：为什么有双通道，按需开启，绝不在首次引导打扰 -->
    <details v-if="!wizard && telegram.online" class="disclosure-inline" :open="telegram.dual_session || ns === 'download'">
      <summary>
        <span class="heading-with-icon">
          <Zap /><strong>进阶可选 · 并发加速通道（边下大文件边实时同步）</strong>
        </span>
        <span class="summary-meta">
          <span class="pill" :class="telegram.dual_session && telegram.download_online ? 'completed' : ''">
            {{ telegram.dual_session && telegram.download_online ? '已启用' : '当前单通道够用' }}
          </span>
          <ChevronDown class="disclosure-chevron" />
        </span>
      </summary>
      <div class="stack">
        <small>
          <strong>为什么有这个选项？</strong> 默认登录 1 次（单通道）即可正常跑完所有监听和下载。但由于底层引擎单会话文件锁限制，正在下载数 GB 大视频期间，“刷新对话 / 定时检查新消息 / 历史扫描”会排队等待当前文件下完。使用<strong>同一个 Telegram 账号</strong>额外授权一个专用下载通道后，查消息与下载大文件彻底分离、零阻塞并行。
        </small>

        <div class="row split inset">
          <div>
            <strong>专用下载通道状态</strong>
            <small>{{ telegram.download_online ? '已就绪（与主账号一致）' : '尚未授权专用下载通道' }}</small>
          </div>
          <div class="row gap-10">
            <template v-if="telegram.download_online">
              <div class="row gap-8">
                <span>启用边下边扫</span>
                <button role="switch" type="button" :aria-checked="telegram.dual_session" aria-label="启用并发加速通道" class="switch" :disabled="active || busy" @click="toggleDual" />
              </div>
              <button type="button" class="plain danger" :disabled="busy || active" @click="logout('download')"><LogOut />移除此通道</button>
            </template>
            <template v-else>
              <button type="button" class="primary" :disabled="busy || active || !connected" @click="start('qr', 'download')"><QrCode />扫码授权下载通道</button>
              <button type="button" :disabled="busy || active || !connected" @click="start('code', 'download')"><Smartphone />手机号授权</button>
            </template>
          </div>
        </div>
      </div>
    </details>

    <button v-if="wizard && !active" type="button" class="plain push-left" @click="step = 1"><ArrowLeft />返回网络设置</button>
    </template>
  </div>
</template>

<style scoped>
.account-root { min-width: 0 }
.profile-title { font-size: 15.5px }
.text-blue { color: var(--blue) }
</style>
