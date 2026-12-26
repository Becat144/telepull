<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { ChevronDown, CloudUpload, Copy, ExternalLink, Zap } from 'lucide-vue-next'
import { api, errorText, notify, post, run } from './api'
import { ask } from './confirm'

type CacheMode = 'disk' | 'memory'
type Account = {
  id: string; provider: string; email?: string; folder?: string; folder_url?: string; sources: number[] | null
  endpoint?: string; region?: string; bucket?: string; path_style?: boolean
}
type ProviderInfo = { id: string; name: string; has_default_app: boolean; needs_secret: boolean }
type Source = { id: number; title: string; peer: string }
type State = { cache: { mode: CacheMode; size_mb: number }; accounts: Account[]; providers: ProviderInfo[]; sources: Source[] }
type DeviceSession = { login_id: string; provider: string; url: string; code: string; expires_at?: string }
type DeviceStatus = DeviceSession & { status: 'pending' | 'done' | 'error'; error?: string; account_id?: string }

type ProbeResult = { ok: boolean; capabilities: string[]; upload_mode: string; detail: string }
interface CustomStorageForm {
  provider: 'webdav' | 's3'
  label: string
  endpoint: string
  username: string
  password: string
  folder: string
  region: string
  bucket: string
  access_key: string
  secret_key: string
  path_style: boolean
}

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
const oauthProviders = computed(() => (state.value?.providers || []).filter(p => p.id !== 'webdav' && p.id !== 's3'))
const providerName = (id: string) => state.value?.providers.find(p => p.id === id)?.name
  || (id === 'onedrive' ? 'OneDrive' : id === 'webdav' ? 'WebDAV' : id === 's3' ? 'S3 兼容存储' : 'Google Drive')
const loginProviderName = computed(() => login.value ? providerName(login.value.provider) : '')
const maxSize = computed(() => mode.value === 'disk' ? 4096 : 256)

const customOpen = ref(false)
const customEditingId = ref('')
const customHasSavedSecret = ref(false)
const customSaving = ref(false)
const customProbing = ref(false)
const customProbeResult = ref<ProbeResult>()
const customForm = ref<CustomStorageForm>({
  provider: 'webdav', label: '', endpoint: '', username: '', password: '', folder: '/',
  region: 'us-east-1', bucket: '', access_key: '', secret_key: '', path_style: true,
})

function resetCustomForm(provider: 'webdav' | 's3' = 'webdav') {
  customEditingId.value = ''
  customHasSavedSecret.value = false
  customProbeResult.value = undefined
  customForm.value = {
    provider, label: '', endpoint: '', username: '', password: '', folder: provider === 'webdav' ? '/' : '',
    region: 'us-east-1', bucket: '', access_key: '', secret_key: '', path_style: true,
  }
}

function customPayload() {
  const f = customForm.value
  const label = f.label.trim() || (f.provider === 'webdav' ? f.endpoint : `${f.bucket} (${f.endpoint})`)
  if (f.provider === 'webdav') {
    return {
      provider: 'webdav',
      email: label,
      endpoint: f.endpoint.trim(),
      username: f.username.trim(),
      password: f.password,
      keep_secret: !f.password.trim() && customHasSavedSecret.value,
      folder: f.folder.trim() || '/',
      sources: customEditingId.value ? (picks.value[customEditingId.value] || []) : [],
    }
  }
  return {
    provider: 's3',
    email: label,
    endpoint: f.endpoint.trim(),
    region: f.region.trim() || 'us-east-1',
    bucket: f.bucket.trim(),
    access_key: f.access_key.trim(),
    secret_key: f.secret_key,
    keep_secret: !f.secret_key.trim() && customHasSavedSecret.value,
    folder: f.folder.trim() || '/',
    path_style: f.path_style,
    sources: customEditingId.value ? (picks.value[customEditingId.value] || []) : [],
  }
}

function validateCustom(): string {
  const f = customForm.value
  if (!f.endpoint.trim()) return '请填写服务 Endpoint URL'
  if (f.provider === 'webdav') {
    if (!f.username.trim()) return '请填写 WebDAV 用户名'
    if (!f.password.trim() && !customHasSavedSecret.value) return '请填写 WebDAV 密码'
  } else {
    if (!f.bucket.trim()) return '请填写 S3 Bucket 名称'
    if (!f.access_key.trim()) return '请填写 Access Key'
    if (!f.secret_key.trim() && !customHasSavedSecret.value) return '请填写 Secret Key'
  }
  return ''
}

async function probeCustom() {
  const err = validateCustom()
  if (err) { notify(err, true); return }
  if (customProbing.value) return
  customProbing.value = true
  await run(async () => {
    const body: Record<string, unknown> = { ...customPayload() }
    delete body.keep_password
    delete body.keep_secret
    delete body.sources
    if (customEditingId.value) body.account_id = customEditingId.value
    customProbeResult.value = await post<ProbeResult>('drive/probe', body)
    if (!customProbeResult.value.ok) notify(customProbeResult.value.detail || '连通性探测未通过', true)
  }, customProbeResult.value?.ok ? '存储探测通过' : undefined)
  customProbing.value = false
}

async function saveCustom() {
  const err = validateCustom()
  if (err) { notify(err, true); return }
  if (customSaving.value) return
  customSaving.value = true
  await run(async () => {
    if (customEditingId.value) {
      await api(`drive/accounts/${customEditingId.value}`, 'PUT', customPayload())
    } else {
      await post('drive/accounts', customPayload())
    }
    await load()
    resetCustomForm(customForm.value.provider)
  }, customEditingId.value ? '存储账号配置已更新' : 'WebDAV / S3 存储已添加，现在可为其分配订阅')
  customSaving.value = false
}

function editCustomAccount(acc: Account) {
  customEditingId.value = acc.id
  customHasSavedSecret.value = true
  customProbeResult.value = undefined
  const raw = acc as Account & { access_key?: string; path_style?: boolean; region?: string; bucket?: string; endpoint?: string; username?: string }
  customForm.value = {
    provider: acc.provider === 's3' ? 's3' : 'webdav',
    label: acc.email || '',
    endpoint: raw.endpoint || '',
    username: raw.username || '',
    password: '',
    folder: acc.folder || '/',
    region: raw.region || 'us-east-1',
    bucket: raw.bucket || '',
    access_key: raw.access_key || '',
    secret_key: '',
    path_style: raw.path_style !== false,
  }
  customOpen.value = true
}

async function load() {
  const data = await api<State>('drive')
  data.accounts = data.accounts || []
  data.sources = data.sources || []
  data.providers = data.providers || []
  state.value = data
  if (!data.providers.some(p => p.id === provider.value && p.id !== 'webdav' && p.id !== 's3')) {
    provider.value = data.providers.find(p => p.id === 'google' || p.id === 'onedrive')?.id || 'google'
  }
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
    <small>选中的订阅将直接流式上传至所分配的网盘（Google Drive / OneDrive / WebDAV / S3 兼容存储），不在本地保留副本。每个订阅同一时间只能绑定到一个网盘账号。</small>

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
            <div class="row gap-12">
              <span v-if="acc.folder && !acc.folder_url" class="mono small-muted" :title="acc.folder">目录：{{ acc.folder }}</span>
              <a v-if="acc.folder_url" class="link" :href="acc.folder_url" target="_blank" rel="noopener noreferrer">打开云端目录 ↗</a>
            </div>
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
            <button
              v-if="acc.provider === 'webdav' || acc.provider === 's3'"
              type="button"
              class="plain"
              :disabled="busy"
              @click="editCustomAccount(acc)"
            >编辑连接参数</button>
            <button v-else type="button" class="plain" :disabled="busy" @click="startLogin(acc.id, acc.provider)">重新登录</button>
            <button type="button" class="primary" :disabled="busy" @click="saveSources(acc)">保存订阅分配</button>
          </div>
        </div>
      </template>
      <small v-else class="notice">尚未连接网盘账号。可通过设备码登录 Google Drive / OneDrive，或在下方添加 WebDAV / S3 兼容存储后勾选需要直传的订阅。</small>
    </div>

    <!-- #40 添加 / 编辑 WebDAV 与 S3 兼容存储 -->
    <div class="inset stack">
      <div class="row split wrap">
        <strong class="section-subtitle">添加 WebDAV / S3 兼容存储</strong>
        <button type="button" class="plain" @click="customOpen ? (customOpen = false, resetCustomForm(customForm.provider)) : (customOpen = true)">
          {{ customOpen ? '收起' : '添加 WebDAV / S3' }}
        </button>
      </div>

      <form v-if="customOpen" class="stack" @submit.prevent="saveCustom">
        <div class="row gap-8">
          <button
            type="button"
            :class="{ primary: customForm.provider === 'webdav' }"
            :disabled="Boolean(customEditingId)"
            @click="resetCustomForm('webdav')"
          >WebDAV</button>
          <button
            type="button"
            :class="{ primary: customForm.provider === 's3' }"
            :disabled="Boolean(customEditingId)"
            @click="resetCustomForm('s3')"
          >S3 兼容存储</button>
          <span v-if="customEditingId" class="pill info">正在编辑账号 {{ customEditingId.slice(0, 8) }}</span>
        </div>

        <div class="grid2">
          <label>显示名称（可选）
            <input v-model="customForm.label" placeholder="例如 群晖 WebDAV / 阿里云 OSS">
          </label>
          <label>Endpoint URL
            <input
              v-model.trim="customForm.endpoint"
              type="url"
              required
              :placeholder="customForm.provider === 'webdav' ? 'https://nas.example.com:5006/dav' : 'https://oss-cn-shanghai.aliyuncs.com'"
            >
          </label>
        </div>

        <template v-if="customForm.provider === 'webdav'">
          <div class="grid2">
            <label>WebDAV 用户名<input v-model="customForm.username" autocomplete="off" required></label>
            <label>WebDAV 密码
              <input
                v-model="customForm.password"
                type="password"
                autocomplete="new-password"
                :placeholder="customHasSavedSecret ? '已加密保存（留空保持不变）' : '请输入密码'"
              >
            </label>
          </div>
          <label>远端目标文件夹
            <input v-model.trim="customForm.folder" placeholder="/downloads/tg-videos">
          </label>
        </template>

        <template v-else>
          <div class="grid2">
            <label>Region 区域
              <input v-model.trim="customForm.region" placeholder="us-east-1 或 oss-cn-shanghai" required>
            </label>
            <label>Bucket 名称<input v-model.trim="customForm.bucket" required placeholder="my-video-bucket"></label>
          </div>
          <div class="grid2">
            <label>Access Key ID<input v-model.trim="customForm.access_key" autocomplete="off" required></label>
            <label>Secret Access Key
              <input
                v-model="customForm.secret_key"
                type="password"
                autocomplete="new-password"
                :placeholder="customHasSavedSecret ? '已加密保存（留空保持不变）' : '请输入 Secret Key'"
              >
            </label>
          </div>
          <div class="grid2">
            <label>对象前缀文件夹（可选）
              <input v-model.trim="customForm.folder" placeholder="tg-videos/（留空存于桶根目录）">
            </label>
            <div class="stack tight">
              <small>寻址方式</small>
              <label class="check">
                <input v-model="customForm.path_style" type="checkbox">
                使用 Path-Style（如 <code>endpoint/bucket</code>，MinIO/R2/部分兼容 S3 推荐开启）
              </label>
            </div>
          </div>
        </template>

        <div v-if="customProbeResult" class="notice stack tight" :class="customProbeResult.ok ? 'ok' : 'err'">
          <div class="row split wrap">
            <strong>{{ customProbeResult.ok ? '探测通过，可安全上传' : '探测失败或能力受限' }}</strong>
            <span class="pill" :class="customProbeResult.ok ? 'completed' : 'failed'">{{ customProbeResult.upload_mode || '未知模式' }}</span>
          </div>
          <small>{{ customProbeResult.detail }}</small>
          <div v-if="customProbeResult.capabilities?.length" class="row wrap gap-6">
            <span v-for="cap in customProbeResult.capabilities" :key="cap" class="pill info">{{ cap }}</span>
          </div>
        </div>

        <div class="row end wrap gap-8">
          <button type="button" :disabled="customProbing || customSaving" @click="probeCustom">
            <Zap />{{ customProbing ? '正在探测…' : '探测连通性与上传能力' }}
          </button>
          <button v-if="customEditingId" type="button" :disabled="customSaving" @click="customOpen = false; resetCustomForm(customForm.provider)">取消编辑</button>
          <button type="submit" class="primary" :disabled="customSaving || customProbing">
            <CloudUpload />{{ customSaving ? '保存中…' : (customEditingId ? '保存连接修改' : '保存存储账号') }}
          </button>
        </div>
        <small>提示：保存后在上方的订阅分配列表勾选需要直传到该存储的订阅即可生效。</small>
      </form>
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
    <form v-if="oauthProviders.length" class="inset stack" @submit.prevent="startLogin()">
      <strong>添加网盘账号</strong>
      <small>使用设备码直接登录，无需回调地址，内网 HTTP 也可正常完成授权。</small>
      <label>网盘类型
        <select v-model="provider">
          <option v-for="p in oauthProviders" :key="p.id" :value="p.id">{{ p.name }}</option>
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
.small-muted {
  font-size: 12px;
  color: var(--muted);
}
</style>
