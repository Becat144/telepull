<script setup lang="ts">
import { ref } from 'vue'
import { Activity, ArrowRight } from 'lucide-vue-next'
import { api, dashboard, post, refresh, run } from './api'
import type { ConnectionTest } from './models'
defineProps<{ wizard?:boolean }>()
const emit = defineEmits<{ next:[] }>()
const proxy = ref('')
const direct = ref(false)
const test = ref<ConnectionTest>()
const busy = ref(false)
async function action(save: boolean) {
  if (busy.value) return
  busy.value = true
  const body = direct.value ? {proxy_url:''} : proxy.value ? {proxy_url:proxy.value} : {}
  await run(async () => {
    if (save) {
      if ('proxy_url' in body) await api('telegram/proxy','PUT',body)
      proxy.value = ''
      direct.value = false
      await refresh()
      emit('next')
    } else {
      test.value = undefined
      test.value = await post<ConnectionTest>('telegram/proxy/test',body)
    }
  },save ? '网络设置已保存' : undefined)
  busy.value = false
}
</script>
<template>
  <form class="stack" @submit.prevent="action(true)">
    <label>代理地址
      <input v-model.trim="proxy" type="password" autocomplete="off" :disabled="direct" placeholder="socks5://主机:端口 或 http://主机:端口" @input="test=undefined">
      <small>留空保留当前连接方式 · {{ dashboard?.telegram.proxy_url || '直接连接' }}</small>
    </label>
    <label class="check"><input v-model="direct" type="checkbox" @change="test=undefined">使用直连并移除已保存的代理</label>
    <div v-if="test" class="row notice">
      <span v-if="test.error" class="danger">{{ test.error }}</span>
      <span v-if="test.direct">直连</span>
      <span v-else>代理 {{ test.proxy_ok ? '正常' : '未连通' }}</span>
      <span>数据中心 {{ test.dc_ok ? test.rtt_ms+' ms' : '未连通' }}</span>
      <span>会话 {{ test.rpc_ok ? '正常' : dashboard?.telegram.online ? '未连通' : '登录后检测' }}</span>
    </div>
    <div class="row split">
      <button type="button" :disabled="busy" @click="action(false)"><Activity/>测试连接</button>
      <button class="primary" :disabled="busy">{{ busy ? '处理中…' : wizard ? '下一步' : '保存网络设置' }}<ArrowRight v-if="wizard"/></button>
    </div>
  </form>
</template>
