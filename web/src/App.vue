<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  ArrowDownToLine, CircleUserRound, Crown, ExternalLink,
  Link2, LogOut, Menu, Moon, Play, Settings2, Sun, X,
} from 'lucide-vue-next'
import { appUrl, auth, connected, dashboard, duration, errorText, openSession, post, rate, refresh, repeat, run, samples, signOut, speed, toast, transportSecure } from './api'
import Login from './Login.vue'
import Confirm from './Confirm.vue'
import { answer } from './confirm'
import Account from './Account.vue'
import Drawer from './Drawer.vue'
import QuickDownload from './QuickDownload.vue'
import { useRoute, useRouter } from 'vue-router'
import { navGroups, navigation } from './router'

const route = useRoute()
const router = useRouter()
const groupedNav = navGroups.map(g => ({
  ...g,
  items: navigation.filter(item => item.group === g.key),
}))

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

watch(dashboard, (current, previous) => {
  if (!current) { guide.value = quickOpen.value = user.value = menu.value = false; answer(false) }
  else if (!previous) guide.value = !current.telegram.online
})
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
  await run(async () => {
    await post('downloader/resume')
    await refresh()
  }, '已恢复下载队列')
  resuming.value = false
}
</script>
<template>
  <div v-if="!auth || (auth.authenticated && !dashboard)" class="center-screen stack" role="status">
    <img :src="appUrl('plane.svg')" width="52" height="52" alt="" style="border-radius:13px;box-shadow:0 6px 20px rgba(0,122,255,0.22)">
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
      <nav aria-label="主导航">
        <div v-for="group in groupedNav" :key="group.key" class="nav-section">
          <span class="nav-label">{{ group.label }}</span>
          <RouterLink v-for="item in group.items" :key="item.path" :to="item.path" @click="menu = false">
            <component :is="item.icon" />
            <span>{{ item.name }}</span>
            <span v-if="item.path === '/tasks' && dashboard.counts?.downloading" class="nav-badge">
              {{ dashboard.counts.downloading }}
            </span>
            <i
              v-else-if="item.path === '/settings/account'"
              class="nav-dot"
              :class="{ online: dashboard.telegram.online }"
              aria-hidden="true"
            />
          </RouterLink>
        </div>
      </nav>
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
            <h1 class="clip">{{ route.name }}</h1>
          </div>
          <button v-if="dashboard.telegram.online" class="primary" type="button" @click="quickOpen = true">
            <Link2 /><span class="wide">链接下载</span>
          </button>
          <button type="button" class="status-chip" @click="dashboard.telegram.online ? router.push('/settings/account') : (guide = true)">
            <i :class="{ online: dashboard.telegram.online }" aria-hidden="true" />
            <Crown v-if="dashboard.telegram.profile?.is_premium" style="width:13px;height:13px;color:var(--amber)" />
            <span class="clip" style="max-width:128px">
              {{ dashboard.telegram.online ? (dashboard.telegram.profile?.display_name || 'Telegram 在线') : '未登录' }}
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
                <RouterLink to="/settings/download" @click="user = false"><Settings2 />下载与归档</RouterLink>
                <a :href="currentUrl" target="_blank" rel="noopener" @click="user = false"><ExternalLink />在新窗口打开</a>
                <button type="button" class="danger" @click="exit"><LogOut />退出登录</button>
              </div>
            </template>
          </div>
        </div>
      </header>
      <main class="content stack" @click="user = false">
        <div v-if="dashboard.download_paused && route.path !== '/tasks'" class="notice warn row">
          <span v-if="dashboard.download_pausing">队列将在当前文件传输完成后安全暂停。</span>
          <span v-else>
            下载队列已全局暂停，等待中的任务暂不开始传输。
            <template v-if="resumeLeft > 0">（{{ duration(resumeLeft) }} 后自动恢复）</template>
          </span>
          <button type="button" class="primary push" :disabled="resuming" @click="resumeDownload"><Play />继续下载</button>
        </div>
        <div v-if="showDualLagNotice" class="notice row">
          <span>当前正在传输大视频，新消息检查正在排队等待。如需边下边实时检查，可在「连接与系统 → Telegram 账号」开启并发加速通道。</span>
          <button class="plain push" type="button" @click="dismissDualTip">不再提示</button>
        </div>
        <div v-if="flood > 0 || warning || !connected" class="notice warn row">
          <span v-if="flood > 0">Telegram 限流保护中，约 {{ duration(flood) }} 后自动恢复。</span>
          <span v-if="warning">存储空间不足或卷不可用。{{ dashboard.disk_paused ? dashboard.disk_paused + ' 个任务已暂停。' : '' }}</span>
          <span v-if="!connected">实时连接已断开，正在重连。</span>
        </div>
        <RouterView v-slot="{ Component }">
          <component
            :is="Component"
            :key="route.fullPath"
            v-on="route.path === '/dashboard' ? { connect: () => (guide = true), quick: () => (quickOpen = true) } : {}"
          />
        </RouterView>
      </main>
    </div>

    <Drawer v-if="guide" title="连接 Telegram" @close="guide = false">
      <div v-if="!transportSecure" class="notice warn">HTTP 会明文传输凭据，建议切换至 HTTPS。</div>
      <Account wizard @finish="guide = false" />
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
