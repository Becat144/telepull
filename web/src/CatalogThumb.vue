<script setup lang="ts">
import { onMounted, onUnmounted, ref, watch } from 'vue'
import { appUrl } from './api'

const props = defineProps<{
  itemId: number
  alt?: string
}>()

const emit = defineEmits<{
  error: []
}>()

const src = ref('')
const tier = ref<'hd' | 'inline' | 'stripped' | ''>('')
let timer: number | undefined
let retries = 0
let destroyed = false
let controller: AbortController | undefined

function revokeCurrent() {
  if (src.value) {
    URL.revokeObjectURL(src.value)
    src.value = ''
  }
}

async function loadThumb() {
  if (destroyed || !props.itemId) return
  if (controller) controller.abort()
  controller = new AbortController()
  const url = appUrl(`api/catalog/items/${props.itemId}/cover`) + (retries > 0 ? `?r=${retries}` : '')
  try {
    const resp = await fetch(url, {
      credentials: 'same-origin',
      signal: controller.signal,
    })
    if (resp.status === 204 || !resp.ok) {
      if (!src.value) emit('error')
      return
    }
    const nextTier = (resp.headers.get('X-Thumb-Tier') || '') as 'hd' | 'inline' | 'stripped' | ''
    const blob = await resp.blob()
    if (destroyed || blob.size === 0) {
      if (!src.value) emit('error')
      return
    }
    const nextUrl = URL.createObjectURL(blob)
    revokeCurrent()
    src.value = nextUrl
    tier.value = nextTier

    if (nextTier === 'stripped' && retries < 2) {
      retries += 1
      const delay = retries === 1 ? 1400 : 2800
      timer = window.setTimeout(() => {
        void loadThumb()
      }, delay)
    }
  } catch (err) {
    if ((err as Error)?.name === 'AbortError') return
    if (!src.value) emit('error')
  }
}

watch(() => props.itemId, () => {
  if (timer) clearTimeout(timer)
  retries = 0
  tier.value = ''
  revokeCurrent()
  void loadThumb()
})

onMounted(() => {
  void loadThumb()
})

onUnmounted(() => {
  destroyed = true
  if (timer) clearTimeout(timer)
  if (controller) controller.abort()
  revokeCurrent()
})
</script>

<template>
  <img
    v-if="src"
    class="catalog-art"
    :class="{ 'is-stripped': tier === 'stripped' }"
    :src="src"
    :alt="alt || ''"
    decoding="async"
  >
</template>

<style scoped>
.catalog-art {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: cover;
  transition: filter 0.3s ease, transform 0.3s ease;
}
.catalog-art.is-stripped {
  filter: blur(6px);
  transform: scale(1.08);
}
</style>
