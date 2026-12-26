<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  Bell, CircleCheck, Cable, Plus, Compass, Link2, FileUp, History, ExternalLink, HardDrive, House,
  Layers, SquarePlay, LogOut, Menu, Moon, Play, Radio, RotateCcw, Search, Settings2, Sun,
  TriangleAlert, UserRound, Users, X, Download,
} from 'lucide-vue-next'
import {
  appUrl, auth, connected, notify, onPush, currentProfile, dashboard, duration, errorText,
  openSession, post, profileBase, profileId, profiles, refresh, refreshProfiles, repeat,
  run, samples, signOut, speed, toast, transportSecure,
} from './api'
import AsideStorage from './AsideStorage.vue'
import Login from './Login.vue'
import Confirm from './Confirm.vue'
import { answer } from './confirm'
import Drawer from './Drawer.vue'
import OnboardingWizard from './OnboardingWizard.vue'
import QuickDownload from './QuickDownload.vue'
import CommandPalette from './CommandPalette.vue'
import { useRoute, useRouter } from 'vue-router'
import { navGroups, navigation, isNavActive, type NavItem } from './router'

type QuickPayload = { links?: string; tab?: 'link' | 'import'; autoParse?: boolean }

const route = useRoute()
const router = useRouter()
const groupedNav = navGroups.map(g => ({
  ...g,
  items: navigation.filter(item => item.group === g.key),
}))
const topbarTitle = computed(() => String(route.meta?.groupTitle || route.name || ''))

function navActive(item: NavItem) {
  return isNavActive(item, route.path)
}

const dark = ref(matchMedia('(prefers-color-scheme:dark)').matches)
const hideDualTip = ref(false)
try {
  const preference = localStorage.getItem('theme')
  if (preference) dark.value = preference === 'dark'
  hideDualTip.value = localStorage.getItem('hide_dual_tip') === '1'
} catch { /* 部分飞牛内嵌窗口禁止第三方存储，沿用系统主题。 */ }
function theme(toggle = false) {
  if (toggle) dark.value = !dark.value
  document.documentElement.dataset.theme = dark.value ? 'dark' : 'light'
  if (toggle) {
    try { localStorage.setItem('theme', document.documentElement.dataset.theme) }
    catch { /* 当前窗口仍然可切换主题。 */ }
  }
}
theme()

function dismissDualTip() {
  hideDualTip.value = true
  try { localStorage.setItem('hide_dual_tip', '1') } catch { /* ignore */ }
}

const menu = ref(false)
const navClose = ref<HTMLButtonElement>()
const profileTrigger = ref<HTMLButtonElement>()
const compactNav = window.matchMedia('(max-width: 1000px)')
let navTrigger: HTMLElement | null = null

function openNav(event: MouseEvent) {
  navTrigger = event.currentTarget as HTMLElement
  user.value = false
  menu.value = true
}

function onProfileFocusOut(event: FocusEvent) {
  if (event.relatedTarget instanceof Node && !(event.currentTarget as HTMLElement).contains(event.relatedTarget)) {
    user.value = false
  }
}

function resetNav() {
  menu.value = false
}
onMounted(() => compactNav.addEventListener('change', resetNav))
onUnmounted(() => compactNav.removeEventListener('change', resetNav))
watch(menu, open => {
  if (open) navClose.value?.focus()
  else {
    navTrigger?.focus({ preventScroll: true })
    navTrigger = null
  }
}, { flush: 'post' })
const user = ref(false)
const guide = ref(false)
const quickOpen = ref(false)
const quickInitialLinks = ref('')
const quickInitialTab = ref<'link' | 'import'>('link')
const quickAutoParse = ref(false)

const searchOpen = ref(false)
const alertsOpen = ref(false)
const alertsDlg = ref<HTMLDialogElement>()

const currentUrl = computed(() => location.origin + router.resolve(route.fullPath).href)
const bootError = ref('')
const resuming = ref(false)
const now = ref(Date.now() / 1000)
const warning = computed(() => dashboard.value?.disk_paused || dashboard.value?.volumes?.some(v => v.warning))
const flood = computed(() => (dashboard.value?.flood_until || 0) - now.value)
const resumeLeft = computed(() => Math.max(0, (dashboard.value?.download_resume_at || 0) - now.value))
const failedCount = computed(() => dashboard.value?.counts?.failed || 0)
const hasAlerts = computed(() => failedCount.value > 0 || Boolean(warning.value) || flood.value > 0 || !connected.value)
const activeAlertCount = computed(() =>
  (failedCount.value > 0 ? 1 : 0) + (warning.value ? 1 : 0) + (flood.value > 0 ? 1 : 0) + (!connected.value ? 1 : 0),
)

const showDualLagNotice = computed(() => {
  const d = dashboard.value
  if (!d || hideDualTip.value || d.telegram.dual_session || !d.counts?.downloading) return false
  return d.sources?.some(s => s.enabled && s.auto_watch && s.actual_poll_lag_sec > 30)
})

const accountDisplayName = computed(() =>
  currentProfile.value?.name || dashboard.value?.telegram.profile?.display_name || '主账号',
)
const createSheet = ref<HTMLDialogElement>()
function createItem(kind: 'link' | 'import' | 'add' | 'scan') {
  createSheet.value?.close()
  if (kind === 'link' || kind === 'import') openQuick({ tab: kind })
  else void router.push({ path: kind === 'add' ? '/sources' : '/sources/scans', query: { action: kind } })
}

const mobileNavItems = [
  { to: '/dashboard', label: '首页', icon: House, match: (p: string) => p === '/dashboard' },
  { to: '/tasks', label: '任务', icon: Download, match: (p: string) => p === '/tasks' || p === '/tasks/history' || p === '/tasks/index' || p === '/all-tasks' },
  { to: '/tasks/library', label: '媒体', icon: SquarePlay, match: (p: string) => p === '/tasks/library' },
]

watch(dashboard, (current, previous) => {
  if (!current) { guide.value = quickOpen.value = user.value = menu.value = false; answer(false) }
  else if (!previous) guide.value = !current.telegram.online && profileId === 'main' && route.path !== '/connect/account'
})
// 合并短时间内的完成事件，保留当前操作反馈及错误提示。
const completedBatch = new Set<number>()
let completionTimer: number | undefined
onPush(event => {
  if (event.type !== 'task_status' || document.hidden) return
  const task = event.data as { status?: string; task_id?: number }
  if (task?.status !== 'completed' || !task.task_id) return
  completedBatch.add(task.task_id)
  if (completionTimer !== undefined) return
  completionTimer = window.setTimeout(() => {
    if (dashboard.value && !toast.value && !document.hidden) notify(`${completedBatch.size} 个下载任务已完成`)
    completedBatch.clear()
    completionTimer = undefined
  }, 700)
})
onUnmounted(() => window.clearTimeout(completionTimer))

function switchProfile(event: Event) {
  const id = (event.target as HTMLSelectElement).value
  if (id !== profileId) location.assign(profileBase(id) + route.path.slice(1))
}
function switchProfileLink(id: string) {
  user.value = false
  if (id !== profileId) location.assign(profileBase(id) + route.path.slice(1))
}

repeat(() => {
  if (auth.value?.authenticated && !document.hidden) void run(refreshProfiles)
}, 15000)

async function init() {
  bootError.value = ''
  try { await openSession() } catch (e) { bootError.value = errorText(e) }
}
onMounted(init)
watch(() => route.fullPath, () => { menu.value = user.value = false })

repeat(() => {
  now.value = Date.now() / 1000
  if (dashboard.value) samples.value = [...samples.value.slice(-59), speed.value]
}, 1000)
repeat(() => { if (auth.value?.authenticated && !document.hidden) void run(refresh) }, 5000)

async function exit() {
  if (await run(() => post('auth/logout'))) {
    signOut()
    guide.value = quickOpen.value = user.value = menu.value = false
  }
}

async function resumeDownload() {
  if (resuming.value) return
  resuming.value = true
  try {
    await run(async () => {
      await post('downloader/resume')
      await refresh()
    }, '已恢复下载队列')
  } finally {
    resuming.value = false
  }
}

function openQuick(payload: QuickPayload = {}) {
  quickInitialLinks.value = payload.links || ''
  quickInitialTab.value = payload.tab || 'link'
  quickAutoParse.value = Boolean(payload.autoParse)
  quickOpen.value = true
}

function openAlerts() {
  user.value = false
  alertsOpen.value = true
  if (alertsDlg.value && !alertsDlg.value.open) alertsDlg.value.showModal()
}
function closeAlerts() {
  alertsOpen.value = false
  if (alertsDlg.value?.open) alertsDlg.value.close()
}

function onGlobalKeydown(e: KeyboardEvent) {
  if (e.isComposing || !dashboard.value || menu.value || document.querySelector('dialog[open]:not(.palette-dialog)')) return
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
    e.preventDefault()
    user.value = false
    searchOpen.value = !searchOpen.value
  } else if (e.key === 'Escape' && user.value) {
    user.value = false
    profileTrigger.value?.focus()
  }
}
onMounted(() => window.addEventListener('keydown', onGlobalKeydown))
onUnmounted(() => window.removeEventListener('keydown', onGlobalKeydown))
</script>

<template>
  <div v-if="auth?.authenticated && profiles.length && !currentProfile?.running" class="center-screen stack" role="status">
    <p>该账号已停用或未能启动。</p>
    <a class="button primary" :href="profileBase('main') + 'connect/account'">返回主账号管理</a>
  </div>
  <div v-else-if="!auth || (auth.authenticated && !dashboard)" class="center-screen stack" role="status">
    <img class="splash-logo" :src="appUrl('plane.svg')" width="52" height="52" alt="">
    <p class="muted">{{ bootError || '正在连接管理台…' }}</p>
    <button v-if="bootError" type="button" class="primary" @click="init">重新连接</button>
  </div>
  <Login v-else-if="!auth.authenticated" />
  <div v-else-if="dashboard" class="shell" :class="{ home: route.path === '/dashboard' }">
    <a :inert="menu" href="#content" class="skip-link">跳转到主内容</a>
    <button v-if="menu" type="button" aria-label="关闭导航" tabindex="-1" class="scrim" @click="menu = false" />
    <aside id="main-nav" :class="{ open: menu }" :role="menu ? 'dialog' : undefined"
      :aria-modal="menu || undefined" aria-label="工作区导航" @keydown.esc="menu = false">
      <button v-if="menu" ref="navClose" type="button" class="icon nav-close" aria-label="关闭主导航" @click="menu = false"><X /></button>
      <RouterLink class="brand aside-brand" to="/dashboard" aria-label="TelePull 工作台" @click="menu = false">
        <img :src="appUrl('plane.svg')" width="36" height="36" alt="">
        <span>TelePull</span>
      </RouterLink>

      <select v-if="profiles.length > 1" class="profile-select" :value="profileId" aria-label="切换 Telegram 账号" @change="switchProfile">
        <option v-for="p in profiles" :key="p.id" :value="p.id" :disabled="!p.running">
          {{ p.name }} · {{ p.online ? '在线' : p.running ? '待登录' : '未运行' }}
        </option>
      </select>

      <nav aria-label="主导航">
        <div v-for="group in groupedNav" :key="group.key" class="nav-section" :aria-label="group.label" role="group">
          <RouterLink
            v-for="item in group.items"
            :key="item.path"
            :to="item.path"
            :class="{ 'nav-active': navActive(item) }"
            :aria-current="navActive(item) ? 'page' : undefined"
            @click="menu = false"
          >
            <component :is="item.icon" />
            <span>{{ item.name }}</span>
          </RouterLink>
        </div>
      </nav>

      <AsideStorage @navigate="menu = false" />

      <div class="aside-foot">
        <span class="aside-status-text">
          <i class="live-dot" :class="{ online: connected }" aria-hidden="true" />
          {{ connected ? '服务正常' : '重连中' }}
        </span>
        <span class="ver">v{{ dashboard.version }}</span>
      </div>
    </aside>

    <div class="workspace" :inert="menu">
      <header class="topbar">
        <div class="topbar-inner">
          <button type="button" class="icon mobile topbar-menu-btn" aria-label="打开主导航" :aria-expanded="menu" aria-controls="main-nav" @click="openNav"><Menu /></button>
          <div class="topbar-title">
            <span v-if="route.path === '/dashboard'" class="mobile-logo"><img :src="appUrl('plane.svg')" width="26" height="26" alt="">TelePull</span>
            <h2 class="clip">{{ topbarTitle }}</h2>
          </div>

          <button type="button" class="global-search-trigger" aria-label="全局搜索 (Ctrl K)" @click="searchOpen = true">
            <Search />
            <span>搜索</span>
          </button>

          <div class="topbar-actions">
            <button
              type="button"
              class="icon topbar-icon theme-btn"
              :aria-label="dark ? '切换浅色主题' : '切换深色主题'"
              :title="dark ? '切换浅色主题' : '切换深色主题'"
              @click="theme(true)"
            >
              <Sun v-if="dark" /><Moon v-else />
            </button>
            <button
              type="button"
              class="icon topbar-icon bell-btn"
              :class="{ 'has-alerts': hasAlerts }"
              aria-label="通知与告警"
              :title="hasAlerts ? '有 ' + activeAlertCount + ' 项提醒待查看' : '通知与告警'"
              @click="openAlerts"
            >
              <Bell />
              <i v-if="hasAlerts" class="bell-dot" aria-hidden="true" />
            </button>
          </div>

          <div class="dropdown profile-area" @focusout="onProfileFocusOut">
            <button type="button" ref="profileTrigger" class="plain profile-trigger" aria-label="账号菜单" :aria-controls="user ? 'profile-actions' : undefined" :aria-expanded="user" @click.stop="user = !user">
              <span class="avatar landscape" role="img" :aria-label="accountDisplayName" :title="accountDisplayName" />
            </button>
            <template v-if="user">
              <button type="button" class="dismiss" tabindex="-1" aria-label="关闭菜单" @click="user = false" />
              <div id="profile-actions" class="popup profile-popup" role="group" aria-label="账号操作">
                <div class="popup-account-head">
                  <strong class="clip">{{ accountDisplayName }}</strong>
                  <small>{{ dashboard.telegram.online ? 'Telegram 已连接' : 'Telegram 未登录' }}</small>
                </div>
                <RouterLink to="/connect/account" @click="user = false"><UserRound />账号与连接</RouterLink>
                <template v-if="profiles.length > 1">
                  <div class="popup-divider" />
                  <div class="popup-sub-label">切换账号</div>
                  <button
                    v-for="p in profiles"
                    :key="p.id"
                    type="button"
                    :disabled="!p.running || p.id === profileId"
                    @click="switchProfileLink(p.id)"
                  >
                    <Users />{{ p.name }}<small class="push">{{ p.id === profileId ? '当前' : p.online ? '在线' : '' }}</small>
                  </button>
                </template>
                <div class="popup-divider" />
                <RouterLink to="/settings/download" @click="user = false"><Settings2 />系统设置</RouterLink>
                <a :href="currentUrl" target="_blank" rel="noopener" @click="user = false"><ExternalLink />在新窗口打开</a>
                <div class="popup-divider" />
                <button type="button" class="danger" @click="exit"><LogOut />退出登录</button>
              </div>
            </template>
          </div>
        </div>
      </header>

      <main id="content" class="content stack" @click="user = false">
        <div v-if="dashboard.download_paused && !route.path.startsWith('/tasks')" class="notice warn row">
          <span v-if="dashboard.download_pausing">队列将在当前文件传输完成后安全暂停。</span>
          <span v-else>
            下载队列已全局暂停，等待中的任务暂不开始传输。
            <template v-if="resumeLeft > 0">（{{ duration(resumeLeft) }} 后自动恢复）</template>
          </span>
          <button type="button" class="primary push" :disabled="resuming" @click="resumeDownload"><Play />继续下载</button>
        </div>
        <div v-if="showDualLagNotice" class="notice row">
          <span>当前正在传输大视频，新消息检查正在排队等待。如需边下边实时检查，可在「账号与连接 → Telegram 账号」开启并发加速通道。</span>
          <RouterLink to="/connect/account" class="link push">前往开启</RouterLink>
          <button class="plain" type="button" @click="dismissDualTip">不再提示</button>
        </div>
        <div v-if="flood > 0 || warning || !connected" class="notice warn row">
          <span v-if="flood > 0">Telegram 限流保护中，约 {{ duration(flood) }} 后自动恢复。</span>
          <span v-if="warning">存储空间不足或卷不可用。{{ dashboard.disk_paused ? dashboard.disk_paused + ' 个任务已暂停。' : '' }}</span>
          <span v-if="!connected">实时连接已断开，正在重连。</span>
        </div>

        <RouterView v-slot="{ Component }">
          <component
            :is="Component"
            :key="String(route.meta?.hub || route.path)"
            v-on="route.path === '/dashboard' ? {
              connect: () => (guide = true),
              quick: (payload?: QuickPayload) => openQuick(payload || {}),
            } : {}"
          />
        </RouterView>
      </main>
    </div>

    <!-- 移动端底部导航（≤660px 显示，最多 5 项） -->
    <nav :inert="menu" class="bottom-nav" aria-label="移动导航">
      <template v-for="item in mobileNavItems" :key="item.to">
        <button v-if="item.to === '/tasks/library'" type="button" class="create-trigger" aria-label="新建下载或订阅" aria-haspopup="dialog" @click="createSheet?.showModal()">
          <span><Plus /></span>
        </button>
        <RouterLink :to="item.to" :class="{ active: item.match(route.path) }" :aria-current="item.match(route.path) ? 'page' : undefined">
          <component :is="item.icon" aria-hidden="true" />
          <span>{{ item.label }}</span>
        </RouterLink>
      </template>
      <button type="button" :class="{ active: menu || !mobileNavItems.some(item => item.match(route.path)) }" :aria-expanded="menu" aria-label="我的与更多导航" aria-controls="main-nav" @click="openNav">
        <UserRound aria-hidden="true" />
        <span>我的</span>
      </button>
    </nav>

    <dialog ref="createSheet" class="create-sheet" aria-label="新建下载或订阅" @click.self="createSheet?.close()">
      <div>
        <header class="row split"><h2>新建</h2><button type="button" class="icon" aria-label="关闭" @click="createSheet?.close()"><X /></button></header>
        <button type="button" @click="createItem('link')"><Link2 />粘贴链接下载</button>
        <button type="button" @click="createItem('add')"><Radio />添加频道订阅</button>
        <button type="button" @click="createItem('import')"><FileUp />批量导入链接</button>
        <button type="button" @click="createItem('scan')"><History />扫描历史消息</button>
      </div>
    </dialog>

    <!-- 通知与告警弹窗 -->
    <dialog
      ref="alertsDlg"
      class="two-factor alerts-dialog"
      aria-labelledby="alerts-title"
      @cancel.prevent="closeAlerts"
      @close="alertsOpen = false"
      @click="e => { if (e.target === alertsDlg) closeAlerts() }"
    >
      <div class="modal-header">
        <h2 id="alerts-title">通知与告警</h2>
        <button type="button" class="icon" aria-label="关闭通知" @click="closeAlerts"><X /></button>
      </div>
      <div class="stack alerts-body">
        <template v-if="hasAlerts">
          <div v-if="failedCount > 0" class="inset alert-item row split">
            <div class="row alert-lead">
              <TriangleAlert class="danger" />
              <div>
                <strong>有 {{ failedCount }} 个任务下载失败</strong>
                <small>可前往任务列表查看原因并一键重试</small>
              </div>
            </div>
            <RouterLink to="/tasks?status=failed" class="button primary small-btn" @click="closeAlerts"><RotateCcw />查看并重试失败任务</RouterLink>
          </div>
          <div v-if="warning" class="inset alert-item row split">
            <div class="row alert-lead">
              <HardDrive class="warning" />
              <div>
                <strong>存储空间告警</strong>
                <small>{{ dashboard.disk_paused ? dashboard.disk_paused + ' 个任务因空间不足暂停' : '部分存储卷可用空间不足或读取异常' }}</small>
              </div>
            </div>
            <RouterLink to="/storage" class="button small-btn" @click="closeAlerts"><HardDrive />检查存储空间</RouterLink>
          </div>
          <div v-if="flood > 0" class="inset alert-item row split">
            <div class="row alert-lead">
              <Bell class="warning" />
              <div>
                <strong>Telegram 限流保护中</strong>
                <small>约 {{ duration(flood) }} 后自动恢复请求</small>
              </div>
            </div>
            <RouterLink to="/connect/proxy" class="button small-btn" @click="closeAlerts">检查代理</RouterLink>
          </div>
          <div v-if="!connected" class="inset alert-item row split">
            <div class="row alert-lead">
              <Cable class="warning" />
              <div>
                <strong>实时连接已断开</strong>
                <small>WebSocket 正在自动重连，可检查代理与连接设置</small>
              </div>
            </div>
            <RouterLink to="/connect/proxy" class="button small-btn" @click="closeAlerts">连接配置</RouterLink>
          </div>
        </template>
        <div v-else class="empty">
          <Bell />
          <span>当前没有待处理的通知，服务运行正常</span>
        </div>
      </div>
      <div class="modal-footer">
        <RouterLink to="/sources/scans" class="plain" @click="closeAlerts"><Compass />历史扫描</RouterLink>
        <RouterLink to="/all-tasks" class="plain" @click="closeAlerts"><Layers />统一队列</RouterLink>
        <button type="button" class="primary" @click="closeAlerts">知道了</button>
      </div>
    </dialog>

    <CommandPalette :open="searchOpen" @close="searchOpen = false" @quick="p => openQuick(p)" />

    <Drawer v-if="guide" title="首次配置向导" @close="guide = false">
      <div v-if="!transportSecure" class="notice warn">HTTP 会明文传输凭据，建议切换至 HTTPS。</div>
      <OnboardingWizard @close="guide = false" />
    </Drawer>

    <QuickDownload
      v-if="quickOpen"
      :initial-links="quickInitialLinks"
      :initial-tab="quickInitialTab"
      :auto-parse="quickAutoParse"
      @close="quickOpen = false"
    />
  </div>
  <Confirm />
  <Transition name="toast-pop">
    <button v-if="toast" :inert="menu" type="button" class="toast" :class="{ danger: toast.error }" role="alert" @click="toast = undefined">
      <CircleCheck v-if="!toast.error" aria-hidden="true" /><span>{{ toast.text }}</span><X />
    </button>
  </Transition>
</template>

<style scoped>
.profile-crown {
  width: 13px;
  height: 13px;
  color: var(--amber);
}

.alerts-dialog {
  width: min(580px, 94vw);
  max-height: 86dvh;
  overflow-y: auto;
}

.alerts-body {
  margin-top: 14px;
  margin-bottom: 14px;
}

.alert-item {
  flex-wrap: wrap;
  padding: 12px 14px;
}

.alert-lead {
  align-items: flex-start;
  min-width: 200px;
  flex: 1;
}

.alert-lead svg {
  width: 20px;
  height: 20px;
  margin-top: 2px;
}
</style>
