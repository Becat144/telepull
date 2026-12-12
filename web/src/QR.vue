<script setup lang="ts">
import { computed } from 'vue'
import qrcode from 'qrcode-generator'
const props = defineProps<{ value:string }>()
const qr = computed(() => {
  const data = props.value
  let matrix: boolean[][] = []
  if (data.startsWith('tg://')) {
    const code = qrcode(0, 'M')
    code.addData(data)
    code.make()
    const n = code.getModuleCount()
    matrix = Array.from({length:n},(_,y) => Array.from({length:n},(_,x) => code.isDark(y,x)))
  } else {
    // tdl 的每个字符包含上下两个像素。利用静区判断终端前景色，保留行首尾空白。
    const rows = data.replaceAll('\r','').split('\n').filter(row => row.length)
    const size = rows[0]?.length
    if (!size || !/^[ ▄▀█]+$/.test(rows.join('')) || !rows.every(row => row.length === size)) return
    const background = rows[0][0] === '█'
    for (const row of rows) {
      matrix.push([...row].map(ch => ('█▀'.includes(ch)) !== background))
      matrix.push([...row].map(ch => ('█▄'.includes(ch)) !== background))
    }
    matrix = matrix.slice(0, size)
  }
  const path = matrix.map((row,y) => row.map((dark,x) => dark ? 'M'+x+' '+y+'h1v1h-1z' : '').join('')).join('')
  return { path, size:matrix.length+8 }
})
</script>
<template>
  <svg v-if="qr" class="qr" role="img" aria-label="Telegram 登录二维码" :viewBox="'-4 -4 '+qr.size+' '+qr.size" shape-rendering="crispEdges">
    <rect x="-4" y="-4" :width="qr.size" :height="qr.size" fill="#fff"/>
    <path :d="qr.path" fill="#000"/>
  </svg>
  <span v-else>{{ value==='mock' ? '模拟引擎正在登录…' : '无法识别二维码，请取消后重试' }}</span>
</template>
