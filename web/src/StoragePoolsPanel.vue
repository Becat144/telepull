<script setup lang="ts">
import { onMounted, ref } from 'vue'
import {
  ArrowDown, ArrowUp, Layers, Plus, RefreshCw, Sparkles, Trash2,
} from 'lucide-vue-next'
import { api, bytes, notify, post, put, run } from './api'
import { currentPlatform, examplePath } from './platform'
import type { StoragePoolView } from './models'

interface MemberDraft {
  key: number
  path: string
  subdir: string
  reserveMb: string
}
interface PoolDraft {
  key: number
  id?: number
  name: string
  enabled: boolean
  strategy: string
  minFreeMb: string
  members: MemberDraft[]
}

const loading = ref(true)
const saving = ref(false)
const pools = ref<PoolDraft[]>([])
let keySeq = 1

const previewPoolId = ref<number | undefined>()
const previewSizeGb = ref('10')
const previewBusy = ref(false)
const previewResult = ref<{
  selected_member?: Record<string, unknown> | null
  members?: Record<string, unknown>[]
}>()

function toDraft(p: StoragePoolView): PoolDraft {
  return {
    key: keySeq++,
    id: p.id,
    name: p.name,
    enabled: p.enabled !== false,
    strategy: p.strategy === 'ordered' ? 'ordered' : 'max_free',
    minFreeMb: p.min_free_mb != null ? String(p.min_free_mb) : String(p.min_free_bytes ? Math.round(p.min_free_bytes / 1048576) : 2048),
    members: (p.members || []).map(m => ({
      key: keySeq++,
      path: String(m.path || m.root || m.root_id || ''),
      subdir: String(m.subdir || ''),
      reserveMb: m.reserve_bytes != null ? String(Math.round(Number(m.reserve_bytes) / 1048576)) : String(m.reserved_bytes ? Math.round(m.reserved_bytes / 1048576) : 0),
    })),
  }
}

async function loadPools() {
  loading.value = true
  await run(async () => {
    const res = await api<{ items: StoragePoolView[] }>('storage/pools')
    pools.value = (res.items || []).map(toDraft)
    if (!previewPoolId.value && pools.value.length) previewPoolId.value = pools.value[0].id
  })
  loading.value = false
}

function addPool() {
  const draft: PoolDraft = {
    key: keySeq++,
    name: `存储池 ${pools.value.length + 1}`,
    enabled: true,
    strategy: 'ordered',
    minFreeMb: '2048',
    members: [{ key: keySeq++, path: '', subdir: '', reserveMb: '1024' }],
  }
  pools.value.push(draft)
}

function addMember(pool: PoolDraft) {
  pool.members.push({ key: keySeq++, path: '', subdir: '', reserveMb: '1024' })
}

function moveMember(pool: PoolDraft, index: number, delta: number) {
  const target = index + delta
  if (target < 0 || target >= pool.members.length) return
  const copy = [...pool.members]
  const [moved] = copy.splice(index, 1)
  copy.splice(target, 0, moved)
  pool.members = copy
}

function memberApiObject(m: MemberDraft) {
  const obj: Record<string, unknown> = {
    path: m.path.trim(),
    subdir: m.subdir.trim(),
    reserve_bytes: Math.max(0, Math.round(Number(m.reserveMb) || 0)) * 1048576,
  }
  return obj
}

async function savePools() {
  if (saving.value) return
  for (const p of pools.value) {
    if (!p.name.trim()) { notify('存储池名称不能为空', true); return }
    if (!p.members.length) { notify(`存储池「${p.name}」至少需要一个成员目录`, true); return }
    for (const m of p.members) {
      if (!m.path.trim()) { notify(`存储池「${p.name}」存在未填写路径的成员目录`, true); return }
    }
  }
  saving.value = true
  await run(async () => {
    const payload = pools.value.map(p => ({
      ...(p.id ? { id: p.id } : {}),
      name: p.name.trim(),
      enabled: p.enabled,
      strategy: p.strategy,
      min_free_mb: Math.max(0, Math.round(Number(p.minFreeMb) || 0)),
      members: p.members.map(memberApiObject),
    }))
    const res = await put<{ items: StoragePoolView[] }>('storage/pools', { pools: payload })
    pools.value = (res.items || []).map(toDraft)
    if (!previewPoolId.value && pools.value.length) previewPoolId.value = pools.value[0].id
  }, '存储池配置已保存')
  saving.value = false
}

function describeMember(m: Record<string, unknown>) {
  return String(m.path || m.root || m.root_id || m.name || JSON.stringify(m))
}

async function previewAllocation() {
  if (previewBusy.value) return
  previewBusy.value = true
  await run(async () => {
    const gb = Number(previewSizeGb.value)
    if (!Number.isFinite(gb) || gb <= 0) throw new Error('请输入有效的模拟文件大小（GB）')
    const body: Record<string, unknown> = { file_size: Math.round(gb * 1073741824) }
    if (previewPoolId.value) body.pool_id = previewPoolId.value
    previewResult.value = await post<typeof previewResult.value>('storage/pools/preview', body)
  })
  previewBusy.value = false
}

onMounted(() => { void loadPools() })
</script>

<template>
  <div class="stack pool-panel">
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Layers />多存储池自动分配</h2>
        <div class="row gap-8">
          <button type="button" class="plain" :disabled="loading" @click="loadPools">
            <RefreshCw :class="{ spinning: loading }" />刷新
          </button>
          <button type="button" @click="addPool"><Plus />新建存储池</button>
          <button type="button" class="primary" :disabled="saving" @click="savePools">
            {{ saving ? '保存中…' : '保存全部存储池' }}
          </button>
        </div>
      </div>
      <small>仅当订阅或路由规则明确选择某个存储池时才参与自动分配；精确指定的目录与云端目标不会被改道。所有池员按卷身份统一核算安全预留，挂载身份变化时拒绝写入。</small>

      <div v-if="!pools.length && !loading" class="empty">
        <Layers />
        <span>尚未配置存储池。点击下方「新建存储池」添加多个下载目标目录。</span>
      </div>

      <div class="stack pool-list">
        <div v-for="(pool, idx) in pools" :key="pool.key" class="inset stack pool-card">
          <div class="row split wrap">
            <div class="row gap-8 grow wrap">
              <span class="pill info">池 #{{ pool.id || `新${idx + 1}` }}</span>
              <input v-model.trim="pool.name" class="pool-name-input" placeholder="存储池名称">
            </div>
            <div class="row gap-12 wrap">
              <label class="check"><input v-model="pool.enabled" type="checkbox">启用</label>
              <button type="button" class="btn-danger plain" @click="pools = pools.filter(p => p.key !== pool.key)">
                <Trash2 />删除池
              </button>
            </div>
          </div>

          <div class="grid2">
            <label>分配策略
              <select v-model="pool.strategy">
                <option value="ordered">ordered · 按成员顺序优先填满首个可用卷</option>
                <option value="max_free">max_free · 自动选择可用余量最大的成员</option>
              </select>
            </label>
            <label>成员最低剩余空间保护线（MB）
              <input v-model="pool.minFreeMb" type="number" min="0" step="512">
            </label>
          </div>

          <div class="stack tight">
            <div class="row split">
              <strong>成员目录（有序优先级从高到低）</strong>
              <button type="button" class="plain" @click="addMember(pool)"><Plus />添加成员目录</button>
            </div>
            <div v-for="(m, mIdx) in pool.members" :key="m.key" class="member-block stack tight">
              <div class="row split wrap">
                <span class="pill">成员 {{ mIdx + 1 }}</span>
                <div class="row gap-4">
                  <button type="button" class="icon" title="上移" :disabled="mIdx === 0" @click="moveMember(pool, mIdx, -1)"><ArrowUp /></button>
                  <button type="button" class="icon" title="下移" :disabled="mIdx === pool.members.length - 1" @click="moveMember(pool, mIdx, 1)"><ArrowDown /></button>
                  <button type="button" class="icon btn-danger" title="移除成员" :disabled="pool.members.length <= 1" @click="pool.members = pool.members.filter(x => x.key !== m.key)">
                    <Trash2 />
                  </button>
                </div>
              </div>
              <div class="grid2 member-inputs">
                <label>目标根目录
                  <input v-model.trim="m.path" :placeholder="examplePath(currentPlatform, 'download')">
                </label>
                <div class="grid2">
                  <label>子目录（可选）
                    <input v-model.trim="m.subdir" placeholder="videos">
                  </label>
                  <label>本成员预留 (MB)
                    <input v-model="m.reserveMb" type="number" min="0" step="256">
                  </label>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- 分配模拟测试 -->
    <section class="panel stack">
      <div class="panel-head">
        <h2 class="heading-with-icon"><Sparkles />存储分配测试（只读预览）</h2>
        <span class="pill">不创建文件</span>
      </div>
      <div class="grid2">
        <label>选择存储池
          <select v-model.number="previewPoolId">
            <option :value="undefined">自动匹配（由服务端选择池）</option>
            <option v-for="p in pools" :key="p.key" :value="p.id || undefined">{{ p.name }}{{ p.id ? '' : '（需先保存获取 ID）' }}</option>
          </select>
        </label>
        <label>模拟待写入文件大小（GB）
          <input v-model="previewSizeGb" type="number" min="0.01" step="0.5">
        </label>
      </div>
      <div class="row end">
        <button type="button" class="primary" :disabled="previewBusy" @click="previewAllocation">
          {{ previewBusy ? '计算中…' : '测试分配结果' }}
        </button>
      </div>

      <div v-if="previewResult" class="inset stack tight">
        <div class="row split wrap">
          <strong>分配选中目录</strong>
          <span class="pill completed mono">
            {{ previewResult.selected_member ? describeMember(previewResult.selected_member) : '无可用成员（空间或挂载不满足）' }}
          </span>
        </div>
        <div v-if="previewResult.members?.length" class="member-result-list">
          <div v-for="(m, i) in previewResult.members" :key="i" class="row split member-result-row">
            <span class="mono clip" :title="describeMember(m)">{{ describeMember(m) }}</span>
            <div class="row gap-6 wrap">
              <span v-if="m.free_bytes != null || m.available_bytes != null" class="pill">
                可用 {{ bytes(Number(m.available_bytes ?? m.free_bytes)) }}
              </span>
              <span v-if="m.selected" class="pill completed">命中</span>
              <span v-if="m.writable === false" class="pill failed">不可写</span>
              <small v-if="m.reason" class="warning">{{ m.reason }}</small>
            </div>
          </div>
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.pool-card { border-color: var(--edge-strong); }
.pool-name-input { max-width: 260px; font-weight: 600; }
.member-block { padding: 10px 12px; border-radius: var(--radius-sm); background: var(--panel); border: 0.5px solid var(--edge); }
.member-inputs { gap: 10px; }
.member-result-list { display: flex; flex-direction: column; gap: 6px; }
.member-result-row { padding: 5px 0; border-bottom: 0.5px solid var(--edge); }
.member-result-row:last-child { border-bottom: none; }
.spinning { animation: pool-spin 1s linear infinite; }
@keyframes pool-spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
@media (max-width: 640px) { .pool-name-input { max-width: 100%; width: 100%; } }
</style>
