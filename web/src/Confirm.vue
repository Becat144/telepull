<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { confirmation, answer } from './confirm'

const dialog = ref<HTMLDialogElement>()
const displayMessage = ref('')
const isClosing = ref(false)
let closeTimer = 0

const isDestructive = computed(() =>
  /(删除|移除|清空|吊销|退出|中断|取消)/.test(displayMessage.value),
)

watch(confirmation, message => {
  window.clearTimeout(closeTimer)
  if (message) {
    displayMessage.value = message
    isClosing.value = false
    if (!dialog.value?.open) dialog.value?.showModal()
  } else if (dialog.value?.open) {
    const reduced =
      typeof window !== 'undefined' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
    isClosing.value = true
    closeTimer = window.setTimeout(() => {
      if (!confirmation.value) {
        dialog.value?.close()
        isClosing.value = false
      }
    }, reduced ? 0 : 145)
  }
})

function onDialogClick(e: MouseEvent) {
  if (e.target !== dialog.value || !dialog.value) return
  const rect = dialog.value.getBoundingClientRect()
  if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
    answer(false)
  }
}

onBeforeUnmount(() => window.clearTimeout(closeTimer))
</script>
<template>
  <dialog
    ref="dialog"
    class="two-factor"
    :class="{ 'is-closing': isClosing }"
    aria-labelledby="confirm-title"
    aria-describedby="confirm-message"
    @cancel.prevent="answer(false)"
    @click="onDialogClick"
  >
    <div class="stack" style="gap:14px">
      <h2 id="confirm-title">确认操作</h2>
      <p id="confirm-message" style="color:var(--fg-2);font-size:13.5px;line-height:1.58;white-space:pre-line">
        {{ displayMessage }}
      </p>
      <div class="row end" style="margin-top:4px;gap:10px">
        <button type="button" autofocus @click="answer(false)">返回</button>
        <button
          type="button"
          :class="isDestructive ? 'btn-danger danger' : 'primary'"
          @click="answer(true)"
        >
          确认
        </button>
      </div>
    </div>
  </dialog>
</template>
