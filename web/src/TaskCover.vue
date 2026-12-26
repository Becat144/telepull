<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { profileBase, profileId } from './api'

const props = withDefaults(
  defineProps<{
    account?: string
    taskId: number
    status: string
    finalPath?: string
    isDirect?: boolean
    durationSec?: number
    version?: number
    title?: string
    tile?: boolean
  }>(),
  { tile: false },
)

const loadFailed = ref(false)
const loaded = ref(false)

// 下载完成后切换地址，避免浏览器沿用下载中缓存的小尺寸消息预览。
const coverSrc = computed(() => {
  const base = profileBase(props.account || profileId) + `api/tasks/${props.taskId}/cover`
  const local = props.status === 'completed' && !props.isDirect && props.finalPath
  return `${base}?v=${props.version || 0}&preview=${local ? 'video' : 'message'}`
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
  coverSrc,
  () => {
    loadFailed.value = false
    loaded.value = false
  },
)
</script>

<template>
  <div
    class="task-cover"
    :class="{ ready: loaded && !loadFailed, tile }"
    :title="title || '视频封面'"
  >
    <div v-if="!loaded" class="task-cover-fallback">
      <span v-if="loadFailed" class="no-cover-label">无图片</span>
    </div>
    <img
      v-if="!loadFailed"
      :key="coverSrc"
      class="task-cover-photo"
      :class="{ visible: loaded }"
      :src="coverSrc"
      :alt="title ? `${title} 封面` : '视频封面'"
      loading="lazy"
      decoding="async"
      @load="loaded = true"
      @error="loadFailed = true"
    >
    <span v-if="durationLabel" class="task-cover-dur">{{ durationLabel }}</span>
  </div>
</template>

<style scoped>
.task-cover {
  position: relative;
  width: 84px;
  aspect-ratio: 16 / 9;
  height: auto;
  flex: none;
  border-radius: 8px;
  overflow: hidden;
  background: var(--soft);
  border: 1px solid var(--edge);
  display: block;
}

.task-cover.tile {
  width: 100%;
  border-radius: 11px;
}

.task-cover-fallback {
  position: absolute;
  inset: 0;
  display: grid;
  place-items: center;
  color: var(--muted);
}

.task-cover-photo {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
  opacity: 0;
  transition: opacity 0.2s ease, transform 0.28s ease;
}

.task-cover-photo.visible {
  opacity: 1;
}

.task-cover-dur {
  position: absolute;
  right: 5px;
  bottom: 5px;
  padding: 1px 5px;
  border-radius: 4px;
  background: rgba(8, 17, 31, 0.76);
  color: #ffffff;
  font-family: "Segoe UI Variable", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
  font-weight: 500;
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  line-height: 1.45;
  pointer-events: none;
  z-index: 2;
}

.task-cover.tile .task-cover-dur {
  right: 7px;
  bottom: 7px;
  font-size: 12px;
}
</style>
