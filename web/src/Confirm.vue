<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { confirmation, answer } from './confirm'
import { ShieldAlert } from 'lucide-vue-next'

const dialog = ref<HTMLDialogElement>()
const cancelButton = ref<HTMLButtonElement>()
const displayMessage = ref('')
const isClosing = ref(false)
let closeTimer = 0

const isDestructive = computed(() =>
  /(删除|移除|清空|吊销|退出|中断|取消)/.test(displayMessage.value),
)

watch(confirmation, async message => {
  window.clearTimeout(closeTimer)
  if (message) {
    displayMessage.value = message
    isClosing.value = false
    if (!dialog.value?.open) {
      dialog.value?.showModal()
      await nextTick()
      // 默认聚焦「取消」，防止误触回车直接执行破坏性操作
      cancelButton.value?.focus()
    }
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
    <div class="confirm-body stack">
      <h2 id="confirm-title" class="heading-with-icon">
        <ShieldAlert v-if="isDestructive" class="danger-icon" />确认操作
      </h2>
      <p id="confirm-message" class="confirm-message">
        {{ displayMessage }}
      </p>
      <div class="modal-footer">
        <button ref="cancelButton" type="button" @click="answer(false)">取消</button>
        <button
          type="button"
          :class="isDestructive ? 'btn-danger' : 'primary'"
          @click="answer(true)"
        >
          确认
        </button>
      </div>
    </div>
  </dialog>
</template>

<style scoped>
.confirm-body { gap: 14px }
.confirm-message {
  color: var(--fg-2);
  font-size: 13.5px;
  line-height: 1.58;
  white-space: pre-line;
}
.danger-icon { color: var(--red) }
</style>
