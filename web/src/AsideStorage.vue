<script setup lang="ts">
import { computed, onMounted, onUnmounted } from 'vue'
import { Cloud, HardDrive, Network } from 'lucide-vue-next'
import { useRoute } from 'vue-router'
import { bytes, percent, primaryNasVolume, repeat } from './api'
import { allStorage, clearQuotas, loadQuotas, quotaError, quotaPercentText, quotas } from './storage'

defineEmits<{ navigate: [] }>()
const route = useRoute()
onMounted(() => { void loadQuotas() })
onUnmounted(clearQuotas)
repeat(() => {
  if (!document.hidden && route.path !== '/storage') void loadQuotas()
}, 60000)

const spaces = computed(() => {
  const primary = primaryNasVolume.value?.path
  const volumes = [...allStorage.value].sort((a, b) =>
    Number(!!a.cloud) - Number(!!b.cloud) || Number(b.path === primary) - Number(a.path === primary))
  const mounts = volumes.map(v => {
    const name = v.path.split('/').filter(Boolean).pop() || v.path
    const label = v.cloud ? name.replace(/^\d+-\d+-/, '') : v.path === primary ? 'NAS 存储' : 'NAS · ' + name
    const used = Math.max(0, v.total - v.free)
    const failed = v.state === 'error'
    return {
      key: 'volume-' + v.path, label, title: v.path, icon: v.cloud ? Network : HardDrive,
      used, total: failed || v.state === 'unknown' ? 0 : v.total,
      unlimited: false, status: failed ? '读取失败' : '容量未知', warning: failed || v.warning,
    }
  })
  const accounts = quotas.value.map(q => {
    const failed = quotaError.value || q.failed
    return {
      key: 'drive-' + q.id, label: q.email || q.id, title: 'Google Drive · ' + (q.email || q.id), icon: Cloud,
      used: q.used, total: failed ? 0 : q.total || 0,
      unlimited: !failed && !q.total, status: failed ? '读取失败' : '未设上限', warning: failed,
    }
  })
  return [...mounts, ...accounts].map(v => ({
    ...v, pct: percent(v.used, v.total), warning: v.warning || (v.total > 0 && v.used >= v.total * 0.9),
  }))
})
</script>

<template>
  <section v-if="spaces.length" class="aside-storage" aria-label="存储空间">
    <RouterLink v-for="v in spaces" :key="v.key" class="aside-disk" :title="v.title"
      to="/storage?tab=overview" @click="$emit('navigate')">
      <div class="aside-disk-top">
        <span class="aside-disk-title"><component :is="v.icon" /><span class="clip">{{ v.label }}</span></span>
        <span class="aside-disk-pct" :class="{ danger: v.warning }">
          {{ v.total ? quotaPercentText(v.used, v.total) : v.status }}
        </span>
      </div>
      <template v-if="v.total">
        <div class="aside-bar" role="progressbar" :aria-label="v.label + '使用率'" :aria-valuenow="v.pct" aria-valuemin="0" aria-valuemax="100">
          <i :class="{ low: v.warning }" :style="{ width: v.pct + '%', minWidth: v.used ? '3px' : 0 }" />
        </div>
        <small>已用 {{ bytes(v.used) }} / {{ bytes(v.total) }}</small>
      </template>
      <small v-else-if="v.unlimited">已用 {{ bytes(v.used) }}</small>
    </RouterLink>
  </section>
</template>
