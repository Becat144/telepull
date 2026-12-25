import { api, post } from './api'
import type {
  ProxyCreateSubscriptionRequest,
  ProxyCreateSubscriptionResponse,
  ProxyDeleteNodeResponse,
  ProxyDeleteSubscriptionResponse,
  ProxyImportRequest,
  ProxyImportResponse,
  ProxyMode,
  ProxyModePayload,
  ProxyNodeTestResult,
  ProxyNodesResponse,
  ProxyRefreshSubscriptionRequest,
  ProxyRefreshSubscriptionResponse,
  ProxySelectNodeRequest,
  ProxySpeedTestRequest,
  ProxyState,
  ProxyStatus,
  ProxySubscriptionView,
  SpeedTest,
} from './models'

export interface SubscriptionUserInfo {
  upload: number
  download: number
  total: number
  expire?: number
}

export interface ProxySubscriptionItem extends ProxySubscriptionView {
  user_info?: SubscriptionUserInfo
}

export interface ProxySubscriptionsListResponse {
  items: ProxySubscriptionItem[]
  total: number
  revision: number
}

export interface ProxyStatusEx extends ProxyStatus {
  memory_bytes?: number
}

export type SiteTestTargetId = 'telegram' | 'telegram_api' | 'google' | 'github'

export interface SiteTestResult {
  target: SiteTestTargetId | string
  ok: boolean
  rtt_ms: number
  status_code?: number
  error?: string
  checked_at: number
}

export interface ProxyIPInfo {
  ip?: string
  country?: string
  country_code?: string
  region?: string
  city?: string
  isp?: string
  org?: string
  asn?: string
  timezone?: string
  latitude?: number
  longitude?: number
  checked_at: number
  cached?: boolean
  error?: string
}

export const getProxyStatus = () => api<ProxyStatusEx>('proxy/status')

export const setProxyMode = (body: ProxyModePayload) =>
  api<ProxyStatusEx>('proxy/mode', 'PUT', body)

export const retryProxy = () => post<ProxyStatusEx>('proxy/retry')

export const runProxySpeedtest = (body: ProxySpeedTestRequest = {}) =>
  post<SpeedTest>('proxy/speedtest', body)

export const runProxySiteTest = (target: SiteTestTargetId) =>
  post<SiteTestResult>('proxy/site-test', { target })

export const getProxyIPInfo = (refresh = false) =>
  api<ProxyIPInfo>(refresh ? 'proxy/ip-info?refresh=1' : 'proxy/ip-info')

export const listProxyNodes = () => api<ProxyNodesResponse>('proxy/nodes')

export const importProxyNodes = (body: ProxyImportRequest) =>
  post<ProxyImportResponse>('proxy/nodes/import', body)

export const selectProxyNode = (id: string, body: ProxySelectNodeRequest = {}) =>
  post<ProxyStatusEx>(`proxy/nodes/${encodeURIComponent(id)}/select`, body)

export const testProxyNode = (id: string) =>
  post<ProxyNodeTestResult>(`proxy/nodes/${encodeURIComponent(id)}/test`)

export const deleteProxyNode = (id: string) =>
  api<ProxyDeleteNodeResponse>(`proxy/nodes/${encodeURIComponent(id)}`, 'DELETE')

export const listProxySubscriptions = () =>
  api<ProxySubscriptionsListResponse>('proxy/subscriptions')

export const createProxySubscription = (body: ProxyCreateSubscriptionRequest) =>
  post<ProxyCreateSubscriptionResponse>('proxy/subscriptions', body)

export const refreshProxySubscription = (id: string, body: ProxyRefreshSubscriptionRequest = {}) =>
  post<ProxyRefreshSubscriptionResponse>(`proxy/subscriptions/${encodeURIComponent(id)}/refresh`, body)

export const deleteProxySubscription = (id: string) =>
  api<ProxyDeleteSubscriptionResponse>(`proxy/subscriptions/${encodeURIComponent(id)}`, 'DELETE')

export function proxyModeLabel(mode?: ProxyMode | string) {
  switch (mode) {
    case 'external': return '外部代理'
    case 'builtin': return '内置代理'
    default: return '直连'
  }
}

export function proxyStateMeta(state?: ProxyState | string, available = true): { label: string; pillClass: string } {
  if (!available) return { label: '核心缺失', pillClass: 'debug' }
  switch (state) {
    case 'running': return { label: '运行中', pillClass: 'completed' }
    case 'starting': return { label: '正在启动', pillClass: 'downloading' }
    case 'switching': return { label: '正在切换', pillClass: 'downloading' }
    case 'stopping': return { label: '正在停止', pillClass: 'warn' }
    case 'backoff': return { label: '等待重试', pillClass: 'warn' }
    case 'failed': return { label: '启动失败', pillClass: 'failed' }
    default: return { label: '未启用', pillClass: 'debug' }
  }
}

export function fetchChannelLabel(mode?: string) {
  switch (mode) {
    case 'direct': return '直连'
    case 'proxy': return '走当前代理'
    default: return '自动'
  }
}

export function protocolLabel(proto?: string) {
  const value = (proto || '').toLowerCase()
  switch (value) {
    case 'vless': return 'VLESS'
    case 'vmess': return 'VMess'
    case 'trojan': return 'Trojan'
    case 'ss':
    case 'shadowsocks': return 'SS'
    case 'hysteria2':
    case 'hy2': return 'Hy2'
    case 'anytls': return 'AnyTLS'
    case 'socks5':
    case 'socks': return 'SOCKS5'
    case 'http': return 'HTTP'
    case 'https': return 'HTTPS'
    default: return proto ? proto.toUpperCase() : 'UNKNOWN'
  }
}

export function formatEndpoint(server?: string, port?: number) {
  if (!server) return port ? `:${port}` : '—'
  const host = server.includes(':') && !server.startsWith('[') ? `[${server}]` : server
  return port ? `${host}:${port}` : host
}

export function mbps(bps = 0) {
  return ((bps * 8) / 1_000_000).toFixed(1)
}

export function countryFlag(code?: string) {
  const c = (code || '').trim().toUpperCase()
  if (!/^[A-Z]{2}$/.test(c)) return '🌐'
  return String.fromCodePoint(...[...c].map(ch => 0x1f1e6 + ch.charCodeAt(0) - 65))
}

export function formatExpireDate(unixSec?: number) {
  if (!unixSec || unixSec <= 0) return '长期有效'
  return new Date(unixSec * 1000).toLocaleDateString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).replace(/\//g, '-')
}
