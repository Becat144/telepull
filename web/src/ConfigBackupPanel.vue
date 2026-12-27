<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  CheckCircle2, DatabaseBackup, Download, ShieldAlert, ShieldCheck, TriangleAlert, Upload,
} from 'lucide-vue-next'
import { api, errorText, notify, post, run, when } from './api'
import { currentPlatform, examplePath } from './platform'
import type { ConfigRestorePreview } from './models'

const exporting = ref(false)
const inspecting = ref(false)
const committing = ref(false)
const backupText = ref('')
const backupSummary = ref('')
const fileInput = ref<HTMLInputElement>()
const preview = ref<ConfigRestorePreview>()
const pathMappings = ref<Record<string, string>>({})
const mergeMode = ref<'merge' | 'overwrite_settings'>('merge')
const commitReceipt = ref<{
  applied: boolean
  sources_created: number
  sources_updated: number
  pause_auto_repair: boolean
}>()

const checksumValid = computed(() => preview.value?.valid ?? false)

// 按当前平台生成目录映射示例：保留备份中的子目录名，前缀用平台示例下载根目录。
function mappingExample(oldPath: string) {
  const leaf = oldPath.split(/[\\/]/).filter(Boolean).pop() || 'downloads'
  const base = examplePath(currentPlatform.value, 'download')
  return base.replace(/[\\/]+$/, '') + (base.includes('\\') ? '\\' : '/') + leaf
}

async function exportBackup() {
  if (exporting.value) return
  exporting.value = true
  try {
    const data = await api<Record<string, unknown>>('config-backup')
    const text = JSON.stringify(data, null, 2)
    const blob = new Blob([text], { type: 'application/json;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-')
    a.href = url
    a.download = `tg-downloader-config-backup-${stamp}.json`
    document.body.appendChild(a)
    a.click()
    a.remove()
    URL.revokeObjectURL(url)
    notify('无密钥配置备份已导出')
  } catch (e) {
    notify(errorText(e), true)
  } finally {
    exporting.value = false
  }
}

async function pickFile(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  if (file.size > 10 * 1024 * 1024) {
    notify('备份文件过大（上限 10 MB）', true)
    input.value = ''
    return
  }
  try {
    const text = await file.text()
    const parsed = JSON.parse(text)
    if (!parsed || typeof parsed !== 'object') throw new Error('备份内容不是有效的 JSON 对象')
    backupText.value = text
    backupSummary.value = `${file.name} · ${(file.size / 1024).toFixed(1)} KB`
    preview.value = undefined
    commitReceipt.value = undefined
    notify('备份文件已载入，请点击“检查并预检”')
  } catch (e) {
    notify('无法解析备份文件：' + errorText(e), true)
  } finally {
    input.value = ''
  }
}

async function inspectBackup() {
  if (inspecting.value) return
  let parsed: unknown
  try {
    parsed = JSON.parse(backupText.value)
  } catch {
    notify('请输入有效的 JSON 备份内容，或先选择备份文件', true)
    return
  }
  inspecting.value = true
  commitReceipt.value = undefined
  await run(async () => {
    const res = await post<ConfigRestorePreview>('config-restores', { backup: parsed, path_mappings: {} })
    preview.value = res
    const nextMap: Record<string, string> = {}
    for (const p of res.unmapped_paths || []) nextMap[p] = pathMappings.value[p] || ''
    pathMappings.value = nextMap
    const exportedAt = (parsed as Record<string, unknown>)?.exported_at
    const schema = (parsed as Record<string, unknown>)?.schema_version
    backupSummary.value = `schema v${schema ?? '?'}${exportedAt ? ' · 导出时间 ' + when(Number(exportedAt)) : ''}`
  }, '备份预检完成')
  inspecting.value = false
}

async function reInspectWithMappings() {
  if (inspecting.value) return
  let parsed: unknown
  try {
    parsed = JSON.parse(backupText.value)
  } catch {
    notify('备份内容已不是有效 JSON，请重新选择文件', true)
    return
  }
  inspecting.value = true
  await run(async () => {
    const res = await post<ConfigRestorePreview>('config-restores', {
      backup: parsed,
      path_mappings: cleanMappings(),
    })
    preview.value = res
    for (const p of res.unmapped_paths || []) {
      if (!(p in pathMappings.value)) pathMappings.value[p] = ''
    }
  }, '已按新路径映射重新预检')
  inspecting.value = false
}

function cleanMappings() {
  const clean: Record<string, string> = {}
  for (const [k, v] of Object.entries(pathMappings.value)) {
    if (v.trim()) clean[k] = v.trim()
  }
  return clean
}

async function commitRestore() {
  if (!preview.value || committing.value) return
  if (!preview.value.valid) {
    notify('备份校验未通过，禁止恢复。请检查文件完整性。', true)
    return
  }
  committing.value = true
  await run(async () => {
    const requestId = crypto.randomUUID ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(36).slice(2)}`
    commitReceipt.value = await post<typeof commitReceipt.value>(`config-restores/${preview.value!.plan_id}/commit`, {
      request_id: requestId,
      revision: preview.value!.revision,
      path_mappings: cleanMappings(),
      merge_mode: mergeMode.value,
    })
  }, '配置恢复已提交完成')
  committing.value = false
}
</script>

<template>
  <section class="panel stack">
    <div class="panel-head">
      <h2 class="heading-with-icon"><DatabaseBackup />配置备份与恢复</h2>
      <span class="pill completed">白名单导出 · 零敏感凭据</span>
    </div>
    <small>
      导出范围包括订阅、分类、规则模板、分时段调度、额度、并发与转码偏好。绝不包含 Telegram 会话、Bot Token、代理密码、网盘授权或管理员口令。
    </small>

    <div class="row wrap gap-8">
      <button type="button" class="primary" :disabled="exporting" @click="exportBackup">
        <Download />{{ exporting ? '正在导出…' : '一键导出配置备份 JSON' }}
      </button>
      <input ref="fileInput" type="file" accept=".json,application/json" class="hidden-file" @change="pickFile">
      <button type="button" @click="fileInput?.click()"><Upload />选择备份文件</button>
    </div>

    <div class="restore-editor inset stack tight">
      <div class="row split wrap">
        <strong>恢复预检</strong>
        <small v-if="backupSummary" class="muted">{{ backupSummary }}</small>
      </div>
      <label>粘贴备份 JSON（或点击上方按钮选择文件）
        <textarea
          v-model="backupText"
          rows="4"
          class="mono"
          placeholder='{"schema_version": 1, ...}'
          spellcheck="false"
          @input="commitReceipt = undefined"
        />
      </label>
      <div class="row end">
        <button type="button" :disabled="inspecting || !backupText.trim()" @click="inspectBackup">
          <ShieldCheck />{{ inspecting ? '检查中…' : '检查并预检备份' }}
        </button>
      </div>
    </div>

    <div v-if="preview" class="stack">
      <div class="notice" :class="checksumValid ? 'ok' : 'err'">
        <component :is="checksumValid ? CheckCircle2 : ShieldAlert" />
        <span class="grow">
          {{ checksumValid ? '备份结构与校验和验证通过，可继续确认路径映射并提交恢复。' : '备份校验未通过（可能文件损坏、版本不受支持或摘要校验失败），已禁止提交恢复。' }}
        </span>
      </div>

      <div class="grid3-summary">
        <div class="inset stack tight">
          <small>匹配可恢复的现有订阅</small>
          <b class="readout">{{ preview.matched_sources?.length || 0 }}</b>
        </div>
        <div class="inset stack tight">
          <small>待映射目录路径</small>
          <b class="readout">{{ preview.unmapped_paths?.length || 0 }}</b>
        </div>
        <div class="inset stack tight">
          <small>需重新授权的连接</small>
          <b class="readout" :class="{ danger: preview.requires_reauth?.length }">{{ preview.requires_reauth?.length || 0 }}</b>
        </div>
      </div>

      <div v-if="preview.requires_reauth?.length" class="notice warn stack tight">
        <strong class="heading-with-icon"><TriangleAlert />恢复后需重新授权的连接</strong>
        <ul class="tight-list">
          <li v-for="(item, idx) in preview.requires_reauth" :key="idx">{{ item }}</li>
        </ul>
      </div>

      <div v-if="preview.warnings?.length" class="notice warn stack tight">
        <strong class="heading-with-icon"><TriangleAlert />预检提醒</strong>
        <ul class="tight-list">
          <li v-for="(w, idx) in preview.warnings" :key="idx">{{ w }}</li>
        </ul>
      </div>

      <div class="inset stack tight">
        <div class="row split wrap">
          <strong>目录路径重映射（旧路径前缀 → 本机目标目录）</strong>
          <button type="button" class="plain" :disabled="inspecting" @click="reInspectWithMappings">按映射重新预检</button>
        </div>
        <template v-if="preview.unmapped_paths?.length">
          <div v-for="p in preview.unmapped_paths" :key="p" class="mapping-row">
            <code class="mono clip" :title="p">{{ p }}</code>
            <input v-model="pathMappings[p]" :placeholder="'本机新目录，例如 ' + mappingExample(p)" class="mono">
          </div>
        </template>
        <small v-else>无需额外映射的未匹配路径；如有本机目录差异，可在下方提交时使用默认映射。</small>
      </div>

      <div class="row split wrap end-block">
        <label class="merge-mode">恢复合并方式
          <select v-model="mergeMode">
            <option value="merge">安全合并（保留现有水位与排除项，仅合并缺失/匹配项）</option>
            <option value="overwrite_settings">覆盖偏好设置（保留订阅水位，覆盖常规偏好与计划）</option>
          </select>
        </label>
        <button type="button" class="primary" :disabled="committing || !preview.valid" @click="commitRestore">
          <DatabaseBackup />{{ committing ? '正在恢复…' : '提交恢复' }}
        </button>
      </div>
    </div>

    <div v-if="commitReceipt?.applied" class="notice ok stack tight">
      <strong>恢复已完成</strong>
      <small>新增订阅 {{ commitReceipt.sources_created }} 个，更新订阅 {{ commitReceipt.sources_updated }} 个。</small>
      <small v-if="commitReceipt.pause_auto_repair" class="warning">
        为保护数据安全，系统已自动暂停自动补档与历史重扫。请与原机最新配置及实盘文件核对确认后再手动开启。
      </small>
    </div>
  </section>
</template>

<style scoped>
.hidden-file { display: none; }
.grid3-summary { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
.mapping-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.2fr); gap: 10px; align-items: center; }
.tight-list { margin: 0; padding-left: 18px; font-size: 12.5px; }
.merge-mode { flex: 1; min-width: min(100%, 280px); }
@media (max-width: 720px) {
  .grid3-summary { grid-template-columns: minmax(0, 1fr); }
  .mapping-row { grid-template-columns: minmax(0, 1fr); }
}
</style>
