<script setup lang="ts">
import { computed } from 'vue'
import { ArrowUpRight, CheckCircle2, Clock3, CloudDownload, HardDrive, TriangleAlert, Video } from 'lucide-vue-next'
import { bytes, dashboard as d, duration, percent, samples, speed, when } from './api'
import { statuses } from './models'
defineEmits<{connect:[]}>()
const metrics = [
  {status:'downloading',icon:CloudDownload}, {status:'pending',icon:Clock3},
  {status:'completed',icon:CheckCircle2}, {status:'failed',icon:TriangleAlert},
]
const peak = computed(() => Math.max(1,...samples.value))
const points = computed(() => samples.value.map((n,i) =>
  [(60-samples.value.length+i)*600/59,145 - n*135/peak.value].join(',')).join(' '))
</script>
<template>
  <template v-if="d">
    <div class="metrics panel">
      <RouterLink v-for="m in metrics" :key="m.status" :to="{path:'/tasks',query:{status:m.status}}">
        <span :class="'badge-icon '+m.status"><component :is="m.icon"/></span>
        <div><small>{{ statuses[m.status] }}</small><b>{{ d.counts?.[m.status] || 0 }}</b></div>
      </RouterLink>
    </div>
    <div class="overview">
      <section class="panel stack speed">
        <div class="row split"><h2>下载速率</h2><small>最近 60 秒</small></div>
        <div class="readout">{{ bytes(speed).split(' ')[0] }} <small>{{ bytes(speed).split(' ')[1] }}/s</small></div>
        <div class="chart">
          <svg viewBox="0 0 600 150" preserveAspectRatio="none" role="img" :aria-label="'最近一分钟最高速率 '+bytes(Math.max(0,...samples))+'/s'">
            <defs><linearGradient id="area" x1="0" y1="0" x2="0" y2="1"><stop stop-color="currentColor" stop-opacity=".24"/><stop offset="1" stop-color="currentColor" stop-opacity=".015"/></linearGradient></defs>
            <path v-for="i in 4" :key="i" :d="'M0 '+(i*35+5)+'h600'" class="guide" stroke-dasharray="4 4"/>
            <polygon v-if="points" :points="((60-samples.length)*600/59)+',145 '+points+' 600,145'" fill="url(#area)"/>
            <polyline :points="points" vector-effect="non-scaling-stroke" stroke="currentColor" stroke-width="2.4" fill="none" stroke-linejoin="round"/>
          </svg>
          <small class="row split"><span>60 秒前</span><span>峰值 {{ bytes(Math.max(0,...samples)) }}/s</span><span>现在</span></small>
        </div>
      </section>
      <section class="panel stack runtime">
        <div class="row split"><h2>服务状态</h2><button class="link" @click="$emit('connect')">会话管理<ArrowUpRight/></button></div>
        <div class="row split"><span>控制会话</span><b :class="d.telegram.online ? 'good' : 'danger'">{{ d.telegram.online ? '在线' : '离线' }}</b></div>
        <div class="row split"><span>下载会话</span><b :class="{good:d.telegram.download_online}">{{ !d.telegram.dual_session ? '共用控制会话' : d.telegram.download_online ? '在线' : '离线' }}</b></div>
        <div class="row split"><span>下载引擎</span><b :class="{danger:!d.engine_ready}">{{ d.engine_mode }} · {{ d.engine_ready ? '就绪' : '未就绪' }}</b></div>
        <div class="row split"><span>tdl</span><b class="clip" :title="d.tdl_version">{{ d.tdl_version || '不可用' }}</b></div>
        <div class="row split"><span>FFmpeg</span><b class="clip" :title="d.ffmpeg_version">{{ d.ffmpeg_version || '未启用' }}</b></div>
        <small v-if="d.telegram.error" class="danger">{{ d.telegram.error }}</small>
      </section>
      <section class="panel">
        <div class="row split"><h2>最近入库</h2><RouterLink class="link" to="/tasks">查看队列<ArrowUpRight/></RouterLink></div>
        <div v-for="t in d.recent" :key="t.id" class="record">
          <Video/><div class="grow"><strong class="clip" :title="t.final_path">{{ t.final_path?.split(/[\\/]/).pop() || t.file_name || '视频 #'+t.msg_id }}</strong><small>{{ bytes(t.file_size) }} · {{ when(t.completed_at) }}</small></div>
          <span class="pill" :class="t.status">{{ statuses[t.status] || t.status }}</span>
        </div>
        <div v-if="!d.recent?.length" class="empty"><CloudDownload/>还没有下载任务<RouterLink to="/sources" class="link">添加订阅源</RouterLink></div>
      </section>
      <div class="stack">
        <section class="panel stack">
          <h2>存储空间</h2>
          <div v-for="v in d.volumes" :key="v.path" class="volume">
            <strong class="row"><HardDrive/>{{ v.path }}</strong>
            <progress :class="{low:v.warning}" :value="percent(v.total-v.free,v.total)" max="100"/>
            <small :class="{danger:v.warning}">{{ bytes(v.free) }} 可用，共 {{ bytes(v.total) }}</small>
          </div>
          <small v-if="!d.volumes?.length">设置下载目录后可查看容量。</small>
        </section>
        <section class="panel">
          <div class="row split"><h2>实际轮询延迟</h2><RouterLink class="link" to="/sources">管理<ArrowUpRight/></RouterLink></div>
          <div v-for="s in d.sources" :key="s.id" class="record">
            <span class="grow clip" :title="s.title">{{ s.title }}</span>
            <span :title="when(s.last_polled_at)">{{ !s.enabled||!s.auto_watch ? '未监听' : s.last_polled_at ? duration(s.actual_poll_lag_sec) : '待检查' }}</span>
          </div>
          <p v-if="!d.sources?.length" class="muted">还没有启用监听的订阅源。</p>
        </section>
      </div>
    </div>
  </template>
</template>
