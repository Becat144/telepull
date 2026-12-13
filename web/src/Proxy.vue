<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Activity, ArrowRight, Gauge, Globe, RefreshCw } from 'lucide-vue-next'
import { api, bytes, dashboard, post, refresh, run } from './api'
import type { ConnectionTest, SpeedTest } from './models'

const props = defineProps<{ wizard?: boolean }>()
const emit = defineEmits<{ next: [] }>()

type Mode = 'direct' | 'socks5' | 'http' | 'https'
const mode = ref<Mode>('direct')
const host = ref('')
const port = ref('')
const username = ref('')
const password = ref('')
const keepAuth = ref(false)
const trusted = ref(true)
const savedNotice = ref('')
const test = ref<ConnectionTest>()
const speedResult = ref<SpeedTest>()
const testing = ref(false)
const speeding = ref(false)
const busy = ref(false)
const dirty = ref(false)

function mbps(bps = 0) {
  return ((bps * 8) / 1_000_000).toFixed(1)
}

const hasSavedAuth = computed(() => Boolean(dashboard.value?.telegram.proxy_has_auth))
const savedSummary = computed(() => {
  const raw = dashboard.value?.telegram.proxy_url || ''
  if (!raw) return '直连（不使用代理）'
  try {
    const u = new URL(raw)
    const proto = u.protocol.replace(':', '').toUpperCase()
    const authTag = hasSavedAuth.value ? ' · 已配置认证' : ''
    return `${proto} · ${u.host}${authTag}`
  } catch {
    return raw
  }
})

function syncFromSaved(force = false) {
  if (dirty.value && !force) return
  const raw = dashboard.value?.telegram.proxy_url || ''
  username.value = ''
  password.value = ''
  keepAuth.value = Boolean(dashboard.value?.telegram.proxy_has_auth)
  if (!raw) {
    mode.value = 'direct'
    host.value = ''
    port.value = ''
    trusted.value = true
    return
  }
  try {
    const u = new URL(raw)
    const scheme = u.protocol.replace(':', '').toLowerCase()
    mode.value = scheme === 'socks5' || scheme === 'http' || scheme === 'https' ? scheme : 'socks5'
    host.value = u.hostname.replace(/^\[|\]$/g, '')
    port.value = u.port || ''
    trusted.value = true
  } catch {
    mode.value = 'socks5'
    host.value = ''
    port.value = ''
  }
}

watch(
  () => [dashboard.value?.telegram.proxy_url, dashboard.value?.telegram.proxy_has_auth],
  () => syncFromSaved(false),
  { immediate: true },
)

function markDirty() {
  dirty.value = true
  savedNotice.value = ''
  test.value = undefined
  speedResult.value = undefined
}

function buildPayload(): { proxy_url: string; keep_auth?: boolean } {
  if (mode.value === 'direct') return { proxy_url: '' }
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
  const url = `${mode.value}://${authPart}${formattedHost}:${p}`
  return keep ? { proxy_url: url, keep_auth: true } : { proxy_url: url }
}

async function save() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    const body = buildPayload()
    await api('telegram/proxy', 'PUT', body)
    dirty.value = false
    await refresh()
    syncFromSaved(true)
    savedNotice.value = '网络设置已保存'
    emit('next')
  }, props.wizard ? '网络设置已保存' : undefined)
  busy.value = false
}

async function diagnose() {
  if (busy.value || testing.value || speeding.value) return
  testing.value = true
  await run(async () => {
    const body = dirty.value ? buildPayload() : {}
    test.value = undefined
    test.value = await post<ConnectionTest>('telegram/proxy/test', body)
  })
  testing.value = false
}

async function runSpeed() {
  if (busy.value || testing.value || speeding.value) return
  speeding.value = true
  await run(async () => {
    const body = dirty.value ? buildPayload() : {}
    speedResult.value = undefined
    const res = await post<SpeedTest>('telegram/proxy/speed', body)
    speedResult.value = res
    test.value = {
      direct: res.direct,
      proxy_ok: res.proxy_ok,
      dc_ok: res.dc_ok,
      rpc_ok: Boolean(dashboard.value?.telegram.online && res.dc_ok && !dirty.value),
      rtt_ms: res.rtt_ms,
      error: res.error,
    }
  })
  speeding.value = false
}

async function reloadStatus() {
  if (busy.value) return
  busy.value = true
  await run(async () => {
    await refresh()
    dirty.value = false
    syncFromSaved(true)
    savedNotice.value = ''
  })
  busy.value = false
}
</script>
<template>
  <div class="stack">
    <div v-if="!wizard" class="page-head">
      <div>
        <span class="eyebrow">飞牛应用 · 出站网络</span>
        <h2>网络与代理</h2>
      </div>
      <button type="button" :disabled="busy" @click="reloadStatus"><RefreshCw />刷新状态</button>
    </div>
    <div v-if="savedNotice && !wizard" class="notice ok">{{ savedNotice }}</div>

    <div :class="wizard ? 'stack' : 'settings-grid'">
      <form :class="wizard ? 'stack' : 'panel stack'" @submit.prevent="save">
        <h2 v-if="!wizard" class="heading-with-icon"><Globe />出站连接</h2>
        <label>连接方式
          <select v-model="mode" @change="markDirty">
            <option value="direct">直连（不使用代理）</option>
            <option value="socks5">SOCKS5</option>
            <option value="http">HTTP</option>
            <option value="https">HTTPS</option>
          </select>
        </label>

        <fieldset v-if="mode !== 'direct'" class="proxy-group stack">
          <legend>上游代理</legend>
          <div class="grid2">
            <label>代理主机
              <input v-model.trim="host" placeholder="127.0.0.1 或局域网 IP" autocomplete="off" required @input="markDirty">
            </label>
            <label>端口
              <input v-model="port" type="number" min="1" max="65535" placeholder="7890" required @input="markDirty">
            </label>
          </div>
          <div class="grid2">
            <label>用户名
              <input v-model.trim="username" autocomplete="off" :placeholder="keepAuth && hasSavedAuth ? '已保存（留空保持不变）' : '可选'" @input="markDirty">
            </label>
            <label>代理密码
              <input v-model="password" type="password" autocomplete="off" :placeholder="keepAuth && hasSavedAuth ? '已保存（留空保持不变）' : '可选'" @input="markDirty">
            </label>
          </div>
          <small>留空表示不使用密码。</small>
          <label v-if="hasSavedAuth && !username" class="check">
            <input v-model="keepAuth" type="checkbox" @change="markDirty">
            保留已保存的代理认证凭据（取消勾选并留空将清除认证）
          </label>
          <label class="check">
            <input v-model="trusted" type="checkbox" @change="savedNotice = ''">
            我确认此代理位于本机或局域网
          </label>
          <small>
            {{ mode.toUpperCase() }} 上游代理将转发 Telegram MTProto 流量。请确认您信任此代理；与本机 Clash for fnos 同机部署可填 <code>127.0.0.1</code> 和 <code>7890</code>。
          </small>
        </fieldset>
        <small v-else>当前将直接连接 Telegram 官方数据中心，不使用上游代理。</small>

        <div class="row split">
          <div v-if="wizard" class="row">
            <button type="button" :disabled="busy || testing || speeding" @click="diagnose"><Activity />{{ testing ? '测试中…' : '测试连通性' }}</button>
            <button type="button" :disabled="busy || testing || speeding" @click="runSpeed"><Gauge />{{ speeding ? '测速中…' : '代理测速' }}</button>
          </div>
          <button class="primary" :disabled="busy || testing || speeding">
            {{ busy ? '正在保存…' : wizard ? '保存并下一步' : '保存网络设置' }}
            <ArrowRight v-if="wizard" />
          </button>
        </div>
      </form>

      <section :class="wizard ? 'inset stack' : 'panel stack'">
        <h2 class="heading-with-icon"><Gauge />连通性诊断与测速</h2>
        <small>以{{ dirty ? '当前表单' : '当前已保存' }}设置探测 Telegram 官方端点延迟并测试代理下行带宽。</small>
        <div class="diag-block">
          <small>诊断状态</small>
          <strong v-if="testing">正在测试连通性…</strong>
          <strong v-else-if="speeding">正在测速（最多 5 秒）…</strong>
          <strong v-else-if="!test && !speedResult">尚未测试</strong>
          <strong v-else-if="test?.dc_ok && !test.error" class="diag-ok">连接正常 · 延迟 {{ test.rtt_ms }} ms</strong>
          <strong v-else class="diag-err">连接异常</strong>
          <small class="mono">已保存：{{ savedSummary }}</small>
        </div>
        <div v-if="speedResult && speedResult.speed_bps > 0" class="speed-grid">
          <div class="speed-tile">
            <small>下行速率</small>
            <strong class="speed-num">{{ bytes(speedResult.speed_bps) }}/s</strong>
            <small>{{ mbps(speedResult.speed_bps) }} Mbps</small>
          </div>
          <div class="speed-tile">
            <small>Telegram 延迟</small>
            <strong class="speed-num">{{ speedResult.rtt_ms }} ms</strong>
            <small>已测 {{ bytes(speedResult.bytes) }} · {{ (speedResult.duration_ms / 1000).toFixed(1) }} 秒</small>
          </div>
        </div>
        <div v-if="test" class="stack tight">
          <div class="row" style="gap:8px">
            <span class="pill" :class="test.direct || test.proxy_ok ? 'completed' : 'failed'">
              {{ test.direct ? '直连出口' : test.proxy_ok ? '代理握手正常' : '代理未连通' }}
            </span>
            <span class="pill" :class="test.dc_ok ? 'completed' : 'failed'">
              Telegram {{ test.dc_ok ? test.rtt_ms + ' ms' : '未连通' }}
            </span>
            <span class="pill" :class="test.rpc_ok ? 'completed' : ''">
              会话 {{ test.rpc_ok ? '在线' : dashboard?.telegram.online ? '待验证' : '登录后检测' }}
            </span>
          </div>
          <p v-if="test.error" class="danger">{{ test.error }}</p>
        </div>
        <div v-if="!wizard" class="row">
          <button type="button" :disabled="busy || testing || speeding" @click="diagnose"><Activity />{{ testing ? '测试中…' : '测试连通性' }}</button>
          <button type="button" :disabled="busy || testing || speeding" @click="runSpeed"><Gauge />{{ speeding ? '测速中…' : '代理测速' }}</button>
        </div>
      </section>
    </div>
  </div>
</template>
