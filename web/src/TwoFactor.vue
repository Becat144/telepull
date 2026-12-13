<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { LockKeyhole } from 'lucide-vue-next'
defineProps<{ remaining:number; busy:boolean }>()
const emit = defineEmits<{ cancel:[]; submit:[value:string] }>()
const dialog = ref<HTMLDialogElement>()
const password = ref('')
onMounted(() => dialog.value?.showModal())
</script>
<template>
  <dialog ref="dialog" class="two-factor" aria-labelledby="factor-heading" @cancel.prevent="emit('cancel')">
    <form class="stack" @submit.prevent="emit('submit',password)">
      <h2 id="factor-heading" class="heading-with-icon"><LockKeyhole />Telegram 两步验证</h2>
      <label>云密码<input v-model="password" type="password" autocomplete="off" required autofocus></label>
      <div class="row"><small>剩余 {{ remaining }} 秒</small><button class="push" type="button" @click="emit('cancel')">取消登录</button><button class="primary" :disabled="busy">验证</button></div>
    </form>
  </dialog>
</template>
