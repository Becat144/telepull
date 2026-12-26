import { computed, ref } from 'vue'
import { api, dashboard } from './api'

export const allStorage = computed(() => {
  const d = dashboard.value
  return d?.storage?.length ? d.storage : (d?.volumes ?? []).map(v => ({ ...v, cloud: false, state: '' as const }))
})

/** 云盘配额响应结构（对应 GET /api/drive/quotas） */
interface DriveQuota {
  id: string
  email: string
  used: number
  total: number | null
  failed: boolean
}

export const quotas = ref<DriveQuota[]>([])
export const quotaError = ref(false)
let pending: Promise<void> | undefined
let controller = new AbortController()

// 侧栏和存储页共享同一次配额请求，退出账号后丢弃未完成的响应。
export function loadQuotas() {
  const { signal } = controller
  return pending ??= api<DriveQuota[]>('drive/quotas', 'GET', undefined, signal)
    .then(data => {
      if (signal.aborted) return
      quotas.value = data ?? []
      quotaError.value = false
    })
    .catch(() => { if (!signal.aborted) quotaError.value = true })
    .finally(() => { if (!signal.aborted) pending = undefined })
}

export function clearQuotas() {
  controller.abort()
  controller = new AbortController()
  pending = undefined
  quotas.value = []
  quotaError.value = false
}

export function quotaPercentText(used: number, total: number) {
  if (total <= 0) return '0%'
  if (used > 0 && used < total / 100) return '<1%'
  return Math.min(100, Math.floor((100 * used) / total)) + '%'
}
