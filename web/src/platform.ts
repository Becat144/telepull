// 平台文案与特征集中封装：让所有组件根据当前部署平台（auth.platform）动态切换
// 飞牛专属文案与通用文案，避免在 Docker / Windows / macOS 等平台上直出"飞牛"字样。
import { computed } from 'vue'
import type { Auth, Platform } from './models'
import { auth } from './api'

/** 各平台的展示徽标名称 */
export function platformBadge(p?: Platform) {
  switch (p) {
    case 'fnos': return '飞牛 fnOS'
    case 'synology': return '群晖 DSM 7'
    case 'docker': return 'Docker 容器'
    case 'windows': return 'Windows 桌面版'
    case 'darwin': return 'macOS 桌面版'
    case 'linux': return 'Linux 原生服务'
    default: return 'Linux 原生服务'
  }
}

/** 是否为 Wails 桌面壳环境（拥有原生目录对话框 / 托盘等能力） */
export function isDesktopPlatform(a?: Auth | null) {
  return Boolean(a?.desktop)
}

/** 是否为飞牛 fnOS 原生套件环境 */
export function isFnOS(p?: Platform) {
  return p === 'fnos'
}

/** 媒体库联动文案：fnos 显示飞牛影视，其他平台显示通用媒体库说明 */
export function mediaServerLabel(p?: Platform) {
  return isFnOS(p) ? '飞牛影视' : '本地媒体库（Emby / Jellyfin / Plex）'
}

/** 布局适配的媒体库名称（fnos 用飞牛影视，其他平台用媒体服务器统称） */
export function mediaLibraryName(p?: Platform) {
  return isFnOS(p) ? '飞牛影视' : 'Emby / Jellyfin / Plex'
}

/** 各平台的路径示例占位符 */
export function examplePath(p?: Platform, kind: 'download' | 'trash' | 'backup' | 'tdata' = 'download') {
  switch (p) {
    case 'windows':
      return kind === 'download' ? 'D:\\Videos\\TelePull'
        : kind === 'trash' ? 'D:\\Videos\\@telepull-trash'
        : kind === 'backup' ? 'D:\\Backups\\telepull-backup.json'
        : 'C:\\Users\\你的用户名\\AppData\\Roaming\\Telegram Desktop\\tdata'
    case 'darwin':
      return kind === 'download' ? '/Users/你的用户名/Movies/TelePull'
        : kind === 'trash' ? '/Users/你的用户名/Movies/@telepull-trash'
        : kind === 'backup' ? '/Users/你的用户名/Downloads/telepull-backup.json'
        : '/Users/你的用户名/Library/Application Support/Telegram Desktop/tdata'
    case 'docker':
      return kind === 'download' ? '/downloads'
        : kind === 'trash' ? '/downloads/@telepull-trash'
        : kind === 'backup' ? '/data/backups'
        : '/downloads/tdata'
    case 'synology':
      return kind === 'download' ? '/volume1/video/TelePull'
        : kind === 'trash' ? '/volume1/video/@telepull-trash'
        : kind === 'backup' ? '/volume1/telepull/telepull-backup.json'
        : '/volume1/homes/你的用户名/tdata'
    default: // fnos / linux 保持原有 /vol1 示例
      return kind === 'download' ? '/vol1/1000/Downloads/TelePull'
        : kind === 'trash' ? '/vol1/@tg-downloader-trash'
        : kind === 'backup' ? '/vol1/telepull/telepull-backup.json'
        : '/vol1/@appdata/Telegram Desktop/tdata'
  }
}

/** 忘记密码时的重置命令提示 */
export function resetPasswordCommand(p?: Platform) {
  if (p === 'docker') return 'docker exec -it telepull tg-fnos-dl reset-password'
  if (p === 'windows' || p === 'darwin') return 'TelePull CLI: tg-fnos-dl reset-password'
  return 'tg-fnos-dl reset-password'
}

/** 目录授权 / 权限指引文案 */
export function folderPermissionHint(p?: Platform, desktop?: boolean) {
  if (desktop) return '点击「选择本地文件夹」通过系统对话框授权新目录，即可安全读写该文件夹。'
  if (p === 'docker') {
    return '请在 docker-compose.yml 的 volumes 中挂载宿主机目录，并确保 PUID/PGID 对该目录有读写权限，同时加入 TRIM_DATA_SHARE_PATHS。'
  }
  if (p === 'synology') {
    return '请在群晖「控制面板 → 共享文件夹 → 权限 → 系统内部帐号」中授予应用读写权限。'
  }
  if (p === 'fnos') {
    return '当前无写入权限，请在飞牛「应用权限 → 共享文件夹」中授予 TelePull 应用读写权限。'
  }
  return '请确认服务运行账户对该目录拥有读写权限（可通过 chmod / chown 调整挂载目录属主）。'
}

/** 不可写目录的简短提示（目录按钮 title 等紧凑场景） */
export function folderNotWritableHint(p?: Platform, desktop?: boolean) {
  if (desktop) return '当前无写入权限，可通过「选择本地文件夹」重新授权'
  if (p === 'docker') return '当前无写入权限，请检查 volumes 挂载与 PUID/PGID 权限'
  if (p === 'synology') return '当前无写入权限，请在群晖共享文件夹权限中授予读写权限'
  if (p === 'fnos') return '当前无写入权限，请在飞牛应用文件夹权限中授予读写权限'
  return '当前无写入权限，请检查目录属主与权限'
}

/** 目录选择框的 placeholder */
export function dirPlaceholder(_p?: Platform, desktop?: boolean) {
  if (desktop) return '点击「选择本地文件夹」授权，或输入已授权目录路径'
  return '请选择已授权的共享目录'
}

/** 顶层共享/授权目录徽标：按可写性与授权状态区分（恢复飞牛授权目录 vs 共享目录视觉区分） */
export function rootBadge(
  p?: Platform,
  desktop?: boolean,
  dir?: { writable?: boolean; authorized?: boolean },
) {
  if (dir?.writable === false) return '不可写'
  if (dir?.authorized || desktop) return '已授权'
  return isFnOS(p) ? '共享目录' : '已授权'
}

/** 页面眉标：fnos 用"飞牛应用"，其他平台统一 TelePull */
export function appEyebrow(p?: Platform) {
  return isFnOS(p) ? '飞牛应用' : 'TelePull'
}

/** 是否处于本机回环访问（明文 HTTP 无需风险确认） */
export function isLoopbackHost() {
  return location.hostname === '127.0.0.1' || location.hostname === 'localhost'
}

// ===================== 响应式便捷组合（供组件直接使用） =====================

/** 当前平台（未返回时回退 linux，而非硬编码 fnos） */
export const currentPlatform = computed<Platform>(() => auth.value?.platform || 'linux')

/** 当前是否桌面壳 */
export const isDesktop = computed(() => isDesktopPlatform(auth.value))

/** 当前是否飞牛 fnOS */
export const isFnos = computed(() => isFnOS(currentPlatform.value))

/** 当前媒体库文案 */
export const currentMediaServerLabel = computed(() => mediaServerLabel(currentPlatform.value))

/** 当前媒体库名称（布局提示等） */
export const currentMediaLibraryName = computed(() => mediaLibraryName(currentPlatform.value))

/** 当前平台徽标 */
export const currentPlatformBadge = computed(() => platformBadge(currentPlatform.value))
