<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Activity, ArrowRight, ChevronDown, Globe } from 'lucide-vue-next'
import { dashboard, refresh, run } from './api'
import type { ProxyStatus, SpeedTest } from './models'
import ProxySpeedResult from './ProxySpeedResult.vue'
import { runProxySpeedtest, setProxyMode } from './proxyApi'

const props = defineProps<{ status: ProxyStatus; wizard?: boolean; locked: boolean }>()
const emit = defineEmits<{ updated: [status: ProxyStatus]; next: []; busy: [value: boolean] }>()

type Scheme = 'socks5' | 'http' | 'https'
const scheme = ref<Scheme>('socks5')
const host = ref('')
const port = ref('')
const username = ref('')
const password = ref('')
const keepAuth = ref(false)
const trusted = ref(true)
const dirty = ref(false)
const busy = ref(false)
const testing = ref(false)
const savedNotice = ref('')
const speedResult = ref<SpeedTest>()

const hasSavedAuth = computed(() => Boolean(props.status.external_has_auth))
const isCurrentExternal = computed(() => props.status.mode === 'external')

const savedSummary = computed(() => {
  if (!props.status.external_url && !props.status.external_host) return '尚未保存外部代理'
  const raw = props.status.external_url
  if (raw) {
    try {
      const u = new URL(raw)
      const proto = u.protocol.replace(':', '').toUpperCase()
      return `${proto} · ${u.host}${hasSavedAuth.value ? ' · 已配置认证' : ''}`
    } catch {
      // 无法解析时仅展示已脱敏的主机。
    }
  }
  return `${props.status.external_host}${hasSavedAuth.value ? ' · 已配置认证' : ''}`
})

function syncFromStatus(force = false) {
  if (dirty.value && !force) return
  username.value = ''
  password.value = ''
  keepAuth.value = Boolean(props.status.external_has_auth)
  const raw = props.status.external_url || ''
  if (!raw) {
    if (props.status.external_host) {
      const idx = props.status.external_host.lastIndexOf(':')
      if (idx > 0 && !props.status.external_host.endsWith(']')) {
        host.value = props.status.external_host.slice(0, idx).replace(/^\[|\]$/g, '')
        port.value = props.status.external_host.slice(idx + 1)
      } else {
        host.value = props.status.external_host.replace(/^\[|\]$/g, '')
      }
    }
    return
  }
  try {
    const u = new URL(raw)
    const s = u.protocol.replace(':', '').toLowerCase()
    scheme.value = s === 'socks5' || s === 'http' || s === 'https' ? s : 'socks5'
    host.value = u.hostname.replace(/^\[|\]$/g, '')
    port.value = u.port || (s === 'http' ? '80' : s === 'https' ? '443' : '')
    trusted.value = true
  } catch {
    scheme.value = 'socks5'
  }
}

watch(
  () => [props.status.external_url, props.status.external_host, props.status.external_has_auth],
  () => syncFromStatus(false),
  { immediate: true },
)

function markDirty() {
  dirty.value = true
  savedNotice.value = ''
  speedResult.value = undefined
}

function buildPayload(): { proxy_url: string; keep_auth?: boolean } {
  const h = host.value.trim()
  const p = Number(String(port.value).trim())
  if (!h) throw new Error('请填写代理主机地址')
  if (!Number.isInteger(p) || p < 1 || p > 65535) throw new Error('端口必须为 1–65535 的整数')
  if (!trusted.value) throw new Error('请先确认此上游代理可信')
  const formattedHost = h.includes(':') && !h.startsWith('[') ? `[${h}]` : h
  const user = username.value.trim()
  const pass = password.value
  if (!user && pass) throw new Error('填写代理密码时需同时填写用户名')
  let authPart = ''
  let keep = false
  if (user) {
    authPart = encodeURIComponent(user) + (pass ? ':' + encodeURIComponent(pass) : '') + '@'
  } else if (keepAuth.value && hasSavedAuth.value) {
    keep = true
  }
  const url = `${scheme.value}://${authPart}${formattedHost}:${p}`
  return keep ? { proxy_url: url, keep_auth: true } : { proxy_url: url }
}

async function save() {
  if (props.locked || busy.value || testing.value) return
  busy.value = true
  emit('busy', true)
  savedNotice.value = ''
  await run(async () => {
    const payload = buildPayload()
    const next = await setProxyMode({
      mode: 'external',
      proxy_url: payload.proxy_url,
      keep_auth: payload.keep_auth,
      revision: props.status.revision,
    })
    dirty.value = false
    keepAuth.value = Boolean(next.external_has_auth)
    speedResult.value = undefined
    password.value = ''
    username.value = ''
    savedNotice.value = '外部代理设置已保存并启用'
    emit('updated', next)
    await refresh()
    emit('next')
  }, props.wizard ? '外部代理设置已保存' : undefined)
  busy.value = false
  emit('busy', false)
}

async function testConnection() {
  if (props.locked || busy.value || testing.value) return
  testing.value = true
  emit('busy', true)
  await run(async () => {
    const body = dirty.value || !isCurrentExternal.value
      ? { ...buildPayload(), check_session: Boolean(dashboard.value?.telegram.online && !dirty.value) }
      : { check_session: Boolean(dashboard.value?.telegram.online) }
    speedResult.value = undefined
    speedResult.value = await runProxySpeedtest(body)
  })
  testing.value = false
  emit('busy', false)
}
</script>
<template>
  <form class="stack proxy-external" @submit.prevent="save">
    <div class="row split">
      <h3 class="heading-with-icon"><Globe />外部代理</h3>
      <small v-if="dirty" class="warning">有未保存的修改</small>
      <small v-else-if="savedNotice" class="good" role="status">{{ savedNotice }}</small>
      <small v-else>{{ savedSummary }}</small>
    </div>
    <fieldset class="stack" aria-label="外部代理连接参数" :disabled="busy || testing">
      <div class="proxy-address">
        <label>代理协议
          <select v-model="scheme" @change="markDirty">
            <option value="socks5">SOCKS5</option>
            <option value="http">HTTP</option>
            <option value="https">HTTPS</option>
          </select>
        </label>
        <label>代理主机
          <input v-model.trim="host" placeholder="127.0.0.1 或局域网 IP" autocomplete="off" spellcheck="false" required @input="markDirty">
        </label>
        <label>端口
          <input v-model="port" type="number" min="1" max="65535" placeholder="7890" required @input="markDirty">
        </label>
      </div>
      <details class="disclosure-inline" :open="hasSavedAuth || Boolean(username || password)">
        <summary>
          <span>身份认证（可选，代理需要账号密码时填写）</span>
          <span class="summary-meta">
            <span>{{ hasSavedAuth ? '已配置认证' : (username ? '待保存认证' : '免认证') }}</span>
            <ChevronDown class="disclosure-chevron" />
          </span>
        </summary>
        <div class="stack">
          <div class="grid2">
            <label>用户名
              <input v-model.trim="username" autocomplete="off" spellcheck="false" :placeholder="keepAuth && hasSavedAuth ? '已保存（留空保持不变）' : '可选'" @input="markDirty">
            </label>
            <label>代理密码
              <input v-model="password" type="password" autocomplete="new-password" :placeholder="keepAuth && hasSavedAuth ? '已保存（留空保持不变）' : '可选'" @input="markDirty">
            </label>
          </div>
          <label v-if="hasSavedAuth && !username" class="check">
            <input v-model="keepAuth" type="checkbox" @change="markDirty">
            保留已保存的认证信息（取消勾选并留空可清除）
          </label>
        </div>
      </details>
      <label class="check">
        <input v-model="trusted" type="checkbox" @change="savedNotice = ''">
        我确认此上游代理可信（位于本机或局域网）
      </label>
      <small>将 Telegram 流量转发到已有代理。同机运行 Clash 时可填写 127.0.0.1 和实际监听端口。</small>
    </fieldset>
    <div class="row split">
      <button v-if="dirty || !isCurrentExternal" type="button" :disabled="locked" @click="testConnection">
        <Activity />{{ testing ? '测试中…' : '测试表单配置' }}
      </button>
      <small v-else>可使用上方「出口测速」测试当前代理。</small>
      <button class="primary" :disabled="locked">
        {{ busy ? '正在保存…' : wizard ? '保存并下一步' : isCurrentExternal ? '保存外部代理' : '启用外部代理' }}
        <ArrowRight v-if="wizard" />
      </button>
    </div>
    <ProxySpeedResult v-if="speedResult" :result="speedResult" title="外部代理表单" @close="speedResult = undefined" />
  </form>
</template>
