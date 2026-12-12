<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { Activity, ArrowDownToLine, CircleUserRound, ExternalLink,
  LogOut, Menu, Moon, Settings2, Sun, X } from 'lucide-vue-next'
import { appUrl, auth, bytes, connected, dashboard, duration, errorText, openSession, post, refresh, repeat, run, samples, signOut, speed, toast, transportSecure } from './api'
import Login from './Login.vue'
import Confirm from './Confirm.vue'
import { answer } from './confirm'
import Account from './Account.vue'
import Drawer from './Drawer.vue'
import { useRoute, useRouter } from 'vue-router'
import { navigation } from './router'
const route = useRoute()
const router = useRouter()
const dark = ref(matchMedia('(prefers-color-scheme:dark)').matches)
try {
  const preference = localStorage.getItem('theme')
  if (preference) dark.value=preference==='dark'
} catch { /* 部分飞牛内嵌窗口禁止第三方存储，沿用系统主题。 */ }
function theme(toggle = false) {
  if (toggle) dark.value = !dark.value
  document.documentElement.dataset.theme = dark.value ? 'dark' : 'light'
  if (toggle) {
    try { localStorage.setItem('theme',document.documentElement.dataset.theme) }
    catch { /* 当前窗口仍然可切换主题。 */ }
  }
}
theme()
const menu = ref(false)
const user = ref(false)
const guide = ref(false)
const currentUrl = computed(() => location.origin + router.resolve(route.fullPath).href)
const bootError = ref('')
const now = ref(Date.now()/1000)
const warning = computed(() => dashboard.value?.disk_paused || dashboard.value?.volumes?.some(v => v.warning))
const flood = computed(() => (dashboard.value?.flood_until || 0) - now.value)
watch(dashboard,(current,previous) => {
  if (!current) { guide.value=user.value=menu.value=false; answer(false) }
  else if (!previous) guide.value=!current.telegram.online
})
async function init() {
  bootError.value = ''
  try { await openSession() } catch (e) { bootError.value = errorText(e) }
}
onMounted(init)
watch(() => route.fullPath,() => { menu.value=user.value=false })
repeat(() => {
  now.value = Date.now()/1000
  if (dashboard.value) samples.value = [...samples.value.slice(-59),speed.value]
},1000)
repeat(() => { if (auth.value?.authenticated && !document.hidden) void run(refresh) },5000)
async function exit() {
  if (await run(() => post('auth/logout'))) {
    signOut()
    guide.value = user.value = menu.value = false
  }
}
</script>
<template>
  <div v-if="!auth || (auth.authenticated && !dashboard)" class="center-screen stack" role="status">
    <img :src="appUrl('plane.svg')" width="48" alt="">
    {{ bootError || '正在连接管理台…' }}
    <button v-if="bootError" @click="init">重新连接</button>
  </div>
  <Login v-else-if="!auth.authenticated"/>
  <div v-else-if="dashboard" class="shell" @keydown.esc="menu=user=false">
    <button v-if="menu" aria-label="关闭导航" class="scrim" @click="menu=false"/>
    <aside :class="{open:menu}">
      <div class="brand"><img :src="appUrl('plane.svg')" alt=""><div>Telegram<small>视频下载器</small></div></div>
      <nav>
        <RouterLink v-for="item in navigation" :key="item.path" :to="item.path" @click="menu=false">
          <component :is="item.icon"/>{{ item.name }}
          <b v-if="item.path==='/tasks' && dashboard.counts?.downloading">{{ dashboard.counts.downloading }}</b>
        </RouterLink>
      </nav>
      <div class="aside-foot"><span>v{{ dashboard.version }}</span><Activity/>{{ connected ? '实时连接正常' : '实时连接恢复中' }}</div>
    </aside>
    <div class="workspace">
      <header class="topbar">
        <button class="mobile icon" aria-label="打开导航" @click="menu=true"><Menu/></button>
        <h1>{{ route.name }}</h1>
        <button class="plain status" @click="guide=true"><i :class="{online:dashboard.telegram.online}"/>{{ dashboard.telegram.online ? '在线' : '未登录' }}</button>
        <span class="rate"><ArrowDownToLine/>{{ bytes(speed) }}/s</span>
        <button class="icon" :aria-label="dark ? '切换浅色主题' : '切换暗色主题'" :title="dark ? '浅色主题' : '暗色主题'" @click="theme(true)"><Sun v-if="dark"/><Moon v-else/></button>
        <a class="icon external" title="在新窗口打开" aria-label="在新窗口打开" :href="currentUrl" target="_blank" rel="noopener"><ExternalLink/></a>
        <div class="dropdown">
          <button class="plain" aria-label="管理员菜单" :aria-expanded="user" @click="user=!user"><CircleUserRound/><span class="wide">管理员</span></button>
          <template v-if="user">
            <button class="dismiss" aria-label="关闭菜单" @click="user=false"/>
            <div class="popup">
              <RouterLink to="/settings" @click="user=false"><Settings2/>系统设置</RouterLink>
              <a :href="currentUrl" target="_blank" rel="noopener" @click="user=false"><ExternalLink/>在新窗口打开</a>
              <button @click="exit"><LogOut/>退出登录</button>
            </div>
          </template>
        </div>
      </header>
      <main class="content stack" @click="user=false">
        <div v-if="dashboard.counts.downloading && !dashboard.telegram.dual_session && dashboard.sources.some(s=>s.enabled && s.auto_watch)" class="notice row">
          本批下载完成后将继续轮询。需要同时检查新消息时，可开启独立下载会话。
          <button class="link" @click="guide=true">会话管理</button>
        </div>
        <div v-if="flood>0 || warning || !connected" class="notice warn row">
          <span v-if="flood>0">Telegram 限流，约 {{ duration(flood) }} 后恢复。</span>
          <span v-if="warning">存储空间不足或卷不可用。{{ dashboard.disk_paused ? dashboard.disk_paused+' 个任务已暂停。' : '' }}</span>
          <span v-if="!connected">实时连接已断开，正在重连。</span>
        </div>
        <RouterView v-slot="{ Component }">
          <component :is="Component" :key="route.fullPath" v-on="route.path==='/dashboard' ? {connect:()=>guide=true} : {}"/>
        </RouterView>
      </main>
    </div>
    <Drawer v-if="guide" title="连接 Telegram" @close="guide=false">
      <div v-if="!transportSecure" class="notice warn">HTTP 会明文传输凭据，建议切换至 HTTPS。</div>
      <Account wizard @finish="guide=false"/>
    </Drawer>
  </div>
  <Confirm/>
  <button v-if="toast" class="toast" :class="{danger:toast.error}" role="alert" @click="toast=undefined">{{ toast.text }}<X/></button>
</template>
