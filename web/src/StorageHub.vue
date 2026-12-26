<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import {
  ArrowUpRight, CheckCircle2, CloudUpload, Copy,
  Eraser, FolderInput, HardDrive, Layers, LibraryBig, RefreshCw, Server, SlidersHorizontal, TriangleAlert,
} from 'lucide-vue-next'
import { api, bytes, dashboard as d, notify, percent, refresh, repeat, run, when } from './api'
import { allStorage, loadQuotas, quotas, quotaError, quotaPercentText } from './storage'
import type { Settings } from './models'
import DuplicatesPanel from './DuplicatesPanel.vue'
import StoragePoolsPanel from './StoragePoolsPanel.vue'
import RetentionTrashPanel from './RetentionTrashPanel.vue'
import LibraryImportDrawer from './LibraryImportDrawer.vue'

type StorageTab = 'overview' | 'duplicates' | 'pools' | 'retention'
const route = useRoute()
const router = useRouter()
const validStorageTabs: StorageTab[] = ['overview', 'duplicates', 'pools', 'retention']
const activeTab = ref<StorageTab>('overview')
const showImportDrawer = ref(false)

function applyStorageQuery(qTab: unknown) {
  if (qTab === 'import') {
    showImportDrawer.value = true
    if (activeTab.value !== 'overview') activeTab.value = 'overview'
    return
  }
  if (typeof qTab === 'string' && (validStorageTabs as string[]).includes(qTab)) {
    activeTab.value = qTab as StorageTab
  }
}

watch(
  () => route.query.tab,
  val => {
    applyStorageQuery(val)
    if (val) {
      const rest = { ...route.query }
      delete rest.tab
      void router.replace({ path: route.path, query: rest })
    }
  },
  { immediate: true },
)
const importReloadKey = ref(0)

/** 网盘直传账号元信息（对应 GET /api/drive） */
interface DriveAccountMeta {
  id: string
  provider: string
  email?: string
  folder?: string
  folder_url?: string
  sources: number[] | null
}

interface DriveStateMeta {
  accounts?: DriveAccountMeta[]
}

const driveAccounts = ref<DriveAccountMeta[]>([])
const settings = ref<Pick<Settings, 'default_target' | 'min_free_mb'>>()
const refreshing = ref(false)
const lastUpdatedAt = ref<number | null>(null)

let controller = new AbortController()

/** 加载网盘账号元数据与系统下载目录设置（可选增强信息，失败时静默降级） */
async function loadExtras(signal?: AbortSignal) {
  const [driveRes, settingsRes] = await Promise.allSettled([
    api<DriveStateMeta>('drive', 'GET', undefined, signal),
    api<Settings>('settings', 'GET', undefined, signal),
  ])
  if (driveRes.status === 'fulfilled') {
    driveAccounts.value = driveRes.value.accounts || []
  }
  if (settingsRes.status === 'fulfilled') {
    settings.value = {
      default_target: settingsRes.value.default_target,
      min_free_mb: settingsRes.value.min_free_mb,
    }
  }
}

/** 手动或初始化刷新本地存储与云盘配额数据 */
async function reloadAll(showToast = false) {
  if (refreshing.value) return
  refreshing.value = true
  controller.abort()
  controller = new AbortController()
  const { signal } = controller

  await run(async () => {
    await Promise.all([
      refresh(),
      loadQuotas(),
      loadExtras(signal),
    ])
    lastUpdatedAt.value = Math.floor(Date.now() / 1000)
  }, showToast ? '已更新存储视图' : undefined)


  refreshing.value = false
}

onMounted(() => {
  void reloadAll(false)
})

onUnmounted(() => {
  controller.abort()
})

// 页面可见时每 60 秒自动同步一次配额与容量
repeat(() => {
  if (!document.hidden) void reloadAll(false)
}, 60000)

/** NAS 本地存储卷（cloud === false） */
const nasVolumes = computed(() => allStorage.value.filter(v => !v.cloud))

/** 当前默认下载目录（优先取设置接口，其次取总览引导状态） */
const defaultTarget = computed(() => settings.value?.default_target || d.value?.onboarding?.target_dir || '')

/** 匹配默认下载目录所属的 NAS 存储卷路径 */
const activeTargetVolumePath = computed(() => {
  const target = defaultTarget.value
  if (!target) return ''
  return nasVolumes.value
    .filter(v => target === v.path || target.startsWith(v.path + '/'))
    .sort((a, b) => b.path.length - a.path.length)[0]?.path || ''
})

/** NAS 卷总可用空间（仅统计读取正常的本地卷） */
const nasTotalFree = computed(() =>
  nasVolumes.value.reduce((sum, v) => sum + (v.state === 'error' ? 0 : (v.free || 0)), 0),
)

/** 整体存储健康状态 */
const storageHealth = computed(() => d.value?.components?.storage)

const storageHealthLabel = computed(() => {
  const st = storageHealth.value?.status
  if (st === 'ok') return '正常'
  if (st === 'down') return '异常'
  if (st === 'degraded') return '降级'
  return d.value ? '未知' : '加载中'
})

const storageHealthClass = computed(() => {
  const st = storageHealth.value?.status
  if (st === 'ok') return 'completed'
  if (st === 'down') return 'failed'
  return 'warn'
})

/** 根据账号 ID 查找网盘元数据 */
function findDriveAccount(id: string) {
  return driveAccounts.value.find(acc => acc.id === id)
}

/** 格式化网盘服务商名称 */
function providerLabel(provider?: string) {
  if (provider === 'onedrive') return 'OneDrive'
  if (provider === 'google') return 'Google Drive'
  if (provider === 'webdav') return 'WebDAV'
  if (provider === 's3') return 'S3 兼容存储'
  return '云盘账号'
}


/** 复制路径到剪贴板并给出轻提示 */
async function copyPath(path: string, label = '路径') {
  if (!path) return
  try {
    await navigator.clipboard.writeText(path)
    notify(`${label}已复制到剪贴板`)
  } catch {
    notify('复制失败，请手动选择路径复制', true)
  }
}
</script>

<template>
  <div class="stack page-view storage-hub">
    <!-- 顶部操作栏：状态更新时间、手动刷新、快捷跳转 -->
    <div class="hub-bar">
      <div class="row gap-8">
        <span class="pill" :class="storageHealthClass">
          存储健康 · {{ storageHealthLabel }}
        </span>
        <small v-if="lastUpdatedAt" class="muted">更新于 {{ when(lastUpdatedAt) }}</small>
      </div>
      <div class="hub-actions">
        <button type="button" class="primary" @click="showImportDrawer = true">
          <FolderInput />导入存量视频
        </button>
        <button type="button" :disabled="refreshing" @click="reloadAll(true)">
          <RefreshCw :class="{ 'spin-icon': refreshing }" />
          {{ refreshing ? '刷新中…' : '刷新容量与配额' }}
        </button>
        <RouterLink class="button" to="/settings/download">
          <SlidersHorizontal />下载目录设置
        </RouterLink>
        <RouterLink class="button" to="/connect/drive">
          <CloudUpload />网盘直传管理
        </RouterLink>
      </div>
    </div>

    <!-- 存储管理子功能分段切换 -->
    <div class="hub-seg-bar">
      <div class="nav tabs" role="group" aria-label="存储管理功能分段">
        <button type="button" :aria-pressed="activeTab === 'overview'" :class="{ chosen: activeTab === 'overview' }" @click="activeTab = 'overview'">
          <HardDrive />容量与卷概览
        </button>
        <button type="button" :aria-pressed="activeTab === 'duplicates'" :class="{ chosen: activeTab === 'duplicates' }" @click="activeTab = 'duplicates'">
          <LibraryBig />去重与重复文件
        </button>
        <button type="button" :aria-pressed="activeTab === 'pools'" :class="{ chosen: activeTab === 'pools' }" @click="activeTab = 'pools'">
          <Layers />多存储池
        </button>
        <button type="button" :aria-pressed="activeTab === 'retention'" :class="{ chosen: activeTab === 'retention' }" @click="activeTab = 'retention'">
          <Eraser />自动清理与回收站
        </button>
      </div>
    </div>

    <template v-if="activeTab !== 'overview'">
      <DuplicatesPanel v-if="activeTab === 'duplicates'" :key="'dup-' + importReloadKey" />
      <StoragePoolsPanel v-else-if="activeTab === 'pools'" />
      <RetentionTrashPanel v-else-if="activeTab === 'retention'" />
    </template>

    <template v-if="activeTab === 'overview'">

    <!-- 磁盘空间不足或存储组件异常告警 -->
    <div v-if="d?.disk_paused" class="notice warn">
      <TriangleAlert />
      <span class="grow">
        当前有 <b>{{ d.disk_paused }}</b> 个任务因磁盘空间不足或存储不可用而暂停，请清理空间或检查下载目录状态。
      </span>
      <RouterLink class="link" to="/tasks">前往队列处理<ArrowUpRight /></RouterLink>
    </div>

    <div v-else-if="storageHealth && storageHealth.status !== 'ok'" class="notice warn">
      <TriangleAlert />
      <span class="grow">{{ storageHealth.detail || '存储状态存在异常，请检查下载目录配置与可用空间。' }}</span>
      <RouterLink class="link" to="/settings/download">检查目录配置<ArrowUpRight /></RouterLink>
    </div>

    <!-- 存储概览 KPI 卡片 -->
    <div class="kpi-grid">
      <RouterLink class="kpi-card" to="/settings/download">
        <span class="badge-icon" :class="storageHealth?.status === 'ok' ? 'completed' : storageHealth?.status === 'down' ? 'failed' : 'pending'">
          <CheckCircle2 v-if="storageHealth?.status === 'ok'" />
          <TriangleAlert v-else />
        </span>
        <div class="kpi-meta grow">
          <small>存储状态</small>
          <b class="kpi-val">{{ storageHealthLabel }}</b>
        </div>
        <ArrowUpRight class="kpi-arrow" />
      </RouterLink>

      <div class="kpi-card static-card">
        <span class="badge-icon brand"><HardDrive /></span>
        <div class="kpi-meta grow">
          <small>NAS 本地卷<span>（可用 {{ bytes(nasTotalFree) }}）</span></small>
          <b class="kpi-val">{{ nasVolumes.length }}</b>
        </div>
      </div>

      <RouterLink class="kpi-card" to="/connect/drive">
        <span class="badge-icon pending"><CloudUpload /></span>
        <div class="kpi-meta grow">
          <small>云盘配额账号</small>
          <b class="kpi-val">{{ quotas.length }}</b>
        </div>
        <ArrowUpRight class="kpi-arrow" />
      </RouterLink>
    </div>

    <!-- 1. NAS 本地与挂载存储 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><HardDrive />NAS 本地与挂载存储</h2>
        <div class="row gap-8">
          <span v-if="settings?.min_free_mb !== undefined" class="pill">
            安全预留 {{ settings.min_free_mb }} MB
          </span>
          <RouterLink class="link" to="/settings/download">修改目录与预留<ArrowUpRight /></RouterLink>
        </div>
      </div>

      <!-- 默认下载目录信息条 -->
      <div v-if="defaultTarget" class="inset row split gap-10">
        <div class="grow min-w-0">
          <div class="row gap-8">
            <strong>默认下载目录</strong>
            <span
              v-if="d?.onboarding"
              class="pill"
              :class="d.onboarding.target_writable ? 'completed' : 'failed'"
            >
              {{ d.onboarding.target_writable ? '可写正常' : '不可写' }}
            </span>
          </div>
          <div class="path-line clip" :title="defaultTarget">{{ defaultTarget }}</div>
        </div>
        <button type="button" class="plain" title="复制默认下载目录" @click="copyPath(defaultTarget, '默认下载目录')">
          <Copy />复制路径
        </button>
      </div>

      <div v-if="allStorage.length" class="storage-grid">
        <div v-for="v in allStorage" :key="v.path" class="volume stack tight">
          <div class="row split flex-nowrap">
            <strong class="row clip" :title="v.path">
              <CloudUpload v-if="v.cloud" /><Server v-else />
              <span class="clip">{{ v.cloud ? '挂载存储' : 'NAS 存储卷' }}</span>
              <span v-if="v.path === activeTargetVolumePath" class="pill info">默认目录所在卷</span>
            </strong>
            <span v-if="v.state === 'error'" class="pill warn">读取失败</span>
            <span v-else-if="!v.total || v.state === 'unknown'" class="pill">容量未知</span>
            <span v-else class="pill" :class="v.warning ? 'failed' : 'completed'">
              {{ v.warning ? '空间不足 · ' : '' }}{{ percent(v.total - v.free, v.total) }}%
            </span>
          </div>

          <div class="row split path-bar">
            <span class="path-line clip grow" :title="v.path">{{ v.path }}</span>
            <button type="button" class="icon" title="复制卷路径" @click="copyPath(v.path, '存储路径')">
              <Copy />
            </button>
          </div>

          <small v-if="v.state === 'error'" class="warning">暂时无法读取该存储卷容量</small>
          <small v-else-if="!v.total || v.state === 'unknown'" class="muted">挂载点未提供容量信息</small>
          <template v-else>
            <progress
              :class="{ low: v.warning || percent(v.total - v.free, v.total) >= 90 }"
              :value="percent(v.total - v.free, v.total)"
              max="100"
            />
            <div class="row split">
              <small :class="{ danger: v.warning }">可用 {{ bytes(v.free) }}</small>
              <small>已用 {{ bytes(Math.max(0, v.total - v.free)) }} · 共 {{ bytes(v.total) }}</small>
            </div>
          </template>
        </div>
      </div>

      <div v-else class="empty">
        <HardDrive />
        <span>{{ d?.storage == null ? '正在读取 NAS 存储卷…' : '尚未检测到本地存储卷，请先在系统设置中指定下载目录。' }}</span>
        <RouterLink class="button primary" to="/settings/download">前往设置下载目录</RouterLink>
      </div>
    </section>

    <!-- 2. 云盘账号配额 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><CloudUpload />云盘账号配额</h2>
        <div class="row gap-8">
          <span class="pill">{{ quotas.length }} 个已授权账号</span>
          <RouterLink class="link" to="/connect/drive">管理网盘账号<ArrowUpRight /></RouterLink>
        </div>
      </div>

      <div v-if="quotaError && !quotas.length" class="notice warn">
        <TriangleAlert />
        <span class="grow">暂时无法读取云盘账号配额，请检查网络代理设置或网盘授权状态。</span>
        <RouterLink class="link" to="/connect/proxy">代理设置<ArrowUpRight /></RouterLink>
        <RouterLink class="link" to="/connect/drive">网盘授权<ArrowUpRight /></RouterLink>
      </div>

      <div v-if="quotas.length" class="storage-grid">
        <div v-for="q in quotas" :key="q.id" class="volume stack tight">
          <div class="row split flex-nowrap">
            <strong class="row clip" :title="q.email || q.id">
              <CloudUpload />
              <span class="clip">{{ q.email || q.id }}</span>
            </strong>
            <span v-if="q.failed || quotaError" class="pill warn">读取失败</span>
            <span v-else-if="q.total" class="pill" :class="q.used >= q.total ? 'failed' : 'completed'">
              {{ quotaPercentText(q.used, q.total) }}
            </span>
            <span v-else class="pill">未设上限</span>
          </div>

          <div class="row split gap-8">
            <span class="pill debug">{{ providerLabel(findDriveAccount(q.id)?.provider) }}</span>
            <small v-if="findDriveAccount(q.id)?.sources?.length">
              已关联 {{ findDriveAccount(q.id)!.sources!.length }} 个订阅
            </small>
          </div>

          <div v-if="findDriveAccount(q.id)?.folder" class="row split path-bar">
            <span class="path-line clip grow" :title="findDriveAccount(q.id)!.folder">
              目标目录：{{ findDriveAccount(q.id)!.folder }}
            </span>
            <button
              type="button"
              class="icon"
              title="复制云盘目标目录"
              @click="copyPath(findDriveAccount(q.id)!.folder!, '云盘目录')"
            >
              <Copy />
            </button>
          </div>

          <small v-if="q.failed || quotaError" class="warning">
            配额读取失败，请检查 <RouterLink class="link" to="/connect/proxy">网络与代理</RouterLink> 或
            <RouterLink class="link" to="/connect/drive">重新授权网盘</RouterLink>
          </small>
          <template v-else>
            <progress
              v-if="q.total"
              :class="{ low: q.used >= q.total || (q.total > 0 && q.used / q.total >= 0.9) }"
              :value="Math.min(q.used, q.total)"
              :max="q.total"
            />
            <div class="row split">
              <small :class="{ danger: q.total != null && q.used >= q.total }">已用 {{ bytes(q.used) }}</small>
              <small>
                {{ q.total == null ? '未设上限' : `剩余 ${bytes(Math.max(0, q.total - q.used))} · 共 ${bytes(q.total)}` }}
              </small>
            </div>
          </template>
        </div>
      </div>

      <div v-else-if="!quotaError" class="empty">
        <CloudUpload />
        <span>暂无 Google Drive 配额信息。</span>
        <RouterLink class="button" to="/connect/drive">前往绑定云盘账号</RouterLink>
      </div>
      <small>Google Drive 配额最多缓存 5 分钟。</small>
      <small v-for="acc in driveAccounts.filter(a => a.provider !== 'google')" :key="acc.id">
        {{ providerLabel(acc.provider) }} · {{ acc.email || acc.id }} · 暂不支持读取配额
      </small>
    </section>
    </template>

    <LibraryImportDrawer
      v-if="showImportDrawer"
      @close="showImportDrawer = false"
      @imported="importReloadKey++; reloadAll(false)"
    />
  </div>
</template>

<style scoped>
.kpi-grid { grid-template-columns: repeat(3, minmax(0, 1fr)) }
.panel-head { flex-wrap:wrap; gap:6px }
.volume strong.row { display:flex; min-width:0; flex-wrap:wrap; gap:6px }
.volume.stack { gap:6px }
.storage-grid > :only-child { grid-column: 1 / -1 }
@media(max-width:735px){
  .kpi-grid { grid-template-columns: repeat(2, minmax(0, 1fr)) }
  .kpi-grid > :last-child { grid-column: 1 / -1 }
}
@media(max-width:600px){.kpi-meta small span { display:none }}

.storage-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.path-bar {
  gap: 6px;
  flex-wrap: nowrap;
  min-height: 28px;
}

.path-bar .icon {
  width: 28px;
  min-height: 28px;
}

.spin-icon {
  animation: storage-spin 0.9s linear infinite;
}

.hub-seg-bar { overflow-x: auto; }
@media (max-width: 735px) {
  .hub-actions, .hub-seg-bar .tabs {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    width: 100%;
    gap: 6px;
  }
  .hub-actions > *, .hub-seg-bar .tabs button {
    min-height: 44px;
    padding-inline: 4px;
    font-size: 13px;
    white-space: normal;
  }
  .hub-seg-bar .tabs button svg { display: none; }
  .kpi-card { flex-wrap: wrap; gap: 6px; }
}

@keyframes storage-spin {
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
}

@media (max-width: 820px) {
  .storage-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
