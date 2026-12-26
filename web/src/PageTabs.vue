<script setup lang="ts">
import { vTabMotion } from './tabMotion'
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
  <nav v-tab-motion="route.path" class="tabs page-tabs" :aria-label="ariaLabel || '页面分段'">
    <RouterLink
      v-for="item in items"
      :key="item.to"
      :to="item.to"
      :class="{ chosen: isActive(item) }"
      :aria-current="isActive(item) ? 'page' : undefined"
    >
      <component :is="item.icon" v-if="item.icon" />
      <span>{{ item.label }}</span>
      <i v-if="isActive(item)" class="tab-line" aria-hidden="true" />
      <span v-if="item.count !== undefined && item.count > 0" class="tab-count">{{ item.count }}</span>
      <i v-if="item.dot" class="tab-dot" :class="item.dot" aria-hidden="true" />
    </RouterLink>
  </nav>
</template>
