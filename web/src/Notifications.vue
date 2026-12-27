<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { Bell, ChevronDown, Film, Send } from 'lucide-vue-next'
import { api, post, run } from './api'
import { currentMediaServerLabel } from './platform'
import type { NotificationConfig } from './models'
import BotCommandsPanel from './BotCommandsPanel.vue'

const form = ref<NotificationConfig>()
const keepSecrets = ref(true)
const busy = ref(false)
const testing = ref(false)
const mediaHeading = computed(() => `${currentMediaServerLabel.value}与媒体库刷新联动`)

const eventOptions = [
  ['completed', '入库完成汇总'],
  ['failed', '任务失败告警'],
  ['disk_low', '磁盘空间不足'],
  ['auth_expired', 'Telegram 账号离线'],
  ['flood_wait', 'Telegram 接口限流'],
] as const

onMounted(() => run(async () => {
  form.value = await api<NotificationConfig>('notifications')
}))

function toggleEvent(ev: string, checked: boolean) {
  if (!form.value) return
  const cur = new Set(form.value.events || [])
  if (checked) cur.add(ev)
  else cur.delete(ev)
  form.value.events = [...cur]
}

async function save() {
  if (!form.value || busy.value) return
  busy.value = true
  await run(async () => {
    form.value = await api<NotificationConfig>('notifications', 'PUT', {
      config: form.value,
      keep_secrets: keepSecrets.value,
    })
    keepSecrets.value = true
  }, '通知与媒体库联动设置已保存')
  busy.value = false
}

async function testSend() {
  if (!form.value || testing.value || busy.value) return
  testing.value = true
  await run(async () => {
    await post('notifications/test', {
      config: form.value,
      keep_secrets: keepSecrets.value,
    })
  }, '测试推送已发出，请查收目标渠道')
  testing.value = false
}
</script>
<template>
  <div class="stack">
  <form v-if="form" class="stack" @submit.prevent="save">
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Bell />消息推送与异常告警</h2>
        <label class="check">
          <input v-model="form.enabled" type="checkbox">
          启用消息通知
        </label>
      </div>
      <small>7×24 后台运行时，自动汇总入库通知并在磁盘满、账号离线或触发限流时第一时间提醒。</small>

      <template v-if="form.enabled">
        <div class="stack tight">
          <strong>提醒事件</strong>
          <div class="row check-group">
            <label v-for="[key, label] in eventOptions" :key="key" class="check">
              <input
                type="checkbox"
                :checked="form.events?.includes(key)"
                @change="toggleEvent(key, ($event.target as HTMLInputElement).checked)"
              >
              {{ label }}
            </label>
          </div>
        </div>

        <div class="rule-card stack tight">
          <label class="check">
            <input v-model="form.telegram_enabled" type="checkbox">
            <strong>Telegram Bot 推送</strong>
          </label>
          <template v-if="form.telegram_enabled">
            <div class="grid2">
              <label>Bot Token
                <input
                  v-model.trim="form.telegram_bot_token"
                  type="password"
                  autocomplete="off"
                  :placeholder="form.telegram_has_token && keepSecrets ? '已加密保存（留空保持不变）' : '123456:ABC-DEF...'"
                >
              </label>
              <label>接收方 Chat ID
                <input v-model.trim="form.telegram_chat_id" placeholder="个人数字 ID 或群组 -100..." required>
              </label>
            </div>
            <label class="check">
              <input v-model="form.telegram_use_proxy" type="checkbox">
              复用当前「网络与代理」设置访问 Telegram Bot 接口
            </label>
          </template>
        </div>

        <div class="rule-card stack tight">
          <label class="check">
            <input v-model="form.webhook_enabled" type="checkbox">
            <strong>Webhook 推送（飞书 / 企业微信 / Bark / 自定义）</strong>
          </label>
          <template v-if="form.webhook_enabled">
            <div class="grid2">
              <label>通道格式
                <select v-model="form.webhook_provider">
                  <option value="feishu">飞书群机器人</option>
                  <option value="wecom">企业微信群机器人</option>
                  <option value="bark">iOS Bark 推送</option>
                  <option value="generic">通用 JSON POST</option>
                </select>
              </label>
              <label>Webhook URL
                <input
                  v-model.trim="form.webhook_url"
                  type="password"
                  autocomplete="off"
                  :placeholder="form.webhook_has_url && keepSecrets ? '已加密保存（留空保持不变）' : 'https://...'"
                >
              </label>
            </div>
          </template>
        </div>

        <details class="disclosure-inline">
          <summary>
            <span>高级推送选项</span>
            <span class="summary-meta">
              <span>{{ form.batch_window_sec > 0 ? `汇总窗口 ${form.batch_window_sec} 秒` : '逐条立即推送' }}</span>
              <ChevronDown class="disclosure-chevron" />
            </span>
          </summary>
          <div class="stack">
            <label>入库完成汇总窗口（秒，填 0 为每完成一个立即推送）
              <input v-model.number="form.batch_window_sec" type="number" min="0" max="3600" required>
            </label>
          </div>
        </details>
      </template>
    </section>

    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Film />{{ mediaHeading }}</h2>
        <label class="check">
          <input v-model="form.media_refresh_enabled" type="checkbox">
          启用入库刷新回调
        </label>
      </div>
      <small>视频入库后自动发送 POST JSON 回调，可用于触发 Emby / Jellyfin / 自定义脚本立即扫描新影片。</small>

      <label v-if="form.media_refresh_enabled">回调地址
        <input
          v-model.trim="form.media_refresh_url"
          type="password"
          autocomplete="off"
          :placeholder="form.media_refresh_has_url && keepSecrets ? '已加密保存（留空保持不变）' : 'http://127.0.0.1:8096/Library/Refresh?api_key=...'"
        >
      </label>

      <label v-if="form.telegram_has_token || form.webhook_has_url || form.media_refresh_has_url" class="check">
        <input v-model="keepSecrets" type="checkbox">
        保留未重新填写的已加密密钥与回调地址
      </label>

      <div class="save-bar">
        <small v-if="form.enabled || form.media_refresh_enabled">配置保存后对新事件立即生效。</small>
        <span v-else />
        <div class="row end gap-8">
          <button type="button" :disabled="busy || testing" @click="testSend">
            <Send />{{ testing ? '测试发送中…' : '发送测试通知' }}
          </button>
          <button class="primary" :disabled="busy || testing">
            {{ busy ? '保存中…' : '保存通知与联动设置' }}
          </button>
        </div>
      </div>
    </section>
  </form>
  <BotCommandsPanel />
  </div>
</template>

<style scoped>
.check-group { gap: 10px 14px }
</style>
