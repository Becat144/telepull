<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Film } from 'lucide-vue-next'
import { profileBase, profileId } from './api'

const props = defineProps<{
  account?: string
  taskId: number
  status: string
  finalPath?: string
  isDirect?: boolean
  durationSec?: number
  version?: number
  title?: string
}>()

const loadFailed = ref(false)
const loaded = ref(false)

// 仅对已落盘的本地任务尝试加载服务端封面，避免活跃或云端任务产生无效请求。
const canLoadCover = computed(() =>
  props.status === 'completed' && !props.isDirect && Boolean(props.finalPath),
)

const coverSrc = computed(() => {
  const base = profileBase(props.account || profileId) + `api/tasks/${props.taskId}/cover`
  return props.version ? `${base}?v=${props.version}` : base
})

const durationLabel = computed(() => {
  const sec = Math.floor(props.durationSec || 0)
  if (sec <= 0) return ''
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = sec % 60
  const pad = (n: number) => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`
})

watch(
  [() => props.account, () => props.taskId, () => props.finalPath, () => props.version, () => props.status],
  () => {
    loadFailed.value = false
    loaded.value = false
  },
)
</script>

<template>
  <div class="task-cover" :class="{ ready: loaded && !loadFailed }" :title="title || '视频封面'">
    <div v-if="!canLoadCover || loadFailed || !loaded" class="task-cover-fallback" aria-hidden="true">
      <Film />
    </div>
    <img
      v-if="canLoadCover && !loadFailed"
      :src="coverSrc"
      :alt="title ? `${title} 封面` : '视频封面'"
      loading="lazy"
      decoding="async"
      @load="loaded = true"
      @error="loadFailed = true"
    >
    <span v-if="loaded && !loadFailed && durationLabel" class="task-cover-dur">{{ durationLabel }}</span>
  </div>
</template>

<style scoped>
.task-cover {
  position: relative;
  width: 56px;
  height: 42px;
  flex: none;
  margin-top: 1px;
  border-radius: 7px;
  overflow: hidden;
  background: var(--soft);
  border: 0.5px solid var(--edge);
  display: grid;
  place-items: center;
}

.task-cover-fallback {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  color: var(--muted);
}

.task-cover-fallback svg {
  width: 16px;
  height: 16px;
  opacity: 0.72;
}

.task-cover img {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}

.task-cover-dur {
  position: absolute;
  right: 3px;
  bottom: 3px;
  padding: 0 4px;
  border-radius: 4px;
  background: rgba(0, 0, 0, 0.7);
  color: #ffffff;
  font-family: var(--mono);
  font-size: 9.5px;
  font-variant-numeric: tabular-nums;
  line-height: 1.4;
  pointer-events: none;
}

@media (max-width: 580px) {
  .task-cover {
    width: 48px;
    height: 36px;
  }
}
</style>
