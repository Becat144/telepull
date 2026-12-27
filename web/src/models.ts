export interface Page<T> { items: T[]; total: number }
export type Platform = 'fnos' | 'synology' | 'linux' | 'docker' | 'windows' | 'darwin'
export interface Auth {
  authenticated: boolean
  setup_required: boolean
  setup_allowed: boolean
  transport_secure: boolean
  platform?: Platform
  desktop?: boolean
  loopback_local?: boolean
  edition?: 'standard' | 'lite'
  gateway_active?: boolean
  tls_enabled?: boolean
  // 非本机回环首次初始化 Docker/CLI 服务时为 true，需要输入容器日志中的一次性初始化令牌
  setup_token_required?: boolean
  // 桌面端处于首启随机口令免密自动登录态时为 true，设置自定义密码锁后变为 false
  desktop_auto_login?: boolean
}
export type DesktopCloseAction = 'hide' | 'quit'
export interface DesktopState {
  desktop: boolean
  platform: Platform
  close_action: DesktopCloseAction
  dynamic_roots: string[]
  default_root: string
  // Windows 托盘可用时为 true；macOS 暂未启用系统托盘时为 false（未返回时按可用处理）
  tray_available?: boolean
  // 桌面端当前处于首启随机口令免密自动登录态
  auto_login?: boolean
}
export interface DesktopPickDirResult {
  canceled: boolean
  path?: string
  authorized?: boolean
  writable?: boolean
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
  orientation?: '' | 'all' | 'landscape' | 'portrait' | 'square'
  ratio_min?: number; ratio_max?: number; unknown_dimensions?: '' | 'allow' | 'skip'
  allowed_codecs?: string[]; unknown_codec?: '' | 'allow' | 'skip' | 'probe_after_download'
  extensions_allow?: string[]; extensions_deny?: string[]; missing_extension?: '' | 'allow' | 'skip'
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
  scope?: SourceScope; ad_policy?: AdPolicy; health?: SourceHealthView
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
  manual_rank?: number; intake_id?: string; codec_hint?: string; pool_id?: number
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
  queue_estimate?: QueueEstimate; adaptive_concurrency?: AdaptiveConcurrencyConfig; schedule_effective?: EffectiveSchedule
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
  excluded_tag: '命中黑名单 #标签', tag_not_matched: '未命中 #标签 白名单', rule_skip: '命中跳过规则',
  codec_review: '编码复核中', network_error: '网络异常暂停', orientation_mismatch: '画面方向不符',
  unknown_dimensions: '画面尺寸未知', codec_mismatch: '视频编码不符', unknown_codec: '视频编码未知',
  extension_filtered: '文件格式已过滤', missing_extension: '缺少文件扩展名', topic_mismatch: '话题不匹配',
  sender_filtered: '发送人已过滤', ad_filtered: '广告内容已过滤', ad_review: '疑似广告待复核',
  quota_exceeded: '超出每日下载额度', schedule_paused: '时段计划暂停'
}

// ===================== 50 项功能统一契约类型 =====================

/** 通用异步长任务作业 */
export interface Job {
  id: string
  account_id: string
  kind: string
  state: string
  progress: number
  cursor: string
  result?: unknown
  error_code: string
  error_msg: string
  created_at: number
  updated_at: number
}

/** #01 分时段下载 */
export type ScheduleMode = 'full' | 'limited' | 'paused'
export interface ScheduleSlot {
  weekday: number
  start_min: number
  end_min: number
  mode: ScheduleMode
  limit?: number
  max_bps?: number
}
export interface ScheduleConfig {
  enabled: boolean
  timezone: string
  slots: ScheduleSlot[]
}
export interface EffectiveSchedule {
  timezone: string
  now_local: string
  mode: ScheduleMode
  effective_limit: number
  effective_bps: number
  next_change_at: number | null
  pause_reason: string
  manual_paused: boolean
}

/** #02 下载速度限制 */
export interface BandwidthStatus {
  account_max_bps?: number
  global_max_bps: number
  effective_bps?: number
  schedule_bps?: number
  active?: boolean
  active_connections?: number
}

/** #03 / #04 任务排序 */
export type QueueOrderMode = 'fifo' | 'small_first' | 'large_first' | 'msg_newest' | 'msg_oldest' | 'manual'
export interface QueueOrderConfig {
  mode: QueueOrderMode
  revision: number
  starvation_guard: boolean
}

/** #05 剩余时间预估 */
export interface QueueEstimate {
  remaining_bytes: number
  unknown_size_count: number
  pending_count: number
  downloading_count: number
  moving_count: number
  smooth_bps: number
  eta_sec: number | null
  finish_at: number | null
  status_reason: string
}

/** #06 任务分组 */
export interface TaskGroupSummary {
  group_key: string
  label: string
  total_count: number
  pending_count: number
  downloading_count: number
  failed_count: number
  completed_count: number
  total_bytes: number
  downloaded_bytes: number
}

/** #08 每日下载额度 */
export interface QuotaConfig {
  enabled: boolean
  max_files_per_day: number
  max_bytes_per_day: number
}
export interface QuotaUsage {
  enabled: boolean
  day: string
  max_files: number
  max_bytes: number
  settled_files: number
  settled_bytes: number
  reserved_files: number
  reserved_bytes: number
  remaining_files: number | null
  remaining_bytes: number | null
  oversized_skipped: number
  next_reset_at: number
}

/** #09 任务导入导出 */
export interface TaskImportPreviewItem {
  line?: number
  url?: string
  peer_key?: string
  msg_id?: number
  priority?: number
  category?: string
  status?: 'valid' | 'duplicate' | 'invalid' | 'ready' | string
  state?: 'valid' | 'duplicate' | 'invalid' | 'ready' | string
  error?: string
  reason?: string
}

/** #10 下载完成后动作 */
export type CompletionTrigger = 'all_succeeded' | 'all_terminal'
export type CompletionActionKind = 'notify_summary' | 'pause_claiming' | 'reorg_preview' | 'refresh_media'
export interface CompletionActionRule {
  id: string
  scope: 'current_active' | 'group' | string
  group_by?: string
  group_key?: string
  task_ids?: number[]
  trigger: CompletionTrigger
  actions: CompletionActionKind[]
  revision: number
  state?: string
  created_at?: number
  updated_at?: number
}

/** #43 智能并发调节 */
export interface AdaptiveConcurrencyConfig {
  enabled: boolean
  min_limit: number
  max_limit: number
  current_limit: number
  next_recommended: number
  reason: string
  next_evaluation_at: number
}

/** #46 配置备份与恢复 */
export interface ConfigRestorePreview {
  plan_id: string
  revision: number
  valid: boolean
  unmapped_paths: string[]
  matched_sources: Record<string, unknown>[]
  warnings: string[]
  requires_reauth: string[]
}

/** #47 下载数据统计 */
export interface StatsBucketPoint {
  bucket_start?: number
  start?: number
  date?: string
  label?: string
  ingested_files: number
  ingested_bytes: number
  transfer_download_bytes: number
  transfer_upload_bytes: number
  success_count: number
  fail_count: number
  success_rate: number
  avg_bps: number
}
export interface SourceStatRank {
  source_id: number
  title?: string
  source_title?: string
  ingested_files: number
  ingested_bytes: number
  success_count?: number
  fail_count?: number
  bytes?: number
  files?: number
}
export interface StatsResponse {
  bucket: string
  from: number
  to: number
  coverage_start: number
  summary: {
    ingested_files: number
    ingested_bytes: number
    transfer_download_bytes: number
    transfer_upload_bytes: number
    success_count: number
    fail_count: number
    success_rate: number
    avg_bps: number
  }
  series: StatsBucketPoint[]
  top_sources: SourceStatRank[]
}

/** #48 下载日报与周报 */
export interface ReportScheduleConfig {
  enabled: boolean
  daily_enabled: boolean
  weekly_enabled: boolean
  send_hour: number
  send_minute: number
  timezone: string
  channels: string[]
  send_empty: boolean
  include_source_names: boolean
}

/** #07 下载前文件选择 */
export interface SelectionPlanItem {
  id: string
  item_key?: string
  candidate_id?: number
  peer_key?: string
  msg_id: number
  grouped_id?: number
  title?: string
  file_name: string
  caption?: string
  caption_excerpt?: string
  file_size: number
  duration_sec?: number
  width?: number
  height?: number
  msg_date?: number
  action?: 'download' | 'skip' | 'duplicate' | string
  decision?: string
  matched?: boolean
  reason?: string
  skip_reason?: string
  rule_rev?: number
  target_dir?: string
  selected: boolean
  already_downloaded?: boolean
  stale?: boolean
  tags?: string[]
}

/** #11 / #12 话题与发送人范围 */
export interface SourceScope {
  topic_ids: number[]
  include_general: boolean
  unknown_topic_policy: 'allow' | 'skip'
  allow_senders: string[]
  deny_senders: string[]
  admins_only: boolean
}
export interface SenderSummary {
  sender_key: string
  sender_kind: string
  sender_id: number | string
  display_name: string
  message_count: number
  is_admin: boolean
}

/** #13 评论区视频下载 */
export interface ReplyConfig {
  enabled: boolean
  max_posts: number
  lookback_days: number
  budget_per_round: number
  watches?: Record<string, unknown>[]
}

/** #14 / #15 频道资源浏览与联合搜索 */
export interface CatalogItemView {
  id: number
  source_id: number
  source_title?: string
  peer_key: string
  msg_id: number
  grouped_id?: number
  msg_date: number
  caption_excerpt?: string
  caption?: string
  file_name: string
  size?: number
  file_size?: number
  duration?: number
  duration_sec?: number
  width?: number
  height?: number
  revision?: number
  expires_at?: number
  downloaded?: boolean
  task_id?: number
  asset_id?: number
  cover_task_id?: number
  decision?: string
  reason?: string
  tags?: string[]
  has_cover?: boolean
  link?: string
  message_link?: string
}

/** #16 消息编辑追踪 */
export interface MessageRevisionView {
  id: number
  source_id?: number
  peer_key: string
  msg_id: number
  revision: number
  edit_date?: number
  created_at?: number
  document_id?: string
  file_name?: string
  old_caption?: string
  new_caption?: string
  caption_excerpt?: string
  change_kind?: string
  kind?: string
  status: string
  decision?: Record<string, unknown> | string
  task_id?: number
}

/** #17 收藏夹指令增强 */
export interface SavedCommandReceipt {
  id?: number | string
  msg_id?: number
  command?: string
  text?: string
  state?: string
  status?: string
  ok?: boolean
  message?: string
  error?: string
  created_at?: number
  at?: number
}
export interface SavedCommandsConfig {
  enabled: boolean
  allow_pause: boolean
  allow_resume: boolean
  allow_status: boolean
  min_msg_id: number
  recent_receipts: SavedCommandReceipt[]
}

/** #18 Telegram Bot 遥控 */
export interface BotRemoteStatus {
  enabled: boolean
  has_token: boolean
  allowed_user_ids: number[]
  allow_write: boolean
  profile_binding: string
  running: boolean
  webhook_conflict: boolean
  last_error: string
  bot_username: string
  recent_receipts: SavedCommandReceipt[]
}

/** #19 频道批量订阅 */
export interface SourceImportPreviewItem {
  peer_key: string
  title?: string
  username?: string
  peer_type?: string
  target_dir?: string
  resolved_target_dir?: string
  status?: string
  action?: 'create' | 'update' | 'skip' | 'error' | string
  existing_source_id?: number
  exists?: boolean
  error?: string
  reason?: string
  valid?: boolean
}

/** #20 失效订阅检测 */
export interface SourceHealthView {
  source_id: number
  state: 'healthy' | 'unreachable' | 'permission_pending' | 'dead'
  last_ok: number | null
  reason: string
  consecutive: number
  next_check: number | null
}

/** #28 已跳过视频列表 */
export interface SkipEventView {
  id: number
  source_id: number
  source_title?: string
  peer_key: string
  msg_id: number
  file_name?: string
  title?: string
  caption_excerpt?: string
  reason: string
  rule_rev?: number
  rule_id?: string
  first_at?: number
  last_at: number
  count: number
  details?: Record<string, unknown> | string
  size?: number
  duration_sec?: number
  width?: number
  height?: number
}

/** #29 自定义规则模板 */
export interface RuleTemplate {
  id: number
  name: string
  version?: number
  filter_rules: Partial<Rule> & Record<string, unknown>
  routing?: Partial<RoutingConfig> | Record<string, unknown>
  priority?: number
  created_at?: number
  updated_at: number
}

/** #30 智能广告过滤 */
export type AdPolicyMode = 'disabled' | 'observe' | 'review' | 'skip'
export interface AdPolicy {
  mode: AdPolicyMode
  threshold: number
  promo_keywords: string[]
  trusted_domains: string[]
  trusted_senders: string[]
}

/** #21 文件哈希去重 */
export interface DedupPolicy {
  mode: 'notify_only' | 'hardlink'
  cross_account_summary: boolean
}

/** #22 / #23 / #27 重复文件与高清保留策略 */
export interface QualityPolicy {
  preferred_height: number
  preferred_codecs: string[]
  required_languages: string[]
  require_subtitle: boolean
  auto_recycle_confirmed: boolean
}
export interface DuplicateAssetItem {
  id: number
  asset_id?: number
  file_name?: string
  path?: string
  file_path?: string
  size?: number
  file_size?: number
  width?: number
  height?: number
  duration_sec?: number
  codec?: string
  codecs?: string[]
  languages?: string[]
  audio_languages?: string[]
  subtitle_languages?: string[]
  has_subtitle?: boolean
  protected?: boolean
  favorite?: boolean
  hardlink_count?: number
  links?: number
  inode?: number | string
  device?: number | string
  sha256?: string
  hash?: string
  similarity?: number
  source_id?: number
  peer_key?: string
  msg_id?: number
  state?: string
  missing?: boolean
}
export interface DuplicateGroupView {
  id?: string
  group_id: string
  kind: 'exact' | 'similar' | 'hardlink' | string
  preferred_asset_id?: number
  recommended_asset_id?: number
  explanation?: string
  reason?: string
  logical_bytes?: number
  physical_bytes?: number
  reclaimable_bytes?: number
  asset_count?: number
  assets?: DuplicateAssetItem[]
  candidates?: DuplicateAssetItem[]
}

/** #31 / #32 / #33 媒体库资产与详情 */
export interface AssetCardView {
  id: number
  task_id?: number
  source_id?: number
  source_title?: string
  kind?: 'telegram' | 'external' | string
  state?: string
  file_name: string
  title?: string
  caption?: string
  final_path?: string
  path?: string
  size?: number
  file_size?: number
  duration_sec?: number
  width?: number
  height?: number
  codec?: string
  mime_type?: string
  created_at?: number
  completed_at?: number
  favorite?: boolean
  protected?: boolean
  poster_generated?: boolean
  has_cover?: boolean
  cover_url?: string
  stream_url?: string
  peer_key?: string
  msg_id?: number
  sha256?: string
}
export interface MediaProbeStream {
  index: number
  codec_type: 'video' | 'audio' | 'subtitle' | string
  codec_name?: string
  width?: number
  height?: number
  r_frame_rate?: string
  avg_frame_rate?: string
  pix_fmt?: string
  profile?: string
  bit_rate?: number
  channels?: number
  sample_rate?: number
  language?: string
  title?: string
  tags?: Record<string, string>
  [key: string]: unknown
}
export interface MediaProbeView {
  status: string
  format?: string
  format_name?: string
  format_long_name?: string
  duration_ms?: number
  duration_sec?: number
  bit_rate?: number
  size?: number
  streams?: MediaProbeStream[]
  probe_version?: number | string
  file_version?: string | number
  error?: string
  probed_at?: number
  video?: MediaProbeStream
  audio?: MediaProbeStream[]
}
export interface StoryboardFrame {
  index: number
  timestamp_sec: number
}
export interface StoryboardView {
  status: string
  image_url: string
  frames: StoryboardFrame[]
}

/** #35 自动转码 */
export type TranscodePreset = 'remux' | 'h264_compat' | 'hevc_save'
export interface TranscodePolicy {
  enabled: boolean
  preset: TranscodePreset
  schedule_only: boolean
  allow_sw_fallback: boolean
  keep_original: boolean
}

/** #36 字幕自动关联 */
export interface SubtitleCandidateView {
  id: number
  candidate_id?: number
  peer_key?: string
  msg_id?: number
  grouped_id?: number
  reply_to?: number
  stem?: string
  file_name?: string
  lang?: string
  language?: string
  ext?: string
  size?: number
  score?: number
  match_score?: number
  match_basis?: string
  reason?: string
  local_path?: string
  downloaded?: boolean
  attached?: boolean
  expires_at?: number
}

/** #32 资产详情（卡片摘要 + 来源/实测/衍生/字幕） */
export interface AssetDerivativeView {
  id: number
  kind: string
  preset?: string
  relative_path?: string
  path?: string
  size?: number
  status?: string
  created_at?: number
  metadata?: Record<string, unknown>
}
export interface AssetDetailView extends AssetCardView {
  source?: Record<string, unknown> | null
  telegram_link?: string
  message_link?: string
  link?: string
  probe?: MediaProbeView | null
  derivatives?: AssetDerivativeView[]
  subtitles?: SubtitleCandidateView[]
  tasks?: Task[]
}

/** #37 多存储池自动分配 */
export interface StoragePoolMember {
  id?: number
  pool_id?: number
  root_id?: string | number
  path?: string
  root?: string
  subdir?: string
  weight?: number
  reserve_bytes: number
  mount_fingerprint?: string
  free_bytes?: number
  total_bytes?: number
  available_bytes?: number
  reserved_bytes?: number
  usable_bytes?: number
  enabled?: boolean
  online?: boolean
  writable?: boolean
  reason?: string
  selected?: boolean
  [key: string]: unknown
}
export interface StoragePoolView {
  id: number
  name: string
  enabled?: boolean
  strategy?: 'ordered' | 'most_free' | 'round_robin' | 'weighted' | string
  min_free_mb?: number
  min_free_bytes?: number
  members: StoragePoolMember[]
  created_at?: number
  updated_at?: number
}

/** #38 自动清理策略与回收站 */
export interface RetentionPolicy {
  enabled: boolean
  max_age_days: number
  max_total_gb: number
  min_keep_count: number
  trash_dir: string
  purge_grace_days: number
}
export interface TrashEntryView {
  id: number
  asset_id: number
  original_path: string
  trash_path: string
  reason: string
  size?: number
  file_size?: number
  file_name?: string
  created_at?: number
  trashed_at?: number
  purge_after: number
  state: string
}

/** #41 / #42 代理自动切换与优选 */
export interface ProxyFailoverConfig {
  enabled: boolean
  candidate_node_ids: string[]
  failure_threshold: number
  cooldown_sec: number
  auto_failback: boolean
  last_switch_at: number
  last_reason: string
}
export interface ProxyFailoverEvent {
  id: number | string
  from_node_id?: string
  to_node_id?: string
  from_node?: string
  to_node?: string
  reason?: string
  error_code?: string
  kind?: string
  type?: string
  success?: boolean
  created_at?: number
  at?: number
  timestamp?: number
  message?: string
}
export interface ProxyNodeScore {
  node_id: string
  name?: string
  protocol?: string
  server?: string
  score: number
  total_score?: number
  success_rate?: number
  reliability_score?: number
  latency_score?: number
  throughput_score?: number
  rtt_ms?: number
  probe_bps?: number
  observed_bps?: number
  samples?: number
  sample_count?: number
  insufficient_data?: boolean
  insufficient?: boolean
  eligible?: boolean
  recommended?: boolean
  active?: boolean
  reason?: string
  updated_at?: number
}
export interface ProxyRankingView {
  enabled: boolean
  auto_apply: boolean
  monthly_budget_mb: number
  used_budget_bytes: number
  interval_min: number
  scores: ProxyNodeScore[]
}

/** #44 定期文件完整性检查 */
export type AssetCheckState = 'healthy' | 'missing' | 'size_mismatch' | 'hash_mismatch' | 'unreadable' | 'no_baseline' | string
export interface AssetCheckView {
  asset_id: number
  version?: string | number
  run_id?: string
  state: AssetCheckState
  checked_at?: number
  observed_size?: number
  expected_size?: number
  observed_sha256?: string
  reason?: string
  file_name?: string
  path?: string
  size?: number
  file_size?: number
  source_id?: number
}

/** #45 自动补档 */
export type RepairMode = 'notify_only' | 'missing_only' | 'missing_and_corrupt'
export interface RepairPolicy {
  mode: RepairMode
  daily_limit: number
}
export interface RepairView {
  id: number | string
  asset_id: number
  expected_sha256?: string
  generation?: number
  task_id?: number
  state: string
  status?: string
  attempt?: number
  next_at?: number | null
  reason?: string
  error_msg?: string
  file_name?: string
  path?: string
  created_at?: number
  updated_at?: number
}

/** #49 系统健康监控 */
export interface HealthProcessMetrics {
  running: boolean
  pid: number
  cpu_percent: number
  rss_bytes: number
  read_bps: number
  write_bps: number
}
export interface HealthSamplePoint {
  at: number
  timestamp?: number
  cpu_percent: number
  rss_bytes: number
  read_bps?: number
  write_bps?: number
  disk_free_bytes?: number
  process?: string
}
export interface SystemHealthMetrics {
  scope: string
  processes: Record<'main' | 'tdl' | 'proxy' | 'ffmpeg', HealthProcessMetrics>
  series: HealthSamplePoint[]
  alerts: string[]
  thresholds: { cpu_percent: number; rss_mb: number }
}

/** #50 异常自愈 */
export interface RecoveryStateView {
  scope: string
  resource_id: string | number
  reason: string
  attempt: number
  next_at: number | null
  last_ok: number | null
  revision: number
  state?: string
  blocked_tasks?: number
}
