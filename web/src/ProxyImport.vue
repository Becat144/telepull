<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { AlertTriangle, CheckCircle2, Eye, EyeOff, Upload } from 'lucide-vue-next'
import Drawer from './Drawer.vue'
import { notify, refresh, run } from './api'
import type { ProxyImportFormat, ProxyImportResponse, ProxyStatus } from './models'
import { importProxyNodes, selectProxyNode } from './proxyApi'

const props = defineProps<{ revision: number; available?: boolean }>()
const emit = defineEmits<{
  close: []
  imported: [result: ProxyImportResponse]
  activated: [status: ProxyStatus]
  recheck: []
}>()

const format = ref<ProxyImportFormat>('auto')
const content = ref('')
const reveal = ref(false)
const busy = ref(false)
const result = ref<ProxyImportResponse>()
const localError = ref('')

function clearSensitive() {
  content.value = ''
  reveal.value = false
}

function handleClose() {
  if (busy.value) return
  clearSensitive()
  emit('close')
}

onBeforeUnmount(clearSensitive)

async function submit(activateAfter: boolean) {
  if (busy.value) return
  const raw = content.value.trim()
  if (!raw) {
    localError.value = '请先粘贴节点分享链接、Base64 订阅内容或 Mihomo / Clash YAML 配置'
    return
  }
  localError.value = ''
  busy.value = true
  const ok = await run(async () => {
    const res = await importProxyNodes({
      format: format.value,
      content: raw,
      revision: props.revision,
    })
    result.value = res
    clearSensitive()
    emit('imported', res)

    if (activateAfter && props.available && res.nodes?.length) {
      const targetId = res.nodes[0].id
      const nextStatus = await selectProxyNode(targetId, {
        activate: true,
        revision: res.revision,
      })
      emit('activated', nextStatus)
      await refresh()
      notify(`已导入 ${res.imported} 个节点并切换启用`)
      emit('close')
      return
    }

    if (res.imported && !res.issues?.length && !res.duplicates && !res.rejected) {
      notify(`已导入 ${res.imported} 个节点，可测试并启用`)
      emit('close')
    } else if (res.imported > 0) {
      notify(`成功导入 ${res.imported} 个节点${res.duplicates ? `，重复跳过 ${res.duplicates} 个` : ''}${res.rejected ? `，拒绝 ${res.rejected} 个` : ''}`)
    } else if (res.rejected > 0) {
      notify(`未导入新节点，拒绝 ${res.rejected} 条，请查看下方原因`, true)
    } else if (res.duplicates > 0) {
      notify(`所粘贴的 ${res.duplicates} 条节点已存在`)
    }
  })
  if (!ok && activateAfter) emit('recheck')
  busy.value = false
}
</script>
<template>
  <Drawer class="proxy-import" title="导入节点" @close="handleClose">
    <div class="stack">
      <div class="row proxy-import-format">
        <label class="grow">识别格式
          <select v-model="format" :disabled="busy">
            <option value="auto">自动识别</option>
            <option value="uri">单条分享链接</option>
            <option value="lines">多行链接列表</option>
            <option value="base64">Base64 订阅内容</option>
            <option value="clash_yaml">Mihomo / Clash YAML</option>
          </select>
        </label>
        <button type="button" @click="reveal = !reveal">
          <EyeOff v-if="reveal" /><Eye v-else />
          {{ reveal ? '隐藏内容' : '显示明文' }}
        </button>
      </div>

      <label>节点内容
        <textarea
          v-model="content"
          rows="8"
          :class="{ 'masked-textarea': !reveal }"
          autocomplete="off"
          autocorrect="off"
          autocapitalize="off"
          spellcheck="false"
          :disabled="busy"
          placeholder="粘贴单条或多行分享链接、Base64 内容或 Mihomo / Clash YAML"
          @input="localError = ''; result = undefined"
        />
      </label>
      <small v-if="localError" class="danger">{{ localError }}</small>
      <small v-else>支持 VLESS、VMess、Trojan、SS、Hysteria2、SOCKS5 和 HTTP/HTTPS。内容默认隐藏，关闭后清空。</small>
      <small v-if="available && !result">导入后可逐个测试。「导入并启用」会直接使用第一个新节点。</small>

      <section v-if="result" class="inset stack tight">
        <div class="row split">
          <strong class="heading-with-icon">
            <CheckCircle2 v-if="result.imported > 0" class="good" />
            <AlertTriangle v-else class="warning" />
            导入结果
          </strong>
        </div>
        <div class="row gap-8">
          <span class="pill completed">成功导入 {{ result.imported }}</span>
          <span class="pill debug">重复跳过 {{ result.duplicates }}</span>
          <span class="pill" :class="result.rejected > 0 ? 'failed' : 'debug'">拒绝 {{ result.rejected }}</span>
        </div>
        <div v-if="result.issues?.length" class="issue-list stack tight">
          <small class="muted">逐行问题（已脱敏）：</small>
          <div v-for="(issue, idx) in result.issues" :key="`${issue.line}-${issue.code}-${idx}`" class="issue-row">
            <span v-if="issue.line" class="pill failed mono">第 {{ issue.line }} 行</span>
            <code class="mono">{{ issue.code }}</code>
            <span>{{ issue.message }}</span>
          </div>
        </div>
      </section>
    </div>

    <template #footer>
      <button type="button" :disabled="busy" @click="handleClose">{{ result ? '完成' : '取消' }}</button>
      <button type="button" :class="{ primary: !available }" :disabled="busy || !content.trim()" @click="submit(false)">
        <Upload />{{ busy ? '导入中…' : '导入' }}
      </button>
      <button v-if="available" type="button" class="primary" :disabled="busy || !content.trim()" @click="submit(true)">
        {{ busy ? '处理中…' : '导入并启用' }}
      </button>
    </template>
  </Drawer>
</template>
