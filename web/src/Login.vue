<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowRight, Eye, EyeOff, LockKeyhole, ShieldAlert } from 'lucide-vue-next'
import { appUrl, auth, errorText, openSession, post, repeat, RequestError, transportSecure } from './api'

const setup = computed(() => auth.value?.setup_required && auth.value.setup_allowed)
const blocked = computed(() => auth.value?.setup_required && !auth.value.setup_allowed)
const password = ref('')
const confirmation = ref('')
const visible = ref(false)
const busy = ref(false)
const error = ref('')
const seconds = ref(0)
repeat(() => { if (seconds.value > 0) seconds.value-- },1000)
async function submit() {
  if (busy.value || seconds.value || blocked.value) return
  busy.value = true
  error.value = ''
  try {
    if (setup.value) {
      if (confirmation.value !== password.value) throw new Error('两次输入的密码不一致')
      await post('auth/setup', { password:password.value })
      if (auth.value) auth.value.setup_required = false
    }
    await post('auth/login', { password:password.value })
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
        <div class="brand"><img :src="appUrl('plane.svg')" alt="">Telegram 视频下载器</div>
        <svg class="illustration" viewBox="0 0 420 330" aria-hidden="true">
          <defs>
            <linearGradient id="box" x1="0" x2="1" y1="0" y2=".7"><stop stop-color="#fff"/><stop offset="1" stop-color="#bad5ff"/></linearGradient>
            <linearGradient id="edge" x1="0" x2="1" y1="0" y2="1"><stop stop-color="#bcdcff"/><stop offset="1" stop-color="#6b9efa"/></linearGradient>
          </defs>
          <g transform="translate(0 22)">
            <path d="m49 223 167-58 162 55-170 67Z" fill="#2056bb" opacity=".12"/>
            <path d="m49 209 167-58 162 55-170 67Z" fill="none" stroke="#fff" stroke-width="1.4"/>
            <path d="M101 134 217 96l104 34-116 41Z" fill="white"/>
            <path d="M101 134 205 171v81L101 215Z" fill="url(#box)"/>
            <path d="M205 171 321 130v81l-116 41Z" fill="url(#edge)"/>
            <g transform="matrix(1 .35 0 1 111 148)">
              <rect v-for="i in 4" :key="i" :x="(i-1)*19" width="15" height="58" rx="4" fill="#366ac0"/>
              <path v-for="i in 4" :key="i" :d="'M'+((i-1)*19+7)+' 10v30'" stroke="#214a99" stroke-width="4" stroke-linecap="round"/>
              <circle v-for="i in 4" :key="i" :cx="(i-1)*19+7" cy="49" r="2" fill="#81ffd6"/>
              <circle cx="79" cy="8" r="4" fill="#3d88ff"/>
            </g>
            <path d="M60 105C12 50 84 17 127 47s9 79-23 50c-27-25 60-33 93-49" fill="none" stroke="#4588ed" stroke-width="2" stroke-dasharray="5 7" stroke-linecap="round"/>
            <path d="m170 39 122-53-29 104-39-36-24 16 4-25Z" fill="#2877f1"/>
            <path d="m200 70 4-25 69-43-49 52Z" fill="#8ac5ff"/>
            <path d="m170 39 122-53-88 59Z" fill="#50aaff"/>
          </g>
        </svg>
        <strong>飞牛 NAS · 媒体归档</strong>
      </div>
      <form class="login-form stack" @submit.prevent="submit">
        <div class="mobile-brand brand"><img :src="appUrl('plane.svg')" alt="">Telegram 视频下载器</div>
        <div><h1>{{ setup ? '设置管理员密码' : '管理员登录' }}</h1>
          <p class="muted">{{ setup ? '首次使用，请为管理台设置密码。' : '登录后管理订阅、下载和归档。' }}</p>
        </div>
        <div v-if="!transportSecure" class="notice warn"><ShieldAlert/>当前使用 HTTP，密码和验证码会以明文传输。建议通过 HTTPS 访问。</div>
        <div v-if="blocked" class="notice warn">管理员尚未初始化。请通过飞牛安装向导重新安装，或在 NAS 上运行 tg-fnos-dl reset-password 设置密码。</div>
        <template v-else>
          <label>管理员密码
            <span class="secret"><LockKeyhole/><input v-model="password" :type="visible ? 'text' : 'password'" :autocomplete="setup ? 'new-password' : 'current-password'" placeholder="请输入密码" required autofocus>
              <button type="button" class="icon" :aria-label="visible ? '隐藏密码' : '显示密码'" @click="visible=!visible"><EyeOff v-if="visible"/><Eye v-else/></button>
            </span>
          </label>
          <label v-if="setup">确认密码<input v-model="confirmation" type="password" autocomplete="new-password" required></label>
          <p v-if="error" role="alert" class="danger">{{ error }}</p>
          <button class="primary big" :disabled="busy || seconds>0">{{ seconds ? seconds + ' 秒后重试' : busy ? '正在验证…' : setup ? '创建并登录' : '登录管理台' }}<ArrowRight/></button>
          <small>连续输错 5 次将锁定 5 分钟。</small>
        </template>
      </form>
    </section>
  </main>
</template>
