<script setup lang="ts">
import { Gauge, X } from 'lucide-vue-next'
import { bytes } from './api'
import type { SpeedTest } from './models'
import { mbps } from './proxyApi'

defineProps<{ result: SpeedTest; title: string }>()
defineEmits<{ close: [] }>()
</script>
<template>
  <div class="proxy-result" role="status">
    <div class="row wrap">
      <strong class="heading-with-icon"><Gauge />{{ title }}</strong>
      <strong v-if="result.speed_bps > 0">{{ bytes(result.speed_bps) }}/s · {{ mbps(result.speed_bps) }} Mbps</strong>
      <span :class="result.dc_ok ? 'good' : 'danger'">Telegram {{ result.dc_ok ? result.rtt_ms + ' ms' : '未连通' }}</span>
      <span :class="{ danger: !result.direct && !result.proxy_ok }">
        {{ result.direct ? '直连' : result.proxy_ok ? '代理握手正常' : '代理未连通' }}
      </span>
    </div>
    <button type="button" class="icon" aria-label="收起测速结果" @click="$emit('close')"><X /></button>
    <small v-if="result.bytes || result.endpoint">
      <template v-if="result.bytes">已测 {{ bytes(result.bytes) }} · {{ (result.duration_ms / 1000).toFixed(1) }} 秒 </template>
      <span class="mono">{{ result.endpoint }}</span>
    </small>
    <span v-if="result.error" class="danger">{{ result.error }}</span>
  </div>
</template>
