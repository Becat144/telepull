export interface Page<T> { items: T[]; total: number }
export interface Auth {
  authenticated: boolean
  setup_required: boolean
  setup_allowed: boolean
  transport_secure: boolean
  platform?: 'fnos' | 'synology' | 'linux'
  edition?: 'standard' | 'lite'
  gateway_active?: boolean
  tls_enabled?: boolean
}
export interface TelegramProfile {
  display_name: string; username: string; is_premium: boolean
  premium_source: 'auto' | 'manual' | 'unknown'; primary_dc: number; dc_region: string; last_rpc_at: number
}
export interface TelegramStats {
  today_files: number; today_bytes: number; total_files: number; total_bytes: number; dialogs_count: number; flood_until: number
}
export interface Telegram {
  online: boolean; dual_session: boolean; download_online: boolean
  bound_telegram_user_id: number; proxy_url: string; proxy_has_auth?: boolean; error: string
  proxy_mode?: ProxyMode; proxy_state?: ProxyState
  profile?: TelegramProfile; stats?: TelegramStats
}
export interface ConnectionTest { error?: string; direct: boolean; proxy_ok: boolean; dc_ok: boolean; rpc_ok: boolean; rtt_ms: number }
export interface SpeedTest {
  error?: string; direct: boolean; proxy_ok: boolean; dc_ok: boolean
  rtt_ms: number; bytes: number; duration_ms: number; speed_bps: number; endpoint?: string
}
export type ProxyMode = 'direct' | 'external' | 'builtin'
export type ProxyState = 'disabled' | 'starting' | 'running' | 'switching' | 'stopping' | 'backoff' | 'failed'
export type ProxyFetchChannel = 'auto' | 'direct' | 'proxy'
export type ProxyImportFormat = 'auto' | 'uri' | 'lines' | 'base64' | 'clash_yaml'

export interface ProxyNodeSummary {
  id: string
  name: string
  protocol: string
  server: string
  port: number
  subscription_id: string
  tls_enabled: boolean
  reality_enabled: boolean
  transport_type: string
  removed_from_sub: boolean
  has_auth: boolean
  created_at: number
  updated_at: number
}
export interface ProxyNodeItem extends ProxyNodeSummary {
  active: boolean
}
export interface ProxyStatus {
  mode: ProxyMode
  revision: number
  available: boolean
  core_name: string
  core_version: string
  state: ProxyState
  generation: number
  active_leases: number
  retiring_instances: number
  restart_count: number
  started_at: number
  next_retry_at: number
  active_node_id: string
  active_node?: ProxyNodeSummary
  external_host: string
  external_url: string
  external_has_auth: boolean
  node_count: number
  subscription_count: number
  last_error_code: string
  last_error_message: string
}
export interface ProxyModePayload {
  mode: ProxyMode
  proxy_url?: string
  keep_auth?: boolean
  active_node_id?: string
  revision?: number
}
export interface ProxySpeedTestRequest {
  proxy_url?: string
  keep_auth?: boolean
  check_session?: boolean
}
export interface ProxyNodesResponse {
  items: ProxyNodeItem[]
  total: number
  active_node_id: string
  revision: number
}
export interface ProxyImportIssue {
  line: number
  code: string
  message: string
}
export interface ProxyImportRequest {
  format: ProxyImportFormat
  content: string
  revision?: number
}
export interface ProxyImportResponse {
  imported: number
  duplicates: number
  rejected: number
  issues: ProxyImportIssue[]
  nodes: ProxyNodeSummary[]
  revision: number
}
export interface ProxySelectNodeRequest {
  activate?: boolean
  revision?: number
}
export interface ProxyNodeTestResult {
  node_id: string
  core_ready: boolean
  proxy_ok: boolean
  telegram_http_ok: boolean
  dc_ok: boolean
  rpc_checked: boolean
  rpc_ok: boolean
  rtt_ms: number
  error_code: string
  error_message: string
  checked_at: number
}
export interface ProxyDeleteNodeResponse {
  ok: boolean
  deleted_id: string
  revision: number
}
export interface ProxySubscriptionView {
  id: string
  name: string
  host: string
  enabled: boolean
  fetch_mode: string
  update_interval_hour: number
  node_count: number
  last_attempt_at: number
  last_success_at: number
  last_error_code: string
}
export interface ProxySubscriptionsResponse {
  items: ProxySubscriptionView[]
  total: number
  revision: number
}
export interface ProxyCreateSubscriptionRequest {
  name: string
  url: string
  fetch_channel?: ProxyFetchChannel
  update_interval_hour?: number
  fetch_now?: boolean
}
export interface ProxyCreateSubscriptionResponse {
  subscription: ProxySubscriptionView
  fetched: boolean
  imported: number
  rejected: number
  issues: ProxyImportIssue[]
  active_node_removed: boolean
  fetch_error_code: string
  fetch_error_message: string
  revision: number
}
export interface ProxyRefreshSubscriptionRequest {
  fetch_channel?: ProxyFetchChannel
}
export interface ProxyRefreshSubscriptionResponse {
  subscription: ProxySubscriptionView
  imported: number
  rejected: number
  issues: ProxyImportIssue[]
  active_node_removed: boolean
  revision: number
}
export interface ProxyDeleteSubscriptionResponse {
  ok: boolean
  deleted_id: string
  removed_nodes: number
  revision: number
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
export interface SavedContextTagConfig {
  enabled: boolean; ttl_minutes: number; reset_tags?: string[]
}
export interface RoutingMatch {
  tags: string[]; tag_match: 'any' | 'all'; exclude_tags?: string[]; keywords?: string[]
  min_height?: number; min_duration_sec?: number; min_size_mb?: number
}
export interface RoutingTarget {
  target_dir?: string; category_subdir?: string; no_subdir?: boolean
  media_mode?: string; naming_template?: string; priority?: number
  nfo_genres?: string[]; extra_nfo_tags?: string[]
}
export interface RoutingRule {
  id?: string; name: string; enabled?: boolean; action?: 'download' | 'skip'
  match: RoutingMatch; target: RoutingTarget
}
export interface RoutingConfig {
  routing_mode: 'inherit_global' | 'append_global' | 'custom_only'
  tag_ingest_mode: 'all' | 'whitelist_only'
  exclude_tags?: string[]
  multi_match_policy: 'first_match' | 'hardlink_all'
  fallback_mode: 'uncategorized' | 'primary_tag' | 'none'
  uncategorized_dir: string
  saved_context_tag: SavedContextTagConfig
  rules: RoutingRule[]
}
export interface DiscoveredTag {
  tag: string; video_count: number; message_count: number; total_bytes?: number; sample_titles?: string[]
}
export interface PreviewBucket {
  category: string; target_dir: string; count: number; bytes: number; sample_paths?: string[]
}
export interface RoutingPreview {
  scanned: number; matched: number; bytes: number
  skipped: Record<string, number>; buckets: PreviewBucket[]; sample_paths?: string[]
}
export interface ContextTagState {
  tags: string[]; anchor_msg_id: number; anchor_date: number; expires_at: number
}
export interface ReorgRuleStat {
  rule_name: string
  category?: string
  action: string
  matched: number
  renamed: number
  refreshed: number
  unchanged: number
  skipped: number
  conflicts?: number
}
export interface ReorgItemRecord {
  task_id: number
  source_id: number
  source_title?: string
  msg_id: number
  file_name?: string
  status: 'renamed' | 'refreshed' | 'unchanged' | 'skipped' | 'conflict'
  rule_name?: string
  matched_tags?: string[]
  effective_tags?: string[]
  category?: string
  media_mode?: string
  old_path?: string
  new_path?: string
  reason?: string
  metadata_updated?: boolean
  nfo_refreshed?: boolean
}
export interface ReorgSummary {
  total: number
  renamed: number
  refreshed: number
  unchanged: number
  skipped: number
  conflicts?: number
  dry_run: boolean
  plan_hash?: string
  truncated?: boolean
  rule_stats?: ReorgRuleStat[]
  items?: ReorgItemRecord[]
  notes?: string[]
}
export interface Settings {
  limit: number; threads: number; min_free_mb: number; default_target: string
  media_mode: string; naming_template: string; rule: Rule
  categories: CategoryConfig; routing: RoutingConfig
  stall_timeout_sec: number; large_file_mb: number
  ffmpeg_path: string; frame_ancestors: string[]
}
export interface Dialog { peer_key: string; peer_type: string; title: string; username: string }
export interface Source extends Dialog {
  id: number; enabled: boolean; auto_watch: boolean; poll_interval_sec: number; target_dir: string
  media_mode: string; naming_template: string; filter_rules: Partial<Rule>; routing?: RoutingConfig
  context_tag?: ContextTagState
  last_polled_at: number | null; actual_poll_lag_sec: number; last_seen_msg_id: number
}
export interface Preview {
  scanned: number; matched: number; bytes: number; skipped: Record<string, number>; upper_bound_msg_id: number
  from_id?: number; sampled?: boolean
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
  destination?: { path?: string; provider?: string; account?: string; issue?: string }
  duration_sec?: number; width?: number; height?: number; mime_type?: string
  id: number; source_id: number; peer_key: string; msg_id: number; status: string; file_name: string; caption: string
  file_size: number; downloaded_bytes: number; final_path: string; pause_reason: string; error_code: string
  error_msg: string; retry_count: number; stall_retry_count?: number; priority?: number
  redownload_strategy?: string; replaces_task_id?: number | null; superseded_by_task_id?: number | null
  matched_rule_name?: string; matched_tags_json?: string
  resolved_target_dir?: string; resolved_media_mode?: string; resolved_category?: string
  created_at: number; completed_at: number | null; poster_generated: boolean; nfo_generated: boolean
  asset_warning?: string; media_refresh_state?: 'none' | 'pending' | 'sent' | 'failed'
  media_refresh_error?: string; media_refreshed_at?: number | null
}
export interface QuickLinkItem {
  destination?: Task['destination']
  peer_key: string; channel_title: string; msg_id: number; grouped_id: number; part_index: number; part_total: number
  title: string; file_name: string; file_size: number; duration_sec: number; width: number; height: number
  tags: string[]; matched_category: string; resolved_target: string; resolved_mode: string; already_exists: boolean
}
export interface QuickLinkEntryResult {
  raw_link: string
  status: 'ready' | 'duplicate' | 'no_video' | 'no_access' | 'invalid'
  error_code?: string
  reason?: string
  items?: QuickLinkItem[]
}
export interface OnboardingState {
  proxy_ok: boolean
  telegram_online: boolean
  target_dir: string
  target_writable: boolean
  has_completed_task: boolean
}
export interface HealthComponent {
  status: 'ok' | 'degraded' | 'down'
  detail: string
}
export interface QuickTokenStatus {
  enabled: boolean; hint: string; updated_at?: number; plain_secret?: string
}
export interface NotificationConfig {
  enabled: boolean; telegram_enabled: boolean; telegram_bot_token?: string; telegram_has_token?: boolean
  telegram_chat_id: string; telegram_use_proxy: boolean
  webhook_enabled: boolean; webhook_provider: 'generic' | 'feishu' | 'wecom' | 'bark'
  webhook_url?: string; webhook_has_url?: boolean
  media_refresh_enabled: boolean; media_refresh_url?: string; media_refresh_has_url?: boolean
  batch_window_sec: number; events: string[]
}
export interface Dashboard {
  version: string; disk_paused: number; download_paused?: boolean; download_pausing?: boolean; download_resume_at?: number
  engine_mode: string; engine_ready: boolean; tdl_version: string; ffmpeg_version: string; telegram: Telegram
  counts: Record<string, number>; speed_bps: number; flood_until: number
  volumes: { path: string; free: number; total: number; warning: boolean }[]
  storage?: (Dashboard['volumes'][number] & { cloud: boolean; state: '' | 'unknown' | 'error' })[] | null
  recent: Task[]
  sources: Pick<Source, 'id' | 'title' | 'enabled' | 'auto_watch' | 'actual_poll_lag_sec' | 'last_polled_at'>[]
  source_titles?: Record<string, string>
  onboarding?: OnboardingState
  components?: Record<'engine' | 'proxy' | 'telegram' | 'storage' | 'queue', HealthComponent>
}
export interface FileRecord {
  id: number; peer_key: string; msg_id: number; file_size: number; final_path: string; created_at: number
  matched_rule_name?: string; resolved_category?: string; matched_tags_json?: string
}
export interface Log { id: number; level: string; category: string; message: string; detail_json: string; created_at: number }
export interface DirectoryItem { name: string; path: string; authorized?: boolean; writable?: boolean }
export interface Directory { path: string; parent: string; items: DirectoryItem[] }

export function defaultRoutingConfig(global = false): RoutingConfig {
  return {
    routing_mode: global ? 'custom_only' : 'inherit_global',
    tag_ingest_mode: 'all',
    exclude_tags: [],
    multi_match_policy: 'first_match',
    fallback_mode: 'none',
    uncategorized_dir: '未分类',
    saved_context_tag: { enabled: false, ttl_minutes: 10, reset_tags: ['结束', '重置', 'clear'] },
    rules: [],
  }
}

export const layouts: Record<string, string> = { tvshow: '频道剧集', movie: '独立影片', flat: '平铺视频' }
export const modes: Record<string, string> = { recent_n: '最近消息', date_range: '日期范围', msg_id_range: '消息 ID 范围', all: '全部历史' }
export const statuses: Record<string, string> = {
  pending: '等待中', downloading: '下载中', moving: '归档中', paused: '已暂停', failed: '已失败',
  completed: '已完成', cancelled: '已取消', running: '扫描中', backpressure: '等待队列空位'
}
export const reasons: Record<string, string> = {
  user: '用户暂停', disk_low: '系统暂停 · 磁盘空间不足', storage_unavailable: '系统暂停 · 存储不可用',
  account_mismatch: '系统暂停 · 账号不匹配', auth_expired: '系统暂停 · 授权已过期',
  not_video: '非视频', animated: '动图', too_small: '文件过小', too_large: '文件过大', too_short: '时长过短',
  too_long: '时长过长', low_resolution: '分辨率过低', excluded_keyword: '命中排除词', excluded_regex: '命中正则',
  missing_keyword: '缺少关键词', invalid_regex: '正则无效', duplicate: '重复文件',
  excluded_tag: '命中黑名单 #标签', tag_not_matched: '未命中 #标签 白名单', rule_skip: '命中跳过规则'
}
