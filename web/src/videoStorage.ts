import { dashboard } from './api'
import type { Task } from './models'

// 用挂载点的完整目录边界匹配，避免把 /vol20 当作 /vol2。
export function videoStorage(path = '', provider = '') {
  const remote = /^https:\/\//i.test(path)
  if (remote) {
    try {
      const host = new URL(path).hostname
      if (host === 'drive.google.com') provider = 'google'
      if (host === 'onedrive.live.com' || host.endsWith('.sharepoint.com')) provider = 'onedrive'
    } catch { /* 保留原始地址供用户核对。 */ }
  }
  if (remote || provider) {
    const label = provider === 'google' ? 'Google Drive' : provider === 'onedrive' ? 'OneDrive' : '网盘'
    return { label, cloud: true, direct: true, path }
  }
  const volume = dashboard.value?.storage?.filter(v => path === v.path || path.startsWith(v.path + '/'))
    .sort((a, b) => b.path.length - a.path.length)[0]
  const disk = path.match(/^\/(vol(?:ume)?\d+)(?:\/|$)/)?.[1] || path.match(/^[a-z]:/i)?.[0]
  const label = volume?.cloud ? '挂载盘 · ' + volume.path.split('/').pop()
    : disk ? 'NAS · ' + disk : path ? '本地存储' : '位置待确认'
  return { label, cloud: !!volume?.cloud, direct: false, path, volume }
}

export function taskStorage(t: Task) {
  const dest = t.destination
  return videoStorage(t.final_path || dest?.path || (dest ? '' : t.resolved_target_dir), dest?.provider)
}

export function videoName(t: Task) {
  const localName = !/^https:\/\//i.test(t.final_path) && t.final_path?.split(/[\\/]/).pop()
  return localName || t.file_name || t.caption || '视频 #' + t.msg_id
}
