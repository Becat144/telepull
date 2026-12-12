import { ref } from 'vue'

// 跨来源 iframe 可能禁用 window.confirm，统一使用页面内对话框。
export const confirmation = ref('')
let resolve: ((accepted:boolean) => void) | undefined
export function ask(message:string):Promise<boolean> {
  if (resolve) return Promise.resolve(false)
  confirmation.value=message
  return new Promise(done => { resolve=done })
}
export function answer(accepted:boolean) {
  resolve?.(accepted)
  resolve=undefined
  confirmation.value=''
}
