<script setup lang="ts">
import { ref, watch } from 'vue'
import { confirmation, answer } from './confirm'
const dialog = ref<HTMLDialogElement>()
watch(confirmation, message => {
  if (message) dialog.value?.showModal()
  else dialog.value?.close()
})
</script>
<template>
  <dialog ref="dialog" class="two-factor" aria-labelledby="confirm-title" aria-describedby="confirm-message" @cancel.prevent="answer(false)">
    <div class="stack">
      <h2 id="confirm-title">确认操作</h2>
      <p id="confirm-message">{{ confirmation }}</p>
      <div class="row end">
        <button autofocus @click="answer(false)">返回</button>
        <button class="primary" @click="answer(true)">确认</button>
      </div>
    </div>
  </dialog>
</template>
