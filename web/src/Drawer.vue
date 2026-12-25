<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { X } from 'lucide-vue-next'
import { toast } from './api'

defineProps<{ title: string }>()
const emit = defineEmits<{ close: [] }>()

const dialog = ref<HTMLDialogElement>()
const isDragging = ref(false)

let currentX = 0
let velocity = 0
let rafId = 0
let closingTimer = 0
let reopenGuardTimer = 0
let openFrame = 0
let dragResetTimer = 0
let isClosing = false
let wasDragged = false

type DragState = 'idle' | 'pending' | 'dragging'
let dragState: DragState = 'idle'
let activePointerId = -1
let startX = 0
let startY = 0
let grabOffsetX = 0
let samples: { x: number; t: number }[] = []

const prefersReducedMotion = () =>
  typeof window !== 'undefined' && window.matchMedia('(prefers-reduced-motion: reduce)').matches

// Apple WWDC 2018 Designing Fluid Interfaces — Momentum projection
function project(initialVelocity: number, decelerationRate = 0.997) {
  return ((initialVelocity / 1000) * decelerationRate) / (1 - decelerationRate)
}

// Apple Rubber-banding resistance at boundary
function rubberband(overshoot: number, dimension: number, constant = 0.55) {
  return (overshoot * dimension * constant) / (dimension + constant * Math.abs(overshoot))
}

function panelWidth() {
  return dialog.value?.offsetWidth || 520
}

function applyVisual(x: number) {
  const el = dialog.value
  if (!el) return
  const w = Math.max(1, panelWidth())
  const progress = Math.max(0, Math.min(1, 1 - Math.max(0, x) / w))
  el.style.transform = Math.abs(x) < 0.1 ? '' : `translate3d(${x.toFixed(2)}px, 0, 0)`
  el.style.setProperty('--scrim-opacity', progress.toFixed(3))
}

function stopSpring() {
  if (rafId) {
    cancelAnimationFrame(rafId)
    rafId = 0
  }
}

function animateSpringTo(
  target: number,
  initialVelocity = velocity,
  dampingRatio = 1.0,
  response = 0.32,
  onDone?: () => void,
) {
  stopSpring()
  const el = dialog.value
  if (!el) {
    onDone?.()
    return
  }

  if (prefersReducedMotion()) {
    currentX = 0
    velocity = 0
    el.style.transform = ''
    if (target > 0) {
      el.style.transition = 'opacity 150ms ease'
      el.style.opacity = '0'
      el.style.setProperty('--scrim-opacity', '0')
      window.clearTimeout(closingTimer)
      closingTimer = window.setTimeout(() => {
        if (dialog.value) {
          dialog.value.style.transition = ''
          dialog.value.style.opacity = ''
        }
        onDone?.()
      }, 150)
    } else {
      el.style.opacity = '1'
      el.style.setProperty('--scrim-opacity', '1')
      onDone?.()
    }
    return
  }

  velocity = initialVelocity
  const omega = (2 * Math.PI) / response
  const damping = 2 * dampingRatio * omega
  let prevTime = performance.now()

  const step = (now: number) => {
    const dt = Math.min(0.032, Math.max(0.001, (now - prevTime) / 1000))
    prevTime = now

    const displacement = currentX - target
    const accel = -omega * omega * displacement - damping * velocity
    velocity += accel * dt
    currentX += velocity * dt

    applyVisual(currentX)

    if (Math.abs(target - currentX) < 0.6 && Math.abs(velocity) < 14) {
      currentX = target
      velocity = 0
      applyVisual(target)
      rafId = 0
      onDone?.()
      return
    }
    rafId = requestAnimationFrame(step)
  }

  rafId = requestAnimationFrame(step)
}

function requestClose(releaseVelocity = 0) {
  if (isClosing) return
  isClosing = true
  const w = panelWidth()
  animateSpringTo(w, releaseVelocity, 1.0, 0.28, () => {
    isClosing = false
    emit('close')
    // If parent refused to close (e.g. busy form guard), spring smoothly back open
    window.clearTimeout(reopenGuardTimer)
    reopenGuardTimer = window.setTimeout(() => {
      if (dialog.value?.isConnected && dialog.value.open) {
        animateSpringTo(0, 0, 0.92, 0.3)
      }
    }, 45)
  })
}

function isInteractiveTarget(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false
  return Boolean(
    target.closest(
      'input, textarea, select, button, a, summary, label.check, .choice-card, code, pre, [role="button"], [role="switch"], [contenteditable="true"]',
    ),
  )
}

function onPointerDown(e: PointerEvent) {
  if (e.button !== 0 || !dialog.value) return
  if (isInteractiveTarget(e.target)) return

  const rect = dialog.value.getBoundingClientRect()
  if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
    return
  }

  activePointerId = e.pointerId
  startX = e.clientX
  startY = e.clientY
  dragState = 'pending'
  samples = [{ x: e.clientX, t: performance.now() }]
}

function onPointerMove(e: PointerEvent) {
  if (e.pointerId !== activePointerId || dragState === 'idle' || !dialog.value) return

  const dx = e.clientX - startX
  const dy = e.clientY - startY

  if (dragState === 'pending') {
    if (Math.hypot(dx, dy) < 12) return
    // Let vertical scrolling inside .drawer-body win cleanly
    if (Math.abs(dy) > Math.abs(dx) * 0.85) {
      dragState = 'idle'
      activePointerId = -1
      return
    }
    stopSpring()
    isClosing = false
    window.clearTimeout(reopenGuardTimer)
    try {
      dialog.value.setPointerCapture(e.pointerId)
    } catch { /* ignore if pointer already lost */ }
    grabOffsetX = e.clientX - currentX
    dragState = 'dragging'
    isDragging.value = true
    samples = [{ x: e.clientX, t: performance.now() }]
  }

  if (dragState === 'dragging') {
    e.preventDefault()
    const now = performance.now()
    samples.push({ x: e.clientX, t: now })
    const cutoff = now - 110
    while (samples.length > 2 && samples[0].t < cutoff) samples.shift()

    const rawX = e.clientX - grabOffsetX
    currentX = rawX >= 0 ? rawX : -rubberband(-rawX, panelWidth(), 0.55)
    applyVisual(currentX)
  }
}

function finishPointer(e: PointerEvent) {
  if (e.pointerId !== activePointerId) return
  const el = dialog.value
  const wasActiveDrag = dragState === 'dragging'

  if (wasActiveDrag && el) {
    try {
      if (el.hasPointerCapture(e.pointerId)) el.releasePointerCapture(e.pointerId)
    } catch { /* ignore */ }
  }

  dragState = 'idle'
  activePointerId = -1
  isDragging.value = false

  if (!wasActiveDrag) return

  wasDragged = true
  window.clearTimeout(dragResetTimer)
  dragResetTimer = window.setTimeout(() => { wasDragged = false }, 40)

  const now = performance.now()
  samples.push({ x: e.clientX, t: now })
  const first = samples[0]
  const last = samples[samples.length - 1]
  const dtSec = Math.max(0.008, (last.t - first.t) / 1000)
  const releaseVelocity = Math.max(-4500, Math.min(4500, (last.x - first.x) / dtSec))

  const w = panelWidth()
  const projected = currentX + project(releaseVelocity, 0.997)
  const shouldDismiss =
    e.type !== 'pointercancel'
    && (projected > w * 0.36 || (currentX > w * 0.5 && releaseVelocity > -120))

  if (shouldDismiss) {
    requestClose(Math.max(0, releaseVelocity))
  } else {
    animateSpringTo(0, releaseVelocity, 0.88, 0.32)
  }
}

function onDialogClick(e: MouseEvent) {
  if (wasDragged || e.target !== dialog.value || !dialog.value) return
  const rect = dialog.value.getBoundingClientRect()
  const outside =
    e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom
  if (outside) requestClose()
}

onMounted(() => {
  const el = dialog.value
  if (!el) return
  el.showModal()
  if (prefersReducedMotion()) {
    el.style.opacity = '0'
    el.style.transition = 'opacity 160ms ease'
    openFrame = requestAnimationFrame(() => {
      openFrame = 0
      if (dialog.value) {
        dialog.value.style.opacity = '1'
        dialog.value.style.transition = ''
      }
    })
    return
  }
  currentX = panelWidth()
  applyVisual(currentX)
  animateSpringTo(0, 0, 1.0, 0.34)
})

onBeforeUnmount(() => {
  stopSpring()
  if (openFrame) cancelAnimationFrame(openFrame)
  window.clearTimeout(closingTimer)
  window.clearTimeout(reopenGuardTimer)
  window.clearTimeout(dragResetTimer)
})
</script>
<template>
  <dialog
    ref="dialog"
    class="drawer"
    :class="{ 'is-dragging': isDragging }"
    :aria-label="title"
    @cancel.prevent="requestClose()"
    @click="onDialogClick"
    @pointerdown="onPointerDown"
    @pointermove="onPointerMove"
    @pointerup="finishPointer"
    @pointercancel="finishPointer"
  >
    <i class="drawer-grabber" aria-hidden="true" />
    <header class="row split">
      <h2>{{ title }}</h2>
      <button type="button" class="icon" aria-label="关闭" @click="requestClose()"><X /></button>
    </header>
    <div class="drawer-body stack"><slot /></div>
    <footer v-if="$slots.footer" class="row end"><slot name="footer" /></footer>
    <Transition name="toast-pop">
      <button
        v-if="toast"
        type="button"
        role="alert"
        class="toast"
        :class="{ danger: toast.error }"
        @click="toast = undefined"
      >
        <span>{{ toast.text }}</span><X />
      </button>
    </Transition>
  </dialog>
</template>
