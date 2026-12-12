<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { X } from 'lucide-vue-next'
import { toast } from './api'
defineProps<{ title:string }>()
defineEmits<{ close:[] }>()
const dialog = ref<HTMLDialogElement>()
onMounted(() => dialog.value?.showModal())
</script>
<template>
  <dialog ref="dialog" class="drawer" :aria-label="title" @cancel.prevent="$emit('close')">
    <header class="row split"><h2>{{ title }}</h2><button class="icon" aria-label="关闭" @click="$emit('close')"><X/></button></header>
    <div class="drawer-body stack"><slot /></div>
    <footer v-if="$slots.footer" class="row end"><slot name="footer" /></footer>
    <button v-if="toast" role="alert" class="toast" :class="{danger:toast.error}" @click="toast=undefined">{{ toast.text }}<X/></button>
  </dialog>
</template>
