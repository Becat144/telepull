<script setup lang="ts">
import { computed } from 'vue'
import { CloudUpload, Globe, KeyRound } from 'lucide-vue-next'
import { dashboard, transportSecure } from './api'
import PageTabs, { type PageTabItem } from './PageTabs.vue'
import Account from './Account.vue'
import TelegramProfiles from './TelegramProfiles.vue'
import ProxyForm from './Proxy.vue'
import GoogleDrive from './GoogleDrive.vue'

type Tab = 'account' | 'proxy' | 'drive'
const props = withDefaults(defineProps<{ tab?: Tab }>(), { tab: 'account' })

const proxyWarn = computed(() => {
  const tg = dashboard.value?.telegram
  return tg?.proxy_mode === 'builtin' && tg?.proxy_state && tg.proxy_state !== 'running'
})

const tabs = computed<PageTabItem[]>(() => [
  {
    to: '/connect/account',
    label: 'Telegram 账号',
    icon: KeyRound,
    dot: dashboard.value?.telegram.online ? 'online' : 'warn',
  },
  {
    to: '/connect/proxy',
    label: '网络与代理',
    icon: Globe,
    dot: proxyWarn.value ? 'warn' : undefined,
  },
  {
    to: '/connect/drive',
    label: '网盘直传',
    icon: CloudUpload,
  },
])
</script>
<template>
  <div class="stack page-view">
    <div class="hub-bar">
      <PageTabs :items="tabs" aria-label="连接配置分段" />
    </div>

    <div v-if="!transportSecure && props.tab !== 'drive'" class="notice warn">
      当前使用 HTTP，代理凭据和 Telegram 验证码会明文传输，建议通过 HTTPS 访问。
    </div>

    <TelegramProfiles v-if="props.tab === 'account'" />
    <section v-if="props.tab === 'account'" class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><KeyRound />Telegram 账号与加速通道</h2>
      </div>
      <Account />
    </section>

    <ProxyForm v-else-if="props.tab === 'proxy'" />

    <GoogleDrive v-else />
  </div>
</template>
