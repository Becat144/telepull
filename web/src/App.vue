<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  Activity, ArrowDownToLine, CircleUserRound, Crown, ExternalLink,
  HardDrive, Link2, LogOut, Menu, Moon, Play, Settings2, Sun, X,
} from 'lucide-vue-next'
import { appUrl, auth, bytes, connected, dashboard, duration, errorText, openSession, percent, post, rate, refresh, repeat, run, samples, signOut, speed, toast, transportSecure } from './api'
import Login from './Login.vue'
import Confirm from './Confirm.vue'
import { answer } from './confirm'
import Drawer from './Drawer.vue'
import OnboardingWizard from './OnboardingWizard.vue'
import QuickDownload from './QuickDownload.vue'
import { useRoute, useRouter } from 'vue-router'
import { navGroups, navigation, type NavItem } from './router'
import { currentProfile, profileBase, profileId, profiles, refreshProfiles } from './api'

const route = useRoute()
const router = useRouter()
const groupedNav = navGroups.map(g => ({
  ...g,
  items: navigation.filter(item => item.group === g.key),
}))
const topbarTitle = computed(() => String(route.meta?.groupTitle || route.name || ''))

function isNavActive(item: NavItem) {
  return route.path === item.prefix || route.path.startsWith(item.prefix + '/')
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
const user = ref(false)
const guide = ref(false)
const quickOpen = ref(false)
const currentUrl = computed(() => location.origin + router.resolve(route.fullPath).href)
const bootError = ref('')
const resuming = ref(false)
const now = ref(Date.now() / 1000)
const warning = computed(() => dashboard.value?.disk_paused || dashboard.value?.volumes?.some(v => v.warning))
const flood = computed(() => (dashboard.value?.flood_until || 0) - now.value)
const resumeLeft = computed(() => Math.max(0, (dashboard.value?.download_resume_at || 0) - now.value))
const showDualLagNotice = computed(() => {
  const d = dashboard.value
  if (!d || hideDualTip.value || d.telegram.dual_session || !d.counts?.downloading) return false
  return d.sources?.some(s => s.enabled && s.auto_watch && s.actual_poll_lag_sec > 30)
})

const queueBadge = computed(() => {
  const d = dashboard.value
  if (!d) return { text: '空闲', cls: 'idle' }
  if (d.download_pausing) return { text: '暂停中', cls: 'warn' }
  if (d.download_paused) return { text: '已暂停', cls: 'warn' }
  if (d.counts?.downloading) return { text: '下载中', cls: 'active' }
  if (d.counts?.pending) return { text: '排队中', cls: 'active' }
  return { text: '空闲', cls: 'idle' }
})

const primaryNasVolume = computed(() => {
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

const nasUsedPercent = computed(() => {
  const v = primaryNasVolume.value
  if (!v || v.state === 'error' || !v.total) return 0
  return percent(Math.max(0, v.total - v.free), v.total)
})

watch(dashboard, (current, previous) => {
  if (!current) { guide.value = quickOpen.value = user.value = menu.value = false; answer(false) }
  else if (!previous) guide.value = !current.telegram.online && profileId === 'main' && route.path !== '/connect/account'
})
function switchProfile(event: Event) {
  const id = (event.target as HTMLSelectElement).value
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
  <div v-else-if="dashboard" class="shell" @keydown.esc="menu = user = false">
    <button v-if="menu" type="button" aria-label="关闭导航" class="scrim" @click="menu = false" />
    <aside :class="{ open: menu }">
      <div class="brand">
        <img :src="appUrl('plane.svg')" alt="">
        <div>
          Telegram
          <small>视频下载器</small>
        </div>
      </div>
      <select v-if="profiles.length > 1" class="profile-select" :value="profileId" aria-label="切换 Telegram 账号" @change="switchProfile">
        <option v-for="p in profiles" :key="p.id" :value="p.id" :disabled="!p.running">
          {{ p.name }} · {{ p.online ? '在线' : p.running ? '待登录' : '未运行' }}
        </option>
      </select>
      <nav aria-label="主导航">
        <div v-for="group in groupedNav" :key="group.key" class="nav-section">
          <span class="nav-label">{{ group.label }}</span>
          <RouterLink
            v-for="item in group.items"
            :key="item.path"
            :to="item.path"
            :class="{ 'nav-active': isNavActive(item) }"
            :aria-current="isNavActive(item) ? 'page' : undefined"
            @click="menu = false"
          >
            <component :is="item.icon" />
            <span>{{ item.name }}</span>
            <span v-if="item.prefix === '/tasks' && dashboard.counts?.downloading" class="nav-badge">
              {{ dashboard.counts.downloading }}
            </span>
            <i
              v-else-if="item.prefix === '/connect'"
              class="nav-dot"
              :class="{ online: dashboard.telegram.online }"
              aria-hidden="true"
            />
          </RouterLink>
        </div>
      </nav>
      <div class="aside-status" aria-label="传输队列与存储概览">
        <RouterLink class="aside-status-block" to="/tasks" @click="menu = false">
          <div class="aside-status-head">
            <span class="aside-status-title"><Activity />传输队列</span>
            <span class="aside-status-pill" :class="queueBadge.cls">{{ queueBadge.text }}</span>
          </div>
          <div class="aside-status-nums">
            <span>下载 <b>{{ dashboard.counts?.downloading || 0 }}</b></span>
            <span>等待 <b>{{ dashboard.counts?.pending || 0 }}</b></span>
            <span :class="{ danger: (dashboard.counts?.failed || 0) > 0 }">失败 <b>{{ dashboard.counts?.failed || 0 }}</b></span>
          </div>
          <div class="aside-status-sub">
            今日入库 <b>{{ dashboard.telegram.stats?.today_files || 0 }}</b> 个 · 累计 {{ bytes(dashboard.telegram.stats?.total_bytes || 0) }}
          </div>
        </RouterLink>
        <RouterLink v-if="primaryNasVolume" class="aside-status-block" to="/storage" @click="menu = false">
          <div class="aside-status-head">
            <span class="aside-status-title"><HardDrive />NAS 存储</span>
            <span class="aside-status-pct" :class="{ danger: primaryNasVolume.warning || nasUsedPercent >= 90 }">
              {{ primaryNasVolume.state === 'error' ? '异常' : nasUsedPercent + '%' }}
            </span>
          </div>
          <template v-if="primaryNasVolume.state !== 'error'">
            <div class="aside-bar" role="progressbar" :aria-valuenow="nasUsedPercent" aria-valuemin="0" aria-valuemax="100">
              <i :class="{ low: primaryNasVolume.warning || nasUsedPercent >= 90 }" :style="{ width: nasUsedPercent + '%' }" />
            </div>
            <div class="aside-status-sub">
              可用 <b>{{ bytes(primaryNasVolume.free) }}</b> · 共 {{ bytes(primaryNasVolume.total) }}
            </div>
          </template>
          <div v-else class="aside-status-sub danger">暂时无法读取存储卷容量</div>
        </RouterLink>
      </div>
      <div class="aside-foot">
        <span class="ver">v{{ dashboard.version }}</span>
        <i class="live-dot" :class="{ online: connected }" aria-hidden="true" />
        <span>{{ connected ? '实时连接正常' : '连接恢复中' }}</span>
      </div>
    </aside>
    <div class="workspace">
      <header class="topbar">
        <div class="topbar-inner">
          <button type="button" class="mobile icon" aria-label="打开导航" @click="menu = true"><Menu /></button>
          <div class="topbar-title">
            <h1 class="clip">{{ topbarTitle }}</h1>
          </div>
          <button v-if="dashboard.telegram.online" class="primary" type="button" @click="quickOpen = true">
            <Link2 /><span class="wide">链接下载</span>
          </button>
          <button type="button" class="status-chip" @click="dashboard.telegram.online || profiles.length > 1 ? router.push('/connect/account') : (guide = true)">
            <i :class="{ online: dashboard.telegram.online }" aria-hidden="true" />
            <Crown v-if="dashboard.telegram.profile?.is_premium" class="chip-crown" />
            <span class="clip chip-name">
              {{ profiles.length > 1 ? currentProfile?.name : dashboard.telegram.online ? (dashboard.telegram.profile?.display_name || 'Telegram 在线') : '未登录' }}
            </span>
          </button>
          <span class="rate" title="当前实时下载速率">
            <ArrowDownToLine /><span class="rate-val">{{ rate(speed) }}</span>
          </span>
          <button type="button" class="icon" :aria-label="dark ? '切换浅色主题' : '切换暗色主题'" :title="dark ? '切换浅色主题' : '切换暗色主题'" @click="theme(true)">
            <Sun v-if="dark" /><Moon v-else />
          </button>
          <a class="icon external" title="在新窗口打开" aria-label="在新窗口打开" :href="currentUrl" target="_blank" rel="noopener">
            <ExternalLink />
          </a>
          <div class="dropdown">
            <button type="button" class="plain" aria-label="管理员菜单" :aria-expanded="user" @click="user = !user">
              <CircleUserRound /><span class="wide">管理员</span>
            </button>
            <template v-if="user">
              <button type="button" class="dismiss" aria-label="关闭菜单" @click="user = false" />
              <div class="popup">
                <RouterLink to="/settings/download" @click="user = false"><Settings2 />系统设置</RouterLink>
                <a :href="currentUrl" target="_blank" rel="noopener" @click="user = false"><ExternalLink />在新窗口打开</a>
                <button type="button" class="danger" @click="exit"><LogOut />退出登录</button>
              </div>
            </template>
          </div>
        </div>
      </header>
      <main class="content stack" @click="user = false">
        <div v-if="dashboard.download_paused && !route.path.startsWith('/tasks')" class="notice warn row">
          <span v-if="dashboard.download_pausing">队列将在当前文件传输完成后安全暂停。</span>
          <span v-else>
            下载队列已全局暂停，等待中的任务暂不开始传输。
            <template v-if="resumeLeft > 0">（{{ duration(resumeLeft) }} 后自动恢复）</template>
          </span>
          <button type="button" class="primary push" :disabled="resuming" @click="resumeDownload"><Play />继续下载</button>
        </div>
        <div v-if="showDualLagNotice" class="notice row">
          <span>当前正在传输大视频，新消息检查正在排队等待。如需边下边实时检查，可在「连接配置 → Telegram 账号」开启并发加速通道。</span>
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
            v-on="route.path === '/dashboard' ? { connect: () => (guide = true), quick: () => (quickOpen = true) } : {}"
          />
        </RouterView>
      </main>
    </div>

    <Drawer v-if="guide" title="首次配置向导" @close="guide = false">
      <div v-if="!transportSecure" class="notice warn">HTTP 会明文传输凭据，建议切换至 HTTPS。</div>
      <OnboardingWizard @close="guide = false" />
    </Drawer>

    <QuickDownload v-if="quickOpen" @close="quickOpen = false" />
  </div>
  <Confirm />
  <Transition name="toast-pop">
    <button v-if="toast" type="button" class="toast" :class="{ danger: toast.error }" role="alert" @click="toast = undefined">
      <span>{{ toast.text }}</span><X />
    </button>
  </Transition>
</template>

<style scoped>
.chip-crown {
  width: 13px;
  height: 13px;
  color: var(--amber);
}
.chip-name {
  max-width: 128px;
}
</style>
