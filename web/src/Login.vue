<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowRight, Eye, EyeOff, LockKeyhole, ShieldAlert } from 'lucide-vue-next'
import { appUrl, auth, errorText, openSession, post, repeat, RequestError, transportSecure } from './api'

const setup = computed(() => auth.value?.setup_required && auth.value.setup_allowed)
const blocked = computed(() => auth.value?.setup_required && !auth.value.setup_allowed)
const platform = computed(() => auth.value?.platform || 'fnos')
const platformCopy = computed(() => {
  switch (platform.value) {
    case 'synology':
      return {
        subtitle: '群晖 DSM 7 原生套件',
        eyebrow: '群晖套件 · 管理台认证',
        desc: '免 Docker 原生部署于群晖 Synology DSM 7，自动监听下载、按标签智能分拣并生成影视刮削信息。',
        nfoTag: 'Emby / Jellyfin NFO',
        httpHint: '当前使用 HTTP，密码和验证码会以明文传输。建议通过群晖 DSM 反向代理 HTTPS 入口访问。',
        blockedHint: '管理员尚未初始化。请通过群晖套件安装向导重新安装，或在 SSH 中以套件用户运行 ',
      }
    case 'linux':
      return {
        subtitle: 'NAS / Linux 原生应用',
        eyebrow: '本地服务 · 管理台认证',
        desc: '免 Docker 原生部署于 Linux / NAS，自动监听下载、按标签智能分拣并生成影视刮削信息。',
        nfoTag: '媒体库 NFO 刮削',
        httpHint: '当前使用 HTTP，密码和验证码会以明文传输。建议通过 HTTPS 反向代理或启用内置 TLS 访问。',
        blockedHint: '管理员尚未初始化。请在设备上运行 ',
      }
    default:
      return {
        subtitle: '飞牛 NAS 原生应用',
        eyebrow: '飞牛应用 · 管理台认证',
        desc: '免 Docker 原生部署于飞牛 NAS，自动监听下载、按标签智能分拣并生成影视刮削信息。',
        nfoTag: '飞牛影视 NFO',
        httpHint: '当前使用 HTTP，密码和验证码会以明文传输。建议通过飞牛 HTTPS 桌面网关或 HTTPS 反向代理访问。',
        blockedHint: '管理员尚未初始化。请通过飞牛安装向导重新安装，或在 NAS 上运行 ',
      }
  }
})
const editionTag = computed(() => (auth.value?.edition === 'lite' ? 'Lite 轻量版' : ''))
const password = ref('')
const confirmation = ref('')
const confirmInsecureHTTP = ref(false)
const visible = ref(false)
const busy = ref(false)
const error = ref('')
const seconds = ref(0)
const insecureBlocked = computed(() => !transportSecure.value && !confirmInsecureHTTP.value)
repeat(() => { if (seconds.value > 0) seconds.value-- }, 1000)

async function submit() {
  if (busy.value || seconds.value || blocked.value || insecureBlocked.value) return
  busy.value = true
  error.value = ''
  try {
    if (setup.value) {
      if (confirmation.value !== password.value) throw new Error('两次输入的密码不一致')
      await post('auth/setup', { password: password.value })
      if (auth.value) auth.value.setup_required = false
    }
    await post('auth/login', { password: password.value })
    await openSession()
    if (!auth.value?.authenticated) throw new Error('浏览器未保存登录状态，请在新窗口打开或检查 Cookie 设置')
  } catch (e) {
    if (e instanceof RequestError && (e.status === 429 || e.status === 423)) seconds.value = e.retryAfter || 300
    error.value = errorText(e)
  } finally {
    busy.value = false
  }
}
</script>
<template>
  <main class="login">
    <section class="login-wrap">
      <div class="cover">
        <div class="brand">
          <img :src="appUrl('plane.svg')" alt="">
          <div>
            Telegram 视频下载器
            <small>{{ platformCopy.subtitle }}</small>
          </div>
        </div>
        <svg class="illustration" viewBox="0 0 420 300" aria-hidden="true">
          <defs>
            <linearGradient id="nas-top" x1="0" x2="1" y1="0" y2="1">
              <stop stop-color="#eff6ff" />
              <stop offset="1" stop-color="#bfdbfe" />
            </linearGradient>
            <linearGradient id="nas-left" x1="0" x2="1" y1="0" y2=".9">
              <stop stop-color="#173459" />
              <stop offset="1" stop-color="#0f233e" />
            </linearGradient>
            <linearGradient id="nas-right" x1="0" x2="1" y1="0" y2="1">
              <stop stop-color="#1e497c" />
              <stop offset="1" stop-color="#133158" />
            </linearGradient>
          </defs>
          <g transform="translate(0 10)">
            <path d="m49 218 167-56 162 54-170 64Z" fill="#040d1a" opacity=".4" />
            <path d="m49 205 167-56 162 54-170 64Z" fill="none" stroke="#60a5fa" stroke-opacity=".36" stroke-width="1.3" />
            <path d="M101 130 217 92l104 34-116 41Z" fill="url(#nas-top)" />
            <path d="M101 130 205 167v79L101 209Z" fill="url(#nas-left)" />
            <path d="M205 167 321 126v79l-116 41Z" fill="url(#nas-right)" />
            <g transform="matrix(1 .35 0 1 111 144)">
              <rect v-for="i in 4" :key="i" :x="(i - 1) * 19" width="15" height="56" rx="4" fill="#0b1b30" stroke="#60a5fa" stroke-opacity=".3" />
              <path v-for="i in 4" :key="i" :d="'M' + ((i - 1) * 19 + 7) + ' 10v28'" stroke="#234d7e" stroke-width="3.5" stroke-linecap="round" />
              <circle v-for="i in 4" :key="i" :cx="(i - 1) * 19 + 7" cy="47" r="2.2" fill="#30d158" />
              <circle cx="79" cy="8" r="4" fill="#38bdf8" />
            </g>
            <path d="M62 104C16 52 84 19 126 48s10 75-22 48c-26-23 58-31 92-48" fill="none" stroke="#7dd3fc" stroke-opacity=".75" stroke-width="2" stroke-dasharray="5 7" stroke-linecap="round" />
            <path d="m170 39 122-51-29 102-39-35-24 16 4-25Z" fill="#0a84ff" />
            <path d="m200 70 4-25 69-42-49 51Z" fill="#e0f2fe" />
            <path d="m170 39 122-51-88 57Z" fill="#38bdf8" />
          </g>
        </svg>
        <div class="cover-copy">
          <h2>私有频道与收藏夹自动归档</h2>
          <p>{{ platformCopy.desc }}</p>
          <div class="cover-tags">
            <span class="cover-tag">本地原生运行</span>
            <span class="cover-tag">#标签 智能分类</span>
            <span class="cover-tag">{{ platformCopy.nfoTag }}</span>
            <span v-if="editionTag" class="cover-tag">{{ editionTag }}</span>
          </div>
        </div>
      </div>
      <form class="login-form stack" @submit.prevent="submit">
        <div class="mobile-brand brand">
          <img :src="appUrl('plane.svg')" alt="">Telegram 视频下载器
        </div>
        <div>
          <span class="eyebrow">{{ platformCopy.eyebrow }}</span>
          <h1>{{ setup ? '设置管理员密码' : '管理员登录' }}</h1>
          <p class="muted">{{ setup ? '首次使用，请为管理台设置密码。' : '登录后管理订阅源、下载队列与媒体归档。' }}</p>
        </div>
        <div v-if="!transportSecure" class="notice warn stack tight">
          <div class="row gap-8 notice-lead">
            <ShieldAlert />
            <span>{{ platformCopy.httpHint }}</span>
          </div>
          <label class="check">
            <input v-model="confirmInsecureHTTP" type="checkbox">
            <span>我处于可信局域网，已知晓明文传输风险并确认继续登录</span>
          </label>
        </div>
        <div v-if="blocked" class="notice warn">
          {{ platformCopy.blockedHint }}<code>tg-fnos-dl reset-password</code> 设置密码。
        </div>
        <template v-else>
          <label>管理员密码
            <span class="secret">
              <LockKeyhole />
              <input v-model="password" :type="visible ? 'text' : 'password'" :autocomplete="setup ? 'new-password' : 'current-password'" placeholder="请输入密码" required autofocus>
              <button type="button" class="icon" :aria-label="visible ? '隐藏密码' : '显示密码'" @click="visible = !visible">
                <EyeOff v-if="visible" /><Eye v-else />
              </button>
            </span>
          </label>
          <label v-if="setup">确认密码
            <span class="secret">
              <LockKeyhole />
              <input v-model="confirmation" :type="visible ? 'text' : 'password'" autocomplete="new-password" placeholder="请再次输入密码" required>
            </span>
          </label>
          <p v-if="error" role="alert" class="notice error">{{ error }}</p>
          <button class="primary big" :disabled="busy || seconds > 0 || insecureBlocked">
            {{ seconds ? seconds + ' 秒后重试' : busy ? '正在验证…' : setup ? '创建并登录' : '登录管理台' }}
            <ArrowRight />
          </button>
          <small>连续输错 5 次将自动保护锁定 5 分钟。</small>
        </template>
      </form>
    </section>
  </main>
</template>

<style scoped>
.notice-lead {
  align-items: flex-start;
  color: var(--amber);
}
.notice-lead > svg {
  margin-top: 2px;
}
</style>
