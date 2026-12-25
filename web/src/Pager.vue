<script setup lang="ts">
import { ChevronLeft, ChevronRight } from 'lucide-vue-next'
defineProps<{ page:number; pages:number; total:number }>()
defineEmits<{ change:[page:number] }>()
</script>
<template>
  <div class="pager">
    <span class="muted">共 {{ total }} 条</span>
    <button type="button" :disabled="page <= 1" aria-label="上一页" @click="$emit('change',page-1)"><ChevronLeft/></button>
    {{ page }} / {{ pages }}
    <button type="button" :disabled="page >= pages" aria-label="下一页" @click="$emit('change',page+1)"><ChevronRight/></button>
  </div>
</template>
