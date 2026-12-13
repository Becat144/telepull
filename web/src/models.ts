export interface Page<T> { items: T[]; total: number }
export interface Auth { authenticated: boolean; setup_required: boolean; setup_allowed: boolean; transport_secure: boolean }
export interface Telegram {
  online: boolean; dual_session: boolean; download_online: boolean
  bound_telegram_user_id: number; proxy_url: string; proxy_has_auth?: boolean; error: string
}
export interface ConnectionTest { error?:string; direct: boolean; proxy_ok: boolean; dc_ok: boolean; rpc_ok: boolean; rtt_ms: number }
export interface SpeedTest {
  error?: string; direct: boolean; proxy_ok: boolean; dc_ok: boolean
  rtt_ms: number; bytes: number; duration_ms: number; speed_bps: number; endpoint?: string
}
export interface Rule {
  allow_animated: boolean; min_size_mb: number; max_size_mb: number; min_height: number
  min_duration_sec: number; max_duration_sec: number; exclude_regex: string
  exclude_keywords: string[]; include_keywords: string[]
}
export interface CategoryRule {
  name: string; tags: string[]; keywords?: string[]
}
export interface CategoryConfig {
  enabled: boolean; fallback_mode: string; uncategorized: string; rules: CategoryRule[]
}
export interface ReorgSummary {
  renamed: number; refreshed: number; skipped: number; notes?: string[]
}
export interface Settings {
  limit: number; threads: number; min_free_mb: number; default_target: string
  media_mode: string; naming_template: string; rule: Rule; categories: CategoryConfig; ffmpeg_path: string; frame_ancestors: string[]
}
export interface Dialog { peer_key: string; peer_type: string; title: string; username: string }
export interface Source extends Dialog {
  id: number; enabled: boolean; auto_watch: boolean; poll_interval_sec: number; target_dir: string
  media_mode: string; naming_template: string; filter_rules: Partial<Rule>
  last_polled_at: number | null; actual_poll_lag_sec: number; last_seen_msg_id: number
}
export interface Preview {
  scanned: number; matched: number; bytes: number; skipped: Record<string, number>; upper_bound_msg_id: number
}
export interface Scan {
  id: number; source_id: number; mode: string; status: string; scanned_count: number; matched_count: number
  skipped_count: number; skipped: Record<string, number>; error_msg: string; created_at: number
  progress: number; upper_bound_msg_id: number; cursor_msg_id: number
}
export interface Progress {
  task_id: number; status: string; downloaded_bytes: number; file_size: number; speed_bps: number; eta_sec: number
}
export interface Task extends Partial<Progress> {
  id: number; source_id: number; peer_key: string; msg_id: number; status: string; file_name: string; caption: string
  file_size: number; downloaded_bytes: number; final_path: string; pause_reason: string; error_code: string
  error_msg: string; retry_count: number; created_at: number; completed_at: number | null; poster_generated: boolean; nfo_generated: boolean
}
export interface Dashboard {
  version:string; disk_paused:number
  engine_mode: string; engine_ready: boolean; tdl_version: string; ffmpeg_version: string; telegram: Telegram
  counts: Record<string, number>; speed_bps: number; flood_until: number
  volumes: {path: string; free: number; total: number; warning: boolean}[]
  recent: Task[]; sources: Pick<Source,'id'|'title'|'enabled'|'auto_watch'|'actual_poll_lag_sec'|'last_polled_at'>[]
}
export interface FileRecord { id: number; peer_key: string; msg_id: number; file_size: number; final_path: string; created_at: number }
export interface Log { id: number; level: string; category: string; message: string; detail_json: string; created_at: number }
export interface Directory { path: string; parent: string; items: {name: string; path: string}[] }
export const layouts: Record<string,string> = { tvshow:'频道剧集', movie:'独立影片', flat:'平铺视频' }
export const modes: Record<string,string> = { recent_n:'最近消息', date_range:'日期范围', msg_id_range:'消息 ID 范围', all:'全部历史' }
export const statuses: Record<string,string> = {
  pending:'等待中', downloading:'下载中', moving:'归档中', paused:'已暂停', failed:'失败',
  completed:'已完成', cancelled:'已取消', running:'扫描中', backpressure:'等待队列空位'
}
export const reasons: Record<string,string> = {
  user:'用户暂停', disk_low:'系统暂停 · 磁盘空间不足', storage_unavailable:'系统暂停 · 存储不可用',
  account_mismatch:'系统暂停 · 账号不匹配', auth_expired:'系统暂停 · 授权已过期',
  not_video:'非视频', animated:'动图', too_small:'文件过小', too_large:'文件过大', too_short:'时长过短',
  too_long:'时长过长', low_resolution:'分辨率过低', excluded_keyword:'命中排除词', excluded_regex:'命中正则',
  missing_keyword:'缺少关键词', invalid_regex:'正则无效', duplicate:'重复文件'
}
