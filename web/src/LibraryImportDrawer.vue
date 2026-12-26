<script setup lang="ts">
import { ref } from 'vue'
import { FolderInput, PackageOpen, ShieldCheck, TriangleAlert } from 'lucide-vue-next'
import { bytes, notify, post, run } from './api'
import Drawer from './Drawer.vue'
import Directory from './Directory.vue'

const emit = defineEmits<{ close: [], imported: [] }>()

const rootDir = ref('')
const previewing = ref(false)
const committing = ref(false)

interface ImportItem {
  path?: string
  root_id?: string
  relative_path?: string
  size?: number
  file_size?: number
  already_indexed?: boolean
  indexed?: boolean
  sha256?: string
  [key: string]: unknown
}
interface ImportPreview {
  plan_id: string
  revision: number
  total_found: number
  already_indexed: number
  total_bytes: number
  items: ImportItem[]
}

const preview = ref<ImportPreview>()

async function createPreview() {
  if (!rootDir.value.trim()) {
    notify('请先选择或填写要导入的 NAS 目录', true)
    return
  }
  if (previewing.value) return
  previewing.value = true
  await run(async () => {
    preview.value = await post<ImportPreview>('library/imports', { root_dir: rootDir.value.trim() })
  }, '目录扫描预览完成（未修改任何原文件）')
  previewing.value = false
}

async function commitImport() {
  if (!preview.value || committing.value) return
  committing.value = true
  await run(async () => {
    const requestId = crypto.randomUUID ? crypto.randomUUID() : `${Date.now()}-${Math.random().toString(36).slice(2)}`
    const res = await post<{ imported: number; skipped: number }>(`library/imports/${preview.value!.plan_id}/commit`, {
      request_id: requestId,
      revision: preview.value!.revision,
    })
    emit('imported')
    preview.value = undefined
    notify(`存量视频导入完成：新入库 ${res.imported} 个，跳过已存在 ${res.skipped} 个`)
    emit('close')
  })
  committing.value = false
}

function itemPath(it: ImportItem) {
  if (it.path) return it.path
  return `${it.root_id || ''}/${it.relative_path || ''}`.replace(/^\//, '')
}
</script>

<template>
  <Drawer title="导入存量视频目录" @close="emit('close')">
    <div class="notice">
      <ShieldCheck />
      <span>
        外部只读保护：导入仅建立媒体库索引与元数据，<strong>不会移动、改名、转码或删除你的原文件</strong>。重复导入同一目录不会产生重复资产；已导入文件默认不被自动清理与自动补档。
      </span>
    </div>

    <section class="inset stack tight">
      <strong>选择 NAS 目录</strong>
      <Directory v-model="rootDir" :optional="false" />
      <small class="muted">提示：目录浏览器的“测试写入”仅验证权限，本导入功能本身为只读扫描，不会写入原目录。</small>
      <div class="row end">
        <button type="button" class="primary" :disabled="previewing || !rootDir.trim()" @click="createPreview">
          <FolderInput />{{ previewing ? '扫描目录中…' : '扫描并生成导入预览' }}
        </button>
      </div>
    </section>

    <section v-if="preview" class="stack">
      <div class="kpi-grid import-kpis">
        <div class="inset stack tight">
          <small>发现视频文件</small>
          <b class="readout">{{ preview.total_found }}</b>
        </div>
        <div class="inset stack tight">
          <small>已索引（自动跳过）</small>
          <b class="readout">{{ preview.already_indexed }}</b>
        </div>
        <div class="inset stack tight">
          <small>目录视频总大小</small>
          <b class="readout">{{ bytes(preview.total_bytes) }}</b>
        </div>
      </div>

      <div v-if="!preview.total_found" class="notice warn">
        <TriangleAlert />
        <span>在该目录下未找到支持的视频文件，请确认目录路径及文件扩展名（如 mp4、mkv、mov、ts 等）。</span>
      </div>

      <div v-else class="inset stack tight items-box">
        <small>文件样例（最多展示前 30 项）</small>
        <div v-for="(it, idx) in (preview.items || []).slice(0, 30)" :key="idx" class="row split item-row">
          <span class="mono clip" :title="itemPath(it)">{{ itemPath(it) || '未命名文件' }}</span>
          <div class="row gap-6">
            <span class="pill" :class="it.already_indexed || it.indexed ? 'warn' : 'completed'">
              {{ it.already_indexed || it.indexed ? '已在库' : '可导入' }}
            </span>
            <small>{{ bytes(it.size ?? it.file_size ?? 0) }}</small>
          </div>
        </div>
      </div>
    </section>

    <template #footer>
      <div class="row split grow wrap">
        <small class="muted">计划提交前可随时关闭，不改动原文件。</small>
        <div class="row gap-8">
          <button type="button" @click="emit('close')">关闭</button>
          <button
            type="button"
            class="primary"
            :disabled="!preview || committing || preview.total_found <= 0"
            @click="commitImport"
          >
            <PackageOpen />{{ committing ? '正在导入…' : `确认导入 ${preview ? Math.max(0, preview.total_found - preview.already_indexed) : 0} 个新视频` }}
          </button>
        </div>
      </div>
    </template>
  </Drawer>
</template>

<style scoped>
.import-kpis { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.items-box { max-height: 280px; overflow-y: auto; }
.item-row { padding: 4px 0; border-bottom: 0.5px solid var(--edge); }
.item-row:last-child { border-bottom: none; }
@media (max-width: 600px) { .import-kpis { grid-template-columns: minmax(0, 1fr); } }
</style>
