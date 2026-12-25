<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { ChevronDown, CloudUpload, Copy, ExternalLink } from 'lucide-vue-next'
import { api, errorText, notify, post, run } from './api'
import { ask } from './confirm'

type CacheMode = 'disk' | 'memory'
type Account = { id: string; provider: string; email?: string; folder?: string; folder_url?: string; sources: number[] | null }
type ProviderInfo = { id: string; name: string; has_default_app: boolean; needs_secret: boolean }
type Source = { id: number; title: string; peer: string }
type State = { cache: { mode: CacheMode; size_mb: number }; accounts: Account[]; providers: ProviderInfo[]; sources: Source[] }
type DeviceSession = { login_id: string; provider: string; url: string; code: string; expires_at?: string }
type DeviceStatus = DeviceSession & { status: 'pending' | 'done' | 'error'; error?: string; account_id?: string }

const state = ref<State>()
const mode = ref<CacheMode>('disk')
const sizes = ref({ disk: 256, memory: 16 })
const picks = ref<Record<string, number[]>>({})
const provider = ref('google')
const clientId = ref('')
const secret = ref('')
const busy = ref(false)

// 当前进行中的设备码登录会话及轮询状态
const login = ref<(DeviceSession & { accountId: string }) | undefined>()
const loginStatus = ref<'pending' | 'error'>('pending')
const loginError = ref('')
const loginHint = ref('')
let pollTimer: number | undefined
let pollToken = 0
let pollInFlight = false

const currentProvider = computed(() => state.value?.providers.find(p => p.id === provider.value))
const providerName = (id: string) => state.value?.providers.find(p => p.id === id)?.name || (id === 'onedrive' ? 'OneDrive' : 'Google Drive')
const loginProviderName = computed(() => login.value ? providerName(login.value.provider) : '')
const maxSize = computed(() => mode.value === 'disk' ? 4096 : 256)

async function load() {
  const data = await api<State>('drive')
  data.accounts = data.accounts || []
  data.sources = data.sources || []
  data.providers = data.providers || []
  state.value = data
  if (!data.providers.some(p => p.id === provider.value)) provider.value = data.providers[0]?.id || 'google'
  mode.value = data.cache.mode
  sizes.value = { disk: 256, memory: 16, [data.cache.mode]: data.cache.size_mb }
  const next: Record<string, number[]> = {}
  for (const acc of data.accounts) {
    next[acc.id] = (acc.sources || []).filter(id => data.sources.some(s => s.id === id))
  }
  picks.value = next
}

async function act(work: () => Promise<void>, message?: string) {
  if (busy.value) return
  busy.value = true
  try { await run(work, message) } finally { busy.value = false }
}

function otherOwner(sourceId: number, accountId: string) {
  return state.value?.accounts.find(acc => acc.id !== accountId && (acc.sources || []).includes(sourceId))
}

function saveCache() {
  act(async () => {
    await api('drive/cache', 'PUT', { mode: mode.value, size_mb: sizes.value[mode.value] })
  }, '已保存直传缓存设置')
}

function saveSources(acc: Account) {
  act(async () => {
    await api(`drive/accounts/${acc.id}`, 'PUT', { sources: picks.value[acc.id] || [] })
    await load()
  }, '已保存订阅分配')
}

function removeAccount(acc: Account) {
  act(async () => {
    if (!await ask(`确定移除 ${providerName(acc.provider)} 账号（${acc.email || '未命名账号'}）？移除后关联订阅将恢复本地下载，云端已有文件会保留。`)) return
    await api(`drive/accounts/${acc.id}`, 'DELETE')
    await load()
  }, '已移除网盘账号')
}

function startLogin(targetAccountId = '', targetProvider = '') {
  act(async () => {
    stopPolling()
    const body = targetAccountId
      ? { provider: targetProvider || provider.value, client_id: '', secret: '', account_id: targetAccountId }
      : { provider: provider.value, client_id: clientId.value, secret: secret.value, account_id: '' }
    const data = await post<DeviceSession>('drive/device/start', body)
    secret.value = ''
    login.value = { ...data, accountId: targetAccountId }
    loginStatus.value = 'pending'
    loginError.value = ''
    loginHint.value = ''
    startPolling()
  })
}

function startPolling() {
  stopPolling()
  const token = ++pollToken
  pollTimer = window.setInterval(() => { void pollOnce(token) }, 3000)
}

function stopPolling() {
  pollToken++
  if (pollTimer !== undefined) {
    window.clearInterval(pollTimer)
    pollTimer = undefined
  }
}

async function pollOnce(token: number) {
  const session = login.value
  if (!session || pollInFlight || token !== pollToken) return
  pollInFlight = true
  try {
    const data = await api<DeviceStatus>(`drive/device/${session.login_id}`)
    if (token !== pollToken) return
    if (data.status === 'done') {
      stopPolling()
      login.value = undefined
      await run(load, '网盘账号登录成功')
    } else if (data.status === 'error') {
      stopPolling()
      loginStatus.value = 'error'
      loginError.value = data.error || '授权失败或登录码已过期，请重新获取登录码'
    }
  } catch (e) {
    if (token !== pollToken) return
    // 单次网络波动不终止轮询，给出轻量提示并等待下一轮
    loginHint.value = '状态查询暂时失败：' + errorText(e)
  } finally {
    pollInFlight = false
  }
}

function cancelLogin() {
  const session = login.value
  if (!session) return
  act(async () => {
    stopPolling()
    try { await api(`drive/device/${session.login_id}`, 'DELETE') } catch { /* 会话可能已过期 */ }
    login.value = undefined
  }, '已取消登录')
}

async function copyCode() {
  if (!login.value?.code) return
  try {
    await navigator.clipboard.writeText(login.value.code)
    notify('授权码已复制')
  } catch {
    notify('复制失败，请手动选择授权码复制', true)
  }
}

watch(provider, () => {
  clientId.value = ''
  secret.value = ''
})

onMounted(() => act(load))
onUnmounted(stopPolling)
</script>

<template>
  <section class="panel stack">
    <div class="panel-head">
      <h2 class="heading-with-icon"><CloudUpload />多网盘直传</h2>
      <button type="button" class="plain" :disabled="busy" @click="act(load)">刷新</button>
    </div>
    <small>选中的订阅将直接流式上传至所分配的网盘（Google Drive / OneDrive），不在本地保留副本。每个订阅同一时间只能绑定到一个网盘账号。</small>

    <!-- 已连接账号列表（高频操作置顶） -->
    <div class="stack">
      <strong class="section-subtitle">已连接网盘账号与订阅分配</strong>
      <template v-if="state && state.accounts.length">
        <div v-for="acc in state.accounts" :key="acc.id" class="inset stack">
          <div class="row split">
            <div class="row">
              <span class="pill info">{{ providerName(acc.provider) }}</span>
              <strong>{{ acc.email || '未命名账号' }}</strong>
            </div>
            <a v-if="acc.folder_url" class="link" :href="acc.folder_url" target="_blank" rel="noopener noreferrer">打开云端目录 ↗</a>
          </div>
          <div v-if="state.sources.length" class="grid2">
            <label v-for="source in state.sources" :key="source.id" class="check check-select">
              <input
                v-model="picks[acc.id]"
                type="checkbox"
                :value="source.id"
                :disabled="Boolean(otherOwner(source.id, acc.id))"
              >
              <span>{{ source.title || source.peer }} · #{{ source.id }}</span>
              <small v-if="otherOwner(source.id, acc.id)" class="pill">已分配给其他网盘</small>
            </label>
          </div>
          <small v-else>请先添加订阅，再刷新页面进行分配。</small>
          <div class="row end">
            <button type="button" class="plain danger" :disabled="busy" @click="removeAccount(acc)">移除账号</button>
            <button type="button" class="plain" :disabled="busy" @click="startLogin(acc.id, acc.provider)">重新登录</button>
            <button type="button" class="primary" :disabled="busy" @click="saveSources(acc)">保存订阅分配</button>
          </div>
        </div>
      </template>
      <small v-else class="notice">尚未连接网盘账号。在下方通过设备码一键登录 Google Drive 或 OneDrive 后，即可勾选需要直传的订阅。</small>
    </div>

    <!-- 当前进行中的设备码登录 -->
    <div v-if="login" class="inset stack login-panel" :class="loginStatus === 'error' ? 'login-error' : ''">
      <div class="row split wrap">
        <strong>{{ loginProviderName }} · {{ login.accountId ? '重新授权' : '新账号登录' }}</strong>
        <span v-if="loginStatus === 'error'" class="pill failed">登录失败</span>
        <span v-else class="pill warn">等待授权确认中…</span>
      </div>
      <template v-if="loginStatus !== 'error'">
        <div class="row">
          <span>授权码：</span>
          <code class="mono login-code">{{ login.code }}</code>
          <button type="button" class="plain" @click="copyCode"><Copy />复制授权码</button>
        </div>
        <div>
          <a class="link" :href="login.url" target="_blank" rel="noopener noreferrer">前往登录授权 <ExternalLink /></a>
        </div>
        <small>请在浏览器打开上方链接并输入授权码完成登录，页面每 3 秒自动查询一次状态，成功后自动刷新账号列表。</small>
        <small v-if="loginHint" class="warning">{{ loginHint }}</small>
        <div class="row end">
          <button type="button" class="plain" :disabled="busy" @click="cancelLogin">取消登录</button>
        </div>
      </template>
      <template v-else>
        <p class="danger">{{ loginError }}</p>
        <div class="row end">
          <button type="button" class="plain" @click="login = undefined">关闭提示</button>
        </div>
      </template>
    </div>

    <!-- 添加 / 直接登录网盘账号 -->
    <form v-if="state?.providers.length" class="inset stack" @submit.prevent="startLogin()">
      <strong>添加网盘账号</strong>
      <small>使用设备码直接登录，无需回调地址，内网 HTTP 也可正常完成授权。</small>
      <label>网盘类型
        <select v-model="provider">
          <option v-for="p in state.providers" :key="p.id" :value="p.id">{{ p.name }}</option>
        </select>
      </label>

      <template v-if="currentProvider?.has_default_app">
        <details class="disclosure-inline surface-raised">
          <summary>
            <span>自定义应用凭据（可选）</span>
            <span class="summary-meta">
              <span>{{ clientId ? '自定义 Client ID' : '使用内置默认凭据' }}</span>
              <ChevronDown class="disclosure-chevron" />
            </span>
          </summary>
          <div class="stack">
            <label>Client ID<input v-model.trim="clientId" autocomplete="off" placeholder="留空则使用内置默认凭据"></label>
            <label v-if="currentProvider.needs_secret">Client Secret<input v-model.trim="secret" type="password" autocomplete="new-password"></label>
          </div>
        </details>
      </template>
      <template v-else>
        <div class="grid2">
          <label>Client ID<input v-model.trim="clientId" required autocomplete="off"></label>
          <label v-if="currentProvider?.needs_secret">Client Secret<input v-model.trim="secret" type="password" required autocomplete="new-password"></label>
        </div>
        <small v-if="provider === 'google'">请使用 Google Cloud 的「电视和受限输入设备」类型 OAuth 客户端。</small>
        <small v-else-if="provider === 'onedrive'">请填写 Azure 应用注册的公共客户端 ID（启用公共客户端流），无需密钥。</small>
      </template>

      <div class="row end">
        <button type="submit" class="primary" :disabled="busy || Boolean(login)">{{ currentProvider?.has_default_app ? '一键获取登录码' : '获取登录码' }}</button>
      </div>
    </form>

    <!-- 高级：全局直传缓存设置（默认折叠） -->
    <details class="disclosure-inline">
      <summary>
        <span>高级 · 直传滚动缓存设置</span>
        <span class="summary-meta">
          <span>{{ mode === 'disk' ? '硬盘滚动缓存' : '内存缓存' }} · {{ sizes[mode] }} MB</span>
          <ChevronDown class="disclosure-chevron" />
        </span>
      </summary>
      <form class="stack" @submit.prevent="saveCache">
        <div class="grid2">
          <label>直传缓存模式
            <select v-model="mode">
              <option value="disk">硬盘滚动缓存（默认）</option>
              <option value="memory">内存缓存</option>
            </select>
          </label>
          <label>缓存上限（MB）
            <input v-model.number="sizes[mode]" type="number" required min="16" :max="maxSize" step="1">
          </label>
        </div>
        <small v-if="mode === 'disk'">可设 16–4096 MB，默认 256 MB。使用应用私有目录，上传确认后释放空间，并保留下载设置中的磁盘安全余量。</small>
        <small v-else>可设 16–256 MB，建议从 16 MB 开始。使用 /dev/shm，另需为程序和网络缓冲留出内存。</small>
        <div class="row end">
          <button type="submit" class="primary" :disabled="busy">保存缓存设置</button>
        </div>
      </form>
    </details>
  </section>
</template>

<style scoped>
.login-panel {
  flex-direction: column;
  align-items: stretch;
}
.login-code {
  font-size: 20px;
  font-weight: 700;
  letter-spacing: 0.08em;
  padding: 4px 12px;
  border-radius: var(--radius-xs);
  background: var(--panel);
  border: 0.5px solid var(--edge);
  user-select: all;
}
.login-error {
  border-color: color-mix(in srgb, var(--red) 28%, transparent);
  background: var(--rose);
}
.section-subtitle {
  font-size: 14px;
  color: var(--fg);
}
</style>
