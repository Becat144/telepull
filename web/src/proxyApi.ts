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
  ProxySubscriptionsResponse,
  SpeedTest,
} from './models'

export const getProxyStatus = () => api<ProxyStatus>('proxy/status')

export const setProxyMode = (body: ProxyModePayload) =>
  api<ProxyStatus>('proxy/mode', 'PUT', body)

export const retryProxy = () => post<ProxyStatus>('proxy/retry')

export const runProxySpeedtest = (body: ProxySpeedTestRequest = {}) =>
  post<SpeedTest>('proxy/speedtest', body)

export const listProxyNodes = () => api<ProxyNodesResponse>('proxy/nodes')

export const importProxyNodes = (body: ProxyImportRequest) =>
  post<ProxyImportResponse>('proxy/nodes/import', body)

export const selectProxyNode = (id: string, body: ProxySelectNodeRequest = {}) =>
  post<ProxyStatus>(`proxy/nodes/${encodeURIComponent(id)}/select`, body)

export const testProxyNode = (id: string) =>
  post<ProxyNodeTestResult>(`proxy/nodes/${encodeURIComponent(id)}/test`)

export const deleteProxyNode = (id: string) =>
  api<ProxyDeleteNodeResponse>(`proxy/nodes/${encodeURIComponent(id)}`, 'DELETE')

export const listProxySubscriptions = () =>
  api<ProxySubscriptionsResponse>('proxy/subscriptions')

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
