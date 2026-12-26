import type { ObjectDirective } from 'vue'

// 记录当前下划线的位置，快速切换时从动画中的实际位置继续移动。
const previous = new WeakMap<HTMLElement, HTMLElement>()
export const vTabMotion: ObjectDirective<HTMLElement, string> = {
  mounted(el) {
    const line = el.querySelector<HTMLElement>('.tab-line')
    if (line) previous.set(el, line)
  },
  beforeUpdate(el, { value, oldValue }) {
    if (value === oldValue) return
    const line = previous.get(el)
    const before = line?.getBoundingClientRect()
    queueMicrotask(() => {
      const active = el.querySelector<HTMLElement>('.tab-line')
      if (!active) return
      previous.set(el, active)
      const after = active.getBoundingClientRect()
      const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
      const bounds = el.getBoundingClientRect()
      if (after.left < bounds.left || after.right > bounds.right) {
        el.scrollBy({ left: after.left - bounds.left - (el.clientWidth - after.width) / 2, behavior: reduced ? 'instant' : 'smooth' })
      }
      if (!before?.width || !after.width || reduced || !active.animate) return
      active.animate([
        { transform: `translateX(${before.left - after.left}px) scaleX(${before.width / after.width})` },
        { transform: 'none' },
      ], { duration: 240, easing: 'cubic-bezier(.22,1,.36,1)' })
    })
  },
}
