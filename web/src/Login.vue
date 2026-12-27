<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowRight, Eye, EyeOff, LockKeyhole, ShieldAlert } from 'lucide-vue-next'
import { appUrl, auth, errorText, openSession, post, repeat, RequestError, transportSecure } from './api'
import { isLoopbackHost, resetPasswordCommand } from './platform'
import { scene } from './scene'

const setup = computed(() => auth.value?.setup_required && auth.value.setup_allowed)
const blocked = computed(() => auth.value?.setup_required && !auth.value.setup_allowed)
const platform = computed(() => auth.value?.platform || 'linux')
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
    case 'docker':
      return {
        subtitle: 'Docker 容器版',
        eyebrow: 'Docker 部署 · 管理台认证',
        desc: '运行于 Docker 容器，自动监听下载、按标签智能分拣并生成影视刮削信息，挂载宿主机目录即可归档。',
        nfoTag: 'Emby / Jellyfin / Plex NFO',
        httpHint: '当前使用 HTTP，密码和验证码会以明文传输。建议通过 HTTPS 反向代理访问容器端口。',
        blockedHint: '管理员尚未初始化。请在宿主机上执行 ',
      }
    case 'windows':
      return {
        subtitle: 'Windows 桌面版',
        eyebrow: '桌面应用 · 管理台认证',
        desc: 'Windows 原生桌面应用，自动监听下载、按标签智能分拣并生成影视刮削信息，数据保存在本机。',
        nfoTag: '本地媒体库 NFO 刮削',
        httpHint: '当前使用 HTTP，密码和验证码会以明文传输。本机回环地址（127.0.0.1）访问即可，无需公网暴露。',
        blockedHint: '管理员尚未初始化。请运行 ',
      }
    case 'darwin':
      return {
        subtitle: 'macOS 桌面版',
        eyebrow: '桌面应用 · 管理台认证',
        desc: 'macOS 原生桌面应用，自动监听下载、按标签智能分拣并生成影视刮削信息，数据保存在本机。',
        nfoTag: '本地媒体库 NFO 刮削',
        httpHint: '当前使用 HTTP，密码和验证码会以明文传输。本机回环地址（127.0.0.1）访问即可，无需公网暴露。',
        blockedHint: '管理员尚未初始化。请运行 ',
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
const resetCommand = computed(() => resetPasswordCommand(platform.value))
// 本机回环（127.0.0.1 / localhost）或服务端已标记 loopback_local 时不强制勾选明文风险确认。
const loopbackLocal = computed(() => Boolean(auth.value?.loopback_local) || isLoopbackHost())
const editionTag = computed(() => (auth.value?.edition === 'lite' ? 'Lite 轻量版' : ''))
const password = ref('')
const confirmation = ref('')
// 非本机回环首次初始化时必须输入的一次性初始化令牌（来自容器日志 setup.token）
const setupToken = ref('')
const confirmInsecureHTTP = ref(false)
const visible = ref(false)
const busy = ref(false)
const error = ref('')
const seconds = ref(0)
const insecureBlocked = computed(() => !transportSecure.value && !loopbackLocal.value && !confirmInsecureHTTP.value)
repeat(() => { if (seconds.value > 0) seconds.value-- }, 1000)

async function submit() {
  if (busy.value || seconds.value || blocked.value || insecureBlocked.value) return
  busy.value = true
  error.value = ''
  try {
    if (setup.value) {
      if (confirmation.value !== password.value) throw new Error('两次输入的密码不一致')
      // 非回环首启需要携带一次性初始化令牌，防止未授权局域网/公网访客抢注管理员
      await post('auth/setup', {
        password: password.value,
        ...(auth.value?.setup_token_required ? { setup_token: setupToken.value.trim() } : {}),
      })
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
        <img class="cover-scenic" :src="scene(0, true)" alt="">
        <div class="brand login-cover-brand">
          <img :src="appUrl('plane.svg')" alt="">
          <div>
            TelePull
            <small>Telegram 视频下载器 · {{ platformCopy.subtitle }}</small>
          </div>
        </div>
        <div class="login-cover-art">
          <img :src="scene(1)" alt="" class="login-art-card main">
          <img :src="scene(3)" alt="" class="login-art-card sub-a">
          <img :src="scene(4)" alt="" class="login-art-card sub-b">
        </div>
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
          <img :src="appUrl('plane.svg')" alt="">TelePull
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
          <label v-if="!loopbackLocal" class="check">
            <input v-model="confirmInsecureHTTP" type="checkbox">
            <span>我处于可信局域网，已知晓明文传输风险并确认继续登录</span>
          </label>
        </div>
        <div v-if="blocked" class="notice warn">
          {{ platformCopy.blockedHint }}<code>{{ resetCommand }}</code> 设置密码。
        </div>
        <template v-else>
          <div v-if="setup && auth?.setup_token_required" class="notice warn stack tight">
            <div class="row gap-8 notice-lead">
              <ShieldAlert />
              <span>首次设置管理员密码，请输入容器日志中的一次性初始化令牌（执行 docker logs telepull 查看 setup.token，或在环境变量中预置 ADMIN_PASSWORD）。</span>
            </div>
          </div>
          <label v-if="setup && auth?.setup_token_required">初始化令牌
            <span class="secret">
              <LockKeyhole />
              <input v-model.trim="setupToken" type="text" autocomplete="one-time-code" placeholder="请输入 docker logs 中的一次性令牌" required>
            </span>
          </label>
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
.cover {
  overflow: hidden;
  background: linear-gradient(160deg, #142845 0%, #1a3b66 60%, #204b82 100%);
}
.cover-scenic {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: cover;
  opacity: 0.55;
  pointer-events: none;
}
.cover > .brand,
.cover > .cover-copy {
  position: relative;
  z-index: 2;
}
.login-cover-brand {
  font-size: 24px;
  letter-spacing: -0.03em;
  font-weight: 700;
}
.login-cover-brand img {
  width: 40px;
  height: 40px;
}
.login-cover-art {
  position: relative;
  z-index: 2;
  height: 190px;
  margin: 6px 0;
}
.login-art-card {
  position: absolute;
  aspect-ratio: 16 / 9;
  object-fit: cover;
  border-radius: 13px;
  border: 1.5px solid rgba(255, 255, 255, 0.35);
  box-shadow: 0 16px 36px rgba(4, 16, 36, 0.38);
}
.login-art-card.main {
  width: 74%;
  left: 4%;
  top: 8px;
  z-index: 2;
}
.login-art-card.sub-a {
  width: 46%;
  right: 2%;
  top: 62px;
  z-index: 3;
}
.login-art-card.sub-b {
  width: 42%;
  left: 12%;
  bottom: -4px;
  opacity: 0.92;
}
</style>
