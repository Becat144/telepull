import { computed, onMounted, onUnmounted, ref, shallowRef } from 'vue'
import type { Auth, Dashboard, DesktopCloseAction, DesktopPickDirResult, DesktopState, Page, Progress } from './models'

const rootBase = (() => {
  const href = document.querySelector('base')?.getAttribute('href') || '/'
  if (!href.startsWith('/')) return '/'
  return href.endsWith('/') ? href : href + '/'
})()
// 账号写入当前标签页的地址，避免其他标签页切号时误操作正在编辑的任务。
export const profileId = location.pathname.slice(rootBase.length).match(/^a\/([a-f0-9]{16})\//)?.[1] || 'main'
export const profileBase = (id: string) => id === 'main' ? rootBase : rootBase + 'a/' + id + '/'
export const appBase = profileBase(profileId)
export function appUrl(path: string) {
  path = path.replace(/^\/+/, '')
  // 桌面端接口属于整个应用的全局资源（原生对话框、窗口行为等），与登录态一致，
  // 多账号子路径 /a/<id>/ 下也必须命中根路径 /api/desktop/...。
  const shared = path.startsWith('api/auth/') || path.startsWith('api/profiles') || path.startsWith('api/desktop') || path === 'plane.svg'
  return (shared ? rootBase : appBase) + path
}

export type TelegramProfile = {
  id: string; name: string; enabled: boolean; running: boolean; online: boolean
  user_id: number; downloading: number; pending: number
}
export const profiles = ref<TelegramProfile[]>([])
export const currentProfile = computed(() => profiles.value.find(p => p.id === profileId))
let profileRequest = 0
export async function refreshProfiles() {
  const id = ++profileRequest
  const items = await api<TelegramProfile[]>('profiles')
  if (id === profileRequest) profiles.value = items
}

export const auth = ref<Auth>()
export const transportSecure = computed(() => Boolean(auth.value?.transport_secure) || location.protocol === 'https:')
export const dashboard = ref<Dashboard>()
export const primaryNasVolume = computed(() => {
  const d = dashboard.value
  if (!d) return undefined
  const local = (d.storage || []).filter(v => !v.cloud)
  const target = d.onboarding?.target_dir || ''
  if (local.length) {
    if (target) {
      const matched = local
        .filter(v => target === v.path || target.startsWith(v.path + '/'))
        .sort((a, b) => b.path.length - a.path.length)[0]
      if (matched) return matched
    }
    return local[0]
  }
  const fallback = d.volumes?.[0]
  return fallback ? { ...fallback, cloud: false, state: '' as const } : undefined
})

export const connected = ref(false)
export const speed = ref(0)
export const samples = ref<number[]>([])
export const toast = ref<{text:string; error:boolean}>()
let timeout: number
export function notify(text: string, error = false) {
  toast.value = { text, error }
  window.clearTimeout(timeout)
  timeout = window.setTimeout(() => { toast.value = undefined }, error ? 8000 : 3500)
}
export class RequestError extends Error {
  constructor(message: string, public status: number, public retryAfter: number) { super(message) }
}
export async function api<T = unknown>(path: string, method = 'GET', body?: unknown, signal?: AbortSignal): Promise<T> {
  const upload = body instanceof FormData
  const headers = new Headers()
  if (method !== 'GET') headers.set('X-Requested-With', 'XMLHttpRequest')
  if (body !== undefined && !upload) headers.set('Content-Type', 'application/json')
  const response = await fetch(appUrl('api/' + path), {
    method, headers, signal, credentials: 'same-origin', cache:'no-store',
    body: upload ? body : JSON.stringify(body),
  })
  const text = await response.text()
  let data: unknown = text
  if (text) {
    try { data = JSON.parse(text) } catch { /* 兼容服务端的纯文本错误 */ }
  }
  if (!response.ok) {
    if (response.status === 401 && auth.value?.authenticated && !path.startsWith('auth/')) signOut()
    const message = (data as {error?:string})?.error || (typeof data === 'string' && data.trim()) || '请求失败，请重试'
    throw new RequestError(message, response.status, Number(response.headers.get('Retry-After')))
  }
  if (typeof data === 'string' && data.startsWith('<!')) throw new Error('未找到管理接口，请检查反向代理')
  return data as T
}
export const post = <T = unknown>(path: string, body: unknown = {}) => api<T>(path, 'POST', body)
export const put = <T = unknown>(path: string, body: unknown = {}) => api<T>(path, 'PUT', body)
export const patch = <T = unknown>(path: string, body: unknown = {}) => api<T>(path, 'PATCH', body)
export const del = <T = unknown>(path: string, body?: unknown) => api<T>(path, 'DELETE', body)

// ===================== 桌面端原生交互接口 =====================
// 桌面版（Windows / macOS Wails 壳）专用：原生目录授权、资源管理器定位、窗口关闭行为。
export async function desktopState() {
  return api<DesktopState>('desktop/state')
}
export async function desktopPickDir(startPath = '') {
  return api<DesktopPickDirResult>('desktop/fs/pick-dir', 'POST', startPath ? { path: startPath } : {})
}
export async function desktopRevokeRoot(root: string) {
  return api<{ ok: boolean; removed: string }>('desktop/fs/roots', 'DELETE', { root })
}
export async function desktopRevealPath(path: string) {
  return api<{ ok: boolean }>('desktop/fs/reveal', 'POST', { path })
}
export async function desktopSetCloseAction(close_action: DesktopCloseAction) {
  return api<DesktopState>('desktop/window/close-action', 'PUT', { close_action })
}
export function query(params: Record<string,string|number>) {
  const result = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) if (value !== '') result.set(key, String(value))
  return '?' + result
}
export function errorText(error: unknown) {
  return error instanceof TypeError && /fetch/i.test(error.message) ? '无法连接服务器，请检查网络后重试'
    : error instanceof Error ? error.message : '请求未完成，请重试'
}
export async function run(work: () => Promise<unknown>, success?: string) {
  try {
    await work()
    if (success) notify(success)
    return true
  } catch (e) {
    notify(errorText(e), true)
    return false
  }
}

type Push = { type: string; data: unknown }
const listeners = new Set<(event: Push) => void>()
export function onPush(handle: (event: Push) => void) {
  onMounted(() => listeners.add(handle))
  onUnmounted(() => listeners.delete(handle))
}
let socket: WebSocket | undefined
let retry: number | undefined
let refreshTimeout: number | undefined
let session = 0
let lastRefresh = 0
export const live = shallowRef(new Map<number, Progress>())
export async function refresh() {
  if (!auth.value?.authenticated) return
  const epoch = session
  const sequence = ++lastRefresh
  const result = await api<Dashboard>('dashboard')
  if (epoch !== session || sequence !== lastRefresh) return
  dashboard.value = result
  if (!connected.value || !live.value.size) speed.value = result.speed_bps || 0
}
function connect() {
  if (!auth.value?.authenticated || socket) return
  const ws = new WebSocket((location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + appUrl('ws'))
  socket = ws
  ws.onopen = () => { if (socket === ws) connected.value = true }
  ws.onmessage = ({ data }) => {
    if (socket !== ws) return
    let event: Push
    try { event = JSON.parse(data) } catch { return }
    if (event.type === 'task_progress' && Array.isArray(event.data)) {
      const rows = event.data as Progress[]
      live.value = new Map(rows.map(row => [row.task_id, row]))
      speed.value = rows.reduce((sum,row) => sum + (row.speed_bps || 0), 0)
    }
    if (['disk_warning','task_status','poll_event'].includes(event.type)) {
      // 一个批次可能同时改变很多任务状态，合并突发事件，避免重复拉取总览。
      window.clearTimeout(refreshTimeout)
      refreshTimeout=window.setTimeout(() => run(refresh),150)
    }
    listeners.forEach(handle => handle(event))
  }
  ws.onclose = () => {
    if (socket !== ws) return
    socket = undefined
    connected.value = false
    live.value = new Map()
    retry = window.setTimeout(connect, 2500)
  }
}
export async function openSession() {
  auth.value = await api<Auth>('auth/status')
  if (auth.value.authenticated) {
    await refreshProfiles()
    if (!currentProfile.value?.running) return
    connect()
    await refresh()
  }
}
export function signOut() {
  session++
  profileRequest++
  profiles.value = []

  window.clearTimeout(retry)
  window.clearTimeout(refreshTimeout)
  socket?.close()
  socket = undefined
  connected.value = false
  live.value = new Map()
  dashboard.value = undefined
  speed.value = 0
  samples.value = []
  if (auth.value) auth.value.authenticated = false
}
export function usePage<T>(url: () => string, size = 15) {
  const rows = ref<T[]>([]) as import('vue').Ref<T[]>
  const total = ref(0)
  const page = ref(1)
  const loading = ref(false)
  const pages = computed(() => Math.max(1,Math.ceil(total.value / size)))
  let sequence = 0
  async function load(n = page.value) {
    const version = ++sequence
    loading.value = true
    const path = url()
    await run(async () => {
      const data = await api<Page<T>>(path + (path.includes('?') ? '&' : '?') + 'page=' + n + '&page_size=' + size)
      if (version !== sequence) return
      rows.value = data.items || []
      total.value = data.total
      page.value = n
      if (n > pages.value) await load(pages.value)
    })
    if (version === sequence) loading.value = false
  }
  return { rows, page, pages, total, load, loading }
}
export function repeat(work: () => void, milliseconds: number) {
  let id: number
  onMounted(() => { id = window.setInterval(work, milliseconds) })
  onUnmounted(() => window.clearInterval(id))
}
export function bytes(n = 0) {
  if (n < 1024) return n + ' B'
  const i = Math.min(4, Math.floor(Math.log(n) / Math.log(1024)))
  return Number((n / 1024 ** i).toFixed(2)) + ' ' + ['B','KB','MB','GB','TB'][i]
}
export function bytesFixed(n = 0) {
  if (n <= 0) return '0 B'
  if (n < 1024) return Math.round(n) + ' B'
  const i = Math.min(4, Math.floor(Math.log(n) / Math.log(1024)))
  const v = n / 1024 ** i
  const digits = i <= 1 ? 1 : (v >= 100 ? 1 : 2)
  return v.toFixed(digits) + ' ' + ['B', 'KB', 'MB', 'GB', 'TB'][i]
}
export function rateParts(bps = 0): [string, string] {
  if (!bps || bps <= 0) return ['0.00', 'KB/s']
  if (bps < 1024) return [String(Math.round(bps)), 'B/s']
  const i = Math.min(4, Math.floor(Math.log(bps) / Math.log(1024)))
  const v = bps / 1024 ** i
  const num = v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)
  return [num, ['B/s', 'KB/s', 'MB/s', 'GB/s', 'TB/s'][i]]
}
export function rate(bps = 0) {
  const [num, unit] = rateParts(bps)
  return `${num} ${unit}`
}
export function duration(n = 0) {
  if (n >= 3600) return Math.floor(n/3600) + ' 小时 ' + Math.floor(n%3600/60) + ' 分'
  return n >= 60 ? Math.floor(n/60) + ' 分 ' + Math.round(n%60) + ' 秒' : Math.round(n) + ' 秒'
}
export function when(value?: number | null) {
  return value ? new Date(value * 1000).toLocaleString('zh-CN',{ hour12:false }) : '暂无记录'
}
export function percent(value: number, total: number) {
  return total > 0 ? Math.min(100, Math.max(0, Math.round(value * 100 / total))) : 0
}
