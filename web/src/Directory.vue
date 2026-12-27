<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ArrowUp, ExternalLink, Folder, FolderOpen, FolderPlus, ShieldOff } from 'lucide-vue-next'
import { api, desktopPickDir, desktopRevealPath, desktopRevokeRoot, desktopState, notify, post, query, run } from './api'
import type { DesktopState, Directory, DirectoryItem } from './models'
import {
  currentPlatform, dirPlaceholder, folderNotWritableHint, folderPermissionHint, isDesktop, rootBadge,
} from './platform'
defineProps<{optional?:boolean}>()
const path = defineModel<string>({required:true})
const listing = ref<Directory>()
const roots = ref<DirectoryItem[]>([])
const busy = ref(false)
const desktop = ref<DesktopState>()
const pickBusy = ref(false)
let browseSeq = 0
let rootsSeq = 0
let probeSeq = 0
// 桌面端动态授权根目录：仅真实桌面壳启用原生对话框与移除按钮，非默认根允许移除。
const desktopActive = computed(() => Boolean(desktop.value?.desktop || isDesktop.value))
const dynamicRoots = computed(() => desktop.value?.dynamic_roots || [])
const defaultRoot = computed(() => desktop.value?.default_root || '')
const permissionHint = computed(() => folderPermissionHint(currentPlatform.value, desktopActive.value))
const notWritableHint = computed(() => folderNotWritableHint(currentPlatform.value, desktopActive.value))
// 每个根目录独立计算徽标：不可写 > 已授权 > fnOS 共享目录（恢复授权 vs 共享视觉区分）
function badgeText(dir: DirectoryItem) {
  return rootBadge(currentPlatform.value, desktopActive.value, dir)
}

onMounted(async () => {
  await refreshRoots()
  if (isDesktop.value) {
    // 桌面壳：拉取授权根列表用于展示移除按钮；接口不可用时静默降级为普通浏览模式。
    try {
      desktop.value = await desktopState()
    } catch {
      desktop.value = undefined
    }
  }
})

/** 重新拉取顶层根目录列表（fs/browse 不带 path 时返回根目录条目）。 */
async function refreshRoots() {
  const seq = ++rootsSeq
  try {
    const res = await api<Directory>('fs/browse')
    if (seq !== rootsSeq) return
    roots.value = res.items || []
    // 只同步顶层空路径列表，绝不触碰 browseSeq，也不覆盖正在浏览的子目录面板
    if (listing.value && !listing.value.path) listing.value = res
  } catch {
    // 仅当前最新根列表请求失败才清空根 chips；保留手动浏览面板不受影响
    if (seq !== rootsSeq) return
    roots.value = []
  }
}

async function browse(value='') {
  if (busy.value) return
  const seq = ++browseSeq
  const rootRequest = value ? undefined : ++rootsSeq
  busy.value=true
  try {
    await run(async () => {
      const res = await api<Directory>('fs/browse'+query({path:value}))
      if (rootRequest !== undefined && rootRequest === rootsSeq) roots.value = res.items || []
      if (seq === browseSeq) listing.value = res
    })
  } finally {
    if (seq === browseSeq) busy.value = false
  }
}
const probeBusy = ref(false)
async function probe(value:string, select=false) {
  const seq = ++probeSeq
  probeBusy.value=true
  try {
    await run(async () => {
      await post('fs/probe',{path:value})
      // 探测使用独立序号：普通测试写入不打断浏览；仅最新一次“验证并选用”关闭面板并使旧浏览失效
      if (select && seq === probeSeq) { ++browseSeq; busy.value=false; path.value=value; listing.value=undefined }
    },'目录可写')
  } finally {
    if (seq === probeSeq) probeBusy.value=false
  }
}
/** 桌面端：弹出系统原生目录选择对话框，选中后自动刷新根列表并切换到该路径。 */
async function pickLocalFolder() {
  if (pickBusy.value) return
  pickBusy.value = true
  await run(async () => {
    const res = await desktopPickDir(listing.value?.path || path.value || '')
    if (res.canceled || !res.path) return
    await Promise.all([refreshDesktopRoots(), refreshRoots()])
    path.value = res.path
    listing.value = undefined
    notify(res.writable === false ? `已授权 ${res.path}（当前只读）` : `已授权并切换到 ${res.path}`)
  })
  pickBusy.value = false
}
/** 桌面端：在系统文件管理器（资源管理器 / Finder）中定位当前目录。 */
async function revealCurrent() {
  const target = listing.value?.path || path.value || defaultRoot.value
  if (!target) return
  await run(() => desktopRevealPath(target))
}
async function refreshDesktopRoots() {
  try { desktop.value = await desktopState() } catch { /* 保留旧状态 */ }
}
/** 判断 target 是否位于 root 之下（等于该根或以 root + '/' / root + '\' 开头）。 */
function isUnderRoot(target: string | undefined, root: string) {
  if (!target) return false
  return target === root || target.startsWith(root + '/') || target.startsWith(root + '\\')
}
/** 桌面端：移除动态授权的非默认根目录；409 表示该目录仍被订阅或默认目录引用。 */
async function removeRoot(root: string) {
  if (!root || root === defaultRoot.value) return
  await run(async () => {
    try {
      await desktopRevokeRoot(root)
      await Promise.all([refreshDesktopRoots(), refreshRoots()])
      // 当前浏览位置或输入框路径位于被移除根目录下时，清空列表并回退到默认根。
      if (isUnderRoot(listing.value?.path, root) || isUnderRoot(path.value, root)) {
        listing.value = undefined
        path.value = defaultRoot.value || ''
      }
      notify('已移除授权目录')
    } catch (e) {
      const err = e as { status?: number }
      if (err?.status === 409) {
        notify('该目录已被订阅或默认下载目录引用，请先调整相关订阅后再移除', true)
        return
      }
      throw e
    }
  })
}
</script>
<template>
  <div class="stack tight">
    <label>目标目录<input v-model.trim="path" :required="!optional" :placeholder="dirPlaceholder(currentPlatform, desktopActive)"></label>
    <div class="row">
      <button type="button" :disabled="busy" @click="browse()"><FolderOpen/>浏览目录</button>
      <button type="button" :disabled="probeBusy||!path" @click="probe(path)">测试写入</button>
      <button v-if="desktopActive" type="button" class="primary" :disabled="pickBusy" @click="pickLocalFolder"><FolderPlus/>选择本地文件夹…</button>
      <button v-if="desktopActive" type="button" :disabled="pickBusy||(!path && !defaultRoot)" @click="revealCurrent"><ExternalLink/>在文件管理器中打开</button>
    </div>
    <small v-if="desktopActive">{{ permissionHint }}</small>
    <div v-if="roots.length" class="choices">
      <div
        v-for="dir in roots"
        :key="dir.path"
        class="choice-chip"
        :class="{ 'chip-active': path === dir.path }"
      >
        <button
          type="button"
          :disabled="busy || dir.writable === false"
          :class="{ primary: path === dir.path }"
          :title="dir.writable === false ? notWritableHint : dir.path"
          @click="probe(dir.path, true)"
        >
          <Folder/>{{ dir.name || dir.path }}
          <span class="pill" :class="dir.writable === false ? 'failed' : 'completed'">
            {{ badgeText(dir) }}
          </span>
        </button>
        <button
          v-if="desktopActive && dynamicRoots.includes(dir.path)"
          type="button"
          class="root-remove"
          title="移除此授权目录"
          aria-label="移除此授权目录"
          :disabled="pickBusy"
          @click="removeRoot(dir.path)"
        >
          <ShieldOff />
        </button>
      </div>
    </div>
    <div v-if="listing" class="inset stack tight">
      <strong>{{ listing.path || '已授权目录' }}</strong>
      <div class="folders">
        <button v-if="listing.path" type="button" :disabled="busy" @click="browse(listing.parent)"><ArrowUp/>上一级</button>
        <button v-for="dir in listing.items" :key="dir.path" type="button" :disabled="busy" @click="browse(dir.path)">
          <Folder/>{{ dir.name || dir.path }}
          <span v-if="!listing.path && dir.authorized" class="pill completed">已授权</span>
        </button>
        <small v-if="!listing.items?.length">没有可浏览的子目录</small>
      </div>
      <div class="row end"><button type="button" @click="listing=undefined">收起</button><button type="button" :disabled="busy||!listing.path" class="primary" @click="probe(listing.path,true)">验证并选用</button></div>
    </div>
  </div>
</template>
<style scoped>
/* 根目录条目容器：选择按钮与移除按钮为同级独立元素，移除按钮始终可聚焦可点击。 */
.choice-chip {
  display: flex;
  align-items: stretch;
  gap: 6px;
  min-width: 0;
}
.choice-chip > button:first-child {
  flex: 1;
  min-width: 0;
}
.choice-chip.chip-active {
  /* 激活态由内部选择按钮的 primary 类承载，容器保持中性边框以避免双重强调 */
}
.root-remove {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 26px;
  align-self: center;
  border-radius: 7px;
  color: var(--muted, #8b93a3);
  flex-shrink: 0;
}
.root-remove:hover:not(:disabled) {
  color: var(--red);
  background: var(--rose, rgba(220, 60, 60, 0.12));
}
.root-remove:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.root-remove > svg { width: 15px; height: 15px }
</style>
