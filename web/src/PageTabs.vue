<script setup lang="ts">
import type { Component } from 'vue'
import { useRoute } from 'vue-router'

export interface PageTabItem {
  to: string
  label: string
  icon?: Component
  count?: number
  dot?: 'online' | 'warn'
  exact?: boolean
}

defineProps<{
  items: PageTabItem[]
  ariaLabel?: string
}>()

const route = useRoute()

function isActive(item: PageTabItem) {
  if (item.exact === false) {
    return route.path === item.to || route.path.startsWith(item.to + '/')
  }
  return route.path === item.to
}
</script>
<template>
  <nav class="tabs page-tabs" :aria-label="ariaLabel || '页面分段'">
    <RouterLink
      v-for="item in items"
      :key="item.to"
      :to="item.to"
      :class="{ chosen: isActive(item) }"
      :aria-current="isActive(item) ? 'page' : undefined"
    >
      <component :is="item.icon" v-if="item.icon" />
      <span>{{ item.label }}</span>
      <span v-if="item.count !== undefined && item.count > 0" class="tab-count">{{ item.count }}</span>
      <i v-if="item.dot" class="tab-dot" :class="item.dot" aria-hidden="true" />
    </RouterLink>
  </nav>
</template>
