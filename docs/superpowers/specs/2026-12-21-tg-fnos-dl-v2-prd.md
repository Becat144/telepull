# TG 视频下载器（tg-fnos-dl）v2.0 产品需求规格文档（PRD）

- **文档版本**：v2.0-draft
- **编写日期**：2026-12-21
- **适用产品**：飞牛 NAS（fnOS）原生应用 `tg-fnos-dl`（桌面名：TG 视频下载器）
- **基线版本**：v1.0.x（Go 控制面 + `tdl v0.20.4` + SQLite + Vue 3 SPA）
- **关联架构文档**：`docs/superpowers/specs/2026-12-12-fnos-telegram-video-downloader-design.md`

---

## 1. 背景、定位与版本目标

### 1.1 产品现状与核心痛点
v1.0.x 已完成飞牛 NAS 原生免 `api_id` 登录、增量轮询、历史扫描、微批次下载、防覆盖落盘和基础飞牛影视归档闭环。但在实际高频使用（特别是开通 Telegram Premium 会员、订阅多个综合频道与高频使用收藏夹）后，暴露出五大产品体验瓶颈：

1. **账号状态“黑盒化”**：管理台仅展示一串 `bound_telegram_user_id` 数字，看不到昵称、`@username`、**Premium 会员状态**、数据中心（DC）位置、限流退避与流量统计；开通会员后也缺少对应的性能档位联动。
2. **双会话心智负担过重**：「控制会话 / 下载会话」平铺在账号主页，用户误以为必须登录两次才能使用，且缺乏对“为何要登两次”的通俗解释与场景化引导。
3. **下载队列操作复杂且反直觉**：同时存在「全局暂停」「暂停」「软暂停」「立即暂停」「恢复」「取消」「重新下载」「重下全部失败」「强制重下」等 9 类动作；单任务强停会连坐同批次兄弟任务导致进度清零；已完成任务重下会产生磁盘与影视库双份重复文件。
4. **`#标签` 过滤与分类割裂**：现有 `#标签 分类归档` 仅在全局生效，且与“过滤是否下载”完全解耦；不支持订阅级“仅下载命中指定 `#标签` 的视频”、不支持 `AND / NOT` 组合与跨共享目录路由、没有频道热门标签自动发现，也未释放「收藏夹 + `#标签` 遥控器」高频场景。
5. **NAS 7×24 无人值守闭环待补齐**：缺少单条链接随手下、异常推送告警、分时段限速/调度、SSD 热盘缓存与存储配额防爆盘等 NAS 刚需能力。

### 1.2 v2.0 产品目标与核心原则
- **少术语、低门槛**：把底层引擎约束（微批次、BoltDB 锁、命名空间）从主界面隐藏，按钮按用户意图收敛。
- **规则驱动、所见即所得**：用「订阅级 `#标签` 智能路由」把“下什么、存哪儿、用什么布局、优先级多高”一次配齐，并支持标签自动嗅探与试跑预览。
- **不浪费流量、不误伤数据**：默认安全暂停、智能复用已校验文件、重下覆盖显式可选且先校验后替换，严守现有防覆盖与安全边界。
- **平滑演进**：向后兼容 v1.0.x SQLite 数据与已归档视频；引擎层预留向原生 `gotd/td` 升级的路径，为彻底消灭“登录两次”与实现字节级断点续传铺路。

### 1.3 核心成功指标（验收维度）
| 维度 | 目标指标 |
| :--- | :--- |
| 首次上手成本 | 新用户首次配置仅需登录 **1 次** 即可完成订阅与下载；双会话引导降噪率 100%（非阻塞场景不主动打扰） |
| 队列误操作率 | 单任务活跃卡片主按钮数量降至 **1 个**；消除“软暂停 / 立即暂停”工程师术语 |
| 标签自动化效率 | 用户配置“仅下载某 `#标签` 并归类到指定目录”从 2 处重复配置缩短为 **1 处 30 秒内完成**，支持预览核对 |
| 数据安全性 | 覆盖重下与存量整理 0 误删、0 损坏覆盖；所有新增目录路由 100% 受 `AllowedRoots` 白名单与防符号链接校验约束 |

---

## 2. 模块一：Telegram 账号信息画像与会话体验重构

### 2.1 用户故事
- 作为刚开通 Telegram Premium 的用户，我希望在管理台一眼看到自己的昵称、`@username` 和「Premium 已生效」标识，并获得推荐的高速并发参数，确认会员没有白开。
- 作为新部署用户，我希望只扫一次码就能直接用，不需要先研究“控制会话”和“下载会话”的区别；只有当我真的遇到“下大文件时查新消息太慢”时，系统再告诉我如何开启加速通道。

### 2.2 账号信息卡片（Account Profile Card）

#### 展示位置
1. 「系统设置 → Telegram 账号」顶部主卡片（完整版）；
2. 「仪表盘 → 服务健康」紧凑摘要行（昵称 + Premium 徽章 + 在线/限流状态）。

#### 信息字段定义
| 字段 | 说明 | 数据来源（Phase A：`tdl` 引擎） | 数据来源（Phase B：原生 `gotd` 探针/引擎） |
| :--- | :--- | :--- | :--- |
| `user_id` | Telegram 数字 ID | 现有 `ProbeAuth` | `users.getFullUser(self)` |
| `display_name` | 账号昵称 | `chat ls -o json` 中 `id == user_id` 或最近收藏夹消息元数据 | 精确获取 `FirstName + LastName` |
| `username` | `@username`（可为空） | 同上 | 精确获取 |
| `phone_masked` | 脱敏手机号（如 `+86 138****8888`） | 无（不展示或显示“未获取”） | 精确获取并强制脱敏 |
| `is_premium` | 是否 Telegram Premium 会员 | `unknown`（支持用户手动标记“我已开通会员”以解锁推荐预设，并标注“手动标记”） | **自动实时识别**（`user.Premium == true`），展示金色「Premium」徽章 |
| `primary_dc` | 主要数据中心（`DC1`–`DC5` + 区域建议） | 统计最近 100 条媒体任务的 `DCID` 众数（标注“媒体主 DC”） | 精确账号主 DC + 媒体分布 DC |
| `flood_until` | 限流退避倒计时 | 现有 `Sessions.BackoffUntil()` | 同左，并细化到接口维度 |
| `stats` | 今日下载文件数/字节数、近 7 天流量、总归档数、缓存对话数 | SQLite `download_tasks` / `downloaded_index` / `tg_dialogs_cache` 聚合 | 同左 |
| `last_rpc_at` | 最近一次成功与 Telegram 通信时间 | `Scheduler` / `Poller` 记录 | 同左 |

#### Premium 会员与性能档位联动
- 在账号卡片与「系统设置 → 下载与存储」提供 **一键性能档位预设**（不强制覆盖用户手动配置，点击后填充表单由用户确认保存）：
  - **稳健档（普通账号推荐）**：同时下载 `2`，单文件线程 `4`（降低限流风险）；
  - **均衡档（宽带一般 / 代理限速）**：同时下载 `2`，单文件线程 `8`；
  - **会员高速档（Premium 推荐）**：同时下载 `4`，单文件线程 `12`（并提示配合低延迟同 DC 节点与 SSD 临时目录效果最佳）。
- 当 `primary_dc` 可知时，展示对应线路提示（例如：`DC5 · 新加坡`，`DC4 · 欧洲`，`DC1/DC2 · 美洲`），辅助用户挑选代理节点。

### 2.3 单/双会话交互重构（「为什么要登两次」的产品解法）

#### 1. 首次引导（Wizard）与默认状态
- 首次初始化向导仅包含 **2 步**：① 网络连接与测速 → ② 扫码/手机号登录（仅登录主会话 `control`）。
- 彻底移除默认状态下「控制会话 / 下载会话」两行并列卡片；单会话在线时，页面仅呈现**一个完整账号卡片 + 退出登录按钮**。

#### 2. 高级折叠区：「并发加速通道（边下边扫）」
- 将原「独立下载会话」重命名为 **「并发加速通道（双会话模式）」**，收进账号卡片下方的折叠面板（默认收起，已开启时展开状态徽章）：
  - **通俗文案说明**：
    > 默认单通道即可完成全部监听与下载。因下载引擎单通道锁限制，下载数 GB 大视频期间，“刷新对话 / 立即检查 / 历史扫描”会排队等待当前批次完成。用**同一账号**额外扫码授权一个专用下载通道后，可实现边下载边实时同步，互不阻塞。
  - **对比简表**：单通道（登录 1 次，轻量够用） vs 双通道（登录 2 次，大文件零阻塞）。
  - **安全校验保持不变**：开启前强制核验第二通道 `user_id == bound_telegram_user_id`，不一致拒绝启用且不影响主会话。

#### 3. 按需触发的轻引导
- 当处于**单会话模式**且下载引擎正在传输大文件时：
  - 若用户在前端点击「刷新对话」「立即检查」或「历史扫描预览」导致排队等待 > 3 秒，页面弹出非阻塞提示条：
    > 当前正在下载大文件，检查请求正在排队。如需边下边扫，可在「Telegram 账号 → 并发加速通道」额外授权一个下载通道。
  - 提供「不再提示」按钮（写入本地 `localStorage`）。

#### 4. 接口与存储设计
- **新增 / 扩展 API**：
  - `GET /api/telegram/status`：新增返回 `profile`（`display_name`, `username`, `is_premium`, `premium_source`: `"auto"|"manual"|"unknown"`, `primary_dc`, `last_rpc_at`）与 `stats`（`today_files`, `today_bytes`, `total_files`, `total_bytes`, `dialogs_count`, `flood_until`）。
  - `POST /api/telegram/profile/refresh`：手动刷新账号资料与统计。
  - `PUT /api/telegram/profile/premium`：在 Phase A（`tdl` 无法自动探测时）允许用户手动标记 `{ "is_premium": true }` 以便使用高速档位推荐；Phase B 自动识别后优先采用服务端真值。
- **存储变更**：复用 `app_settings` 新增 `telegram_profile_json`（明文非敏感信息，不含手机号原文与凭据）。

---

## 3. 模块二：下载队列与暂停 / 下载 / 重下逻辑重构

### 3.1 信息架构与视图重构

#### 1. 一级视图分离（活跃队列 vs 历史记录）
在 `任务列表`（原 [Queue.vue](file:///e:/Source%20Code/%E9%A3%9E%E7%89%9B%20NAS%20Telegram%20%E8%A7%86%E9%A2%91%E4%B8%8B%E8%BD%BD%E5%99%A8/web/src/Queue.vue)）顶部拆分为两个一级 Tab：
- **活跃队列（默认进入）**：仅包含 `downloading`、`moving`、`pending`、`paused`、`failed`，子筛选胶囊展示各状态数量；默认排序为 `downloading/moving` 在最前 → `pending`（按 `priority DESC, created_at ASC`）→ `paused` → `failed`。
- **已完成与历史**：包含 `completed` 与 `cancelled`，支持按订阅源、分类标签、关键词搜索与批量清理。

#### 2. 全局下载控制条重构
顶部状态区固定展示实时速率、活跃任务数与一个**主控按钮**：
- **运行中状态** → 显示 **「暂停下载」** 按钮；
  - 若当前无活跃下载任务：直接切换为全局暂停（无弹窗打扰）；
  - 若当前有正在下载的任务：弹出清晰三选一对话框：
    1. **安全暂停（推荐，默认选中）**：等待当前正在传输的文件完成后暂停队列，不浪费已下载流量；状态栏显示「当前文件完成后将暂停（可取消）」。
    2. **立即停止**：立刻中断正在传输的文件并暂停整个队列（明确提示：`tdl` 引擎下当前未完成文件进度将丢弃，恢复后重新下载）。
    3. **定时暂停（可选下拉）**：附加选项「暂不自动恢复 / 1 小时后自动恢复 / 今日 23:00 自动恢复」。
- **已暂停状态** → 醒目 Banner 显示暂停原因（手动暂停 / 定时暂停剩余倒计时 / 磁盘空间不足 / 账号离线）与 **「继续下载」** 主按钮。

### 3.2 任务状态机与操作收敛

```mermaid
stateDiagram-v2
    [*] --> pending: 轮询/扫描/单链接入队
    pending --> downloading: 调度器领取批次
    pending --> paused: 用户暂停 / 空间不足 / 账号异常
    pending --> cancelled: 用户取消

    downloading --> pausing_graceful: 用户点「暂停」(默认安全模式)
    pausing_graceful --> downloading: 用户点「撤销暂停」
    pausing_graceful --> moving: 当前文件完成校验，队列不再领取该任务(终态入库)
    pausing_graceful --> paused: 若被批次中断则转已暂停

    downloading --> paused: 用户确认「立即中断」 / 磁盘不足 / 账号过期
    downloading --> pending: 网络抖动 / FLOOD_WAIT / 卡死自动重连(未超重试上限)
    downloading --> failed: 超过重试上限 / 永久性错误
    downloading --> cancelled: 用户取消
    downloading --> moving: 下载校验通过(SHA256已落库)

    moving --> completed: 原子发布 + 媒体资产生成完成
    moving --> paused: 目标盘不可用 / 目标盘空间不足
    moving --> failed: 归档不可恢复错误

    paused --> pending: 用户点「继续」 / 系统空间恢复自动恢复
    paused --> moving: 若已下载校验完成，恢复后直接继续归档
    paused --> cancelled: 用户取消

    failed --> pending: 用户点「重试」(未校验则重下)
    failed --> moving: 用户点「重试」(已校验则复用临时文件直通归档)
    failed --> cancelled: 用户忽略/移除

    completed --> pending: 用户点「重新下载」(覆盖原文件 或 保留另存)
    cancelled --> pending: 用户点「恢复队列」
```

> 注：数据库 `status` 字段保持 7 个稳定枚举不变（`pending`, `downloading`, `moving`, `paused`, `failed`, `completed`, `cancelled`）；`pausing_graceful` 继续复用现有 `status='downloading' AND pause_reason='user'` 表达，前端展示为友好的 **「本文件完成后暂停」**，彻底隐藏“软暂停”一词。

### 3.3 一态一主按钮矩阵（彻底消除按钮爆炸）

| 任务状态 | 展示标签 | 卡片主按钮（最多 1 个） | `⋯` 更多菜单 | 关键交互与防呆规则 |
| :--- | :--- | :--- | :--- | :--- |
| `pending` | 等待中 | **优先下载**（置顶） | 暂停、取消任务 | 置顶后显示「已置顶」徽章；批量选择支持批量置顶/暂停/取消 |
| `downloading` | 下载中（含速率与 ETA） | **暂停** | 立即中断、重连下载、取消任务 | 点主按钮「暂停」**不弹强警告**，直接设为“完成后暂停”并给出 Toast「将在本文件完成后暂停（点此撤销）」；点「立即中断 / 重连 / 取消」时若同批次有其他进行中任务，弹窗**列出受影响的兄弟任务文件名**再确认 |
| `downloading` (`pause_reason=user`) | 完成后暂停 | **撤销暂停** | 立即中断、取消任务 | 清晰告知进度条仍在走，不会白费当前进度 |
| `moving` | 归档中（子状态：校验 / 写入 / 封面与 NFO） | *(禁用操作)* | 查看路径 | 保护原子发布过程不被中途打断 |
| `paused` (`user`) | 已暂停 | **继续** | 从头重下、取消任务 | 点击继续立即回 `pending` |
| `paused` (`disk_low` / `storage_unavailable` / `auth_expired` / `account_mismatch`) | 系统暂停 · 具体原因 | **修复引导按钮**（如「检测并恢复」「去登录」） | 取消任务 | 明确展示具体数值（如“还差 1.2 GB 可用空间”），不再只展示静态红标 |
| `failed` | 失败（显示精简人话原因 + 展开技术详情） | **重试** | 查看日志、移除任务 | **智能重试**：后端自动判断是否可复用已校验产物；可重试多次不产生重复记录 |
| `completed` | 已完成（显示归档路径、分类标签、封面/NFO 状态） | **复制路径**（或展开详情） | **重新下载…**、重生成封面/NFO、仅删记录、**删除记录及本地文件** | **重新下载弹窗强制二选一**（见 3.4）；删除本地文件需勾选确认并校验白名单 |
| `cancelled` | 已取消 | **重新加入队列** | 彻底删除记录 | 避免取消后还要回历史扫描重找 |

### 3.4 「重新下载」与「删除」的严格语义规格

#### 1. 已完成任务「重新下载」双策略
弹窗提供两个单选项，清楚告知对磁盘和飞牛影视的影响：
- **策略 A：`overwrite`（覆盖原文件 · 默认推荐）**
  - **适用场景**：原文件损坏、误删、或希望按新命名/新分类规则重新落盘且不留重复副本。
  - **安全发布协议（铁律：先验新、后替旧）**：
    1. 新任务下载至独立临时目录并完成大小与 SHA-256 校验；
    2. 写入新临时暂存文件 `staging_path`；
    3. 仅当新文件完全落盘成功后，安全移除原归档视频及对应旧 `.nfo` / `-thumb.jpg`（严格校验原路径位于 `AllowedRoots` 且与 `downloaded_index` 登记一致）；
    4. 更新 `downloaded_index` 指向新路径与新哈希，旧已完成任务标记 `superseded_by_task_id`。
    5. 若新下载中途失败或取消，**原文件毫发无损**。
- **策略 B：`keep_both`（保留原文件并另存副本）**
  - 沿用现有防覆盖后缀逻辑（`_<msg_id>_<n>`），保留旧文件不删除。

#### 2. 删除分级（记录 vs 物理文件）
- **仅移除记录**：仅删除 `download_tasks` 中终态记录（`completed` / `cancelled` / `failed`），**不删 `downloaded_index` 去重记录，不删磁盘视频**（防下次轮询又重复下回来）。
- **删除记录并删除本地文件**：需二次确认框明确列出将被删除的视频路径与伴生 `.nfo` / 封面文件；同时提供一个可选复选框「允许以后重新下载此视频（同时清除去重索引，默认不勾选）」。

### 3.5 防波及与自动化自愈机制
1. **大文件自动独立成批（针对 `tdl` 引擎）**：
   - 在 [batch.go](file:///e:/Source%20Code/%E9%A3%9E%E7%89%9B%20NAS%20Telegram%20%E8%A7%86%E9%A2%91%E4%B8%8B%E8%BD%BD%E5%99%A8/internal/downloader/batch.go#L99-L161) 的 `selectItems` 中，当单个任务体积超过阈值（默认 `>= 300 MB` 或按当前 EWMA 速率预计耗时 `> 60s`）时，优先让该任务**独立成批**（仅 1 条任务），大幅缩小“中断单任务波及兄弟任务”的爆炸半径。
2. **卡死看门狗（Stall Watchdog）**：
   - 下载进行中若连续 `90 秒`（可配置，`0` 关闭）本批次所有活跃任务 `downloaded_bytes` 均无增长，且未触发全局暂停/空间告警：
     - 主动终止当前僵死 `tdl` 子进程并记录审计日志（`category='stall_watchdog'`）；
     - 将未完成任务放回 `pending` 自动重连（单任务卡死重连计入独立计数 `stall_retry_count`，上限 2 次，避免死循环）。
3. **定时暂停自动恢复**：
   - 全局暂停支持传 `resume_at`（Unix 秒时间戳）；后台调度循环每 15 秒检查，到点自动解除暂停、持久化 `download_paused=false` 并广播 WebSocket 事件。

### 3.6 接口与数据库变更
- **API 变更**：
  - `POST /api/downloader/pause`：请求体扩展 `{ "mode": "graceful" | "immediate", "resume_at": 1734793200 }`（向后兼容旧 `soft: bool`）。
  - `POST /api/tasks/{id}/redownload`：请求体扩展 `{ "strategy": "overwrite" | "keep_both" }`（`completed` 状态默认 `overwrite`）。
  - `DELETE /api/tasks/{id}`：新增，支持 `{ "delete_files": false, "clear_dedup": false }`（仅允许终态任务）。
  - `POST /api/tasks/batch`：新增 `action: "delete_records"`、`action: "retry_failed"`（智能重试）。
- **数据库迁移（追加 Migration）**：
  - `download_tasks` 新增列：`redownload_strategy TEXT NOT NULL DEFAULT ''`、`replaces_task_id INTEGER`、`matched_rule_name TEXT NOT NULL DEFAULT ''`、`matched_tags_json TEXT NOT NULL DEFAULT '[]'`、`resolved_target_dir TEXT NOT NULL DEFAULT ''`、`resolved_media_mode TEXT NOT NULL DEFAULT ''`、`resolved_category TEXT NOT NULL DEFAULT ''`。
  - `app_settings` 新增键：`download_resume_at`（Unix 秒时间戳，0 表示不自动恢复）。

---

## 4. 模块三：订阅级 `#标签` 智能下载与路由分类引擎

### 4.1 核心概念升级：从“全局分类”升级为“订阅级过滤 + 路由一体化”

现有系统的消息处理流水线是割裂的：
`消息 → 全局/源过滤（含 include_keywords）→ 入队下载 → 落盘时查全局 CategoryConfig 建子目录`

v2.0 升级为**统一路由流水线**：
`消息（+ 合集文案继承 + 收藏夹上下文标签）→ 源基础物理过滤（大小/时长/分辨率/动图）→ 源黑名单标签排除 → 订阅级 #标签 路由规则求值 → 决定【跳过 / 下载 + 目标目录 + 分类子目录 + 布局 + 优先级 + NFO 标签】`

```mermaid
flowchart TD
    Msg["Telegram 视频消息<br/>(含 MediaGroup 标题继承 / 收藏夹上下文标签)"] --> Base["基础物理过滤<br/>体积 / 时长 / 分辨率 / 动图 / 排除正则"]
    Base -->|未通过| SkipBase["跳过并记 SkipReason"]
    Base -->|通过| BlackTag{"命中订阅黑名单 #标签?"}
    BlackTag -->|是| SkipBlack["跳过: excluded_tag"]
    BlackTag -->|否| Route{"按顺序匹配路由规则<br/>(支持订阅独立 / 继承全局)"}
    Route -->|命中 action=skip| SkipRule["跳过: rule_skip"]
    Route -->|命中 action=download| Enqueue["入队并固化路由快照<br/>目标目录 / 分类子目录 / 布局 / 优先级 / NFO标签"]
    Route -->|全部未命中| IngestMode{"订阅接收模式<br/>tag_ingest_mode"}
    IngestMode -->|whitelist_only<br/>仅下载命中规则| SkipWhite["跳过: tag_not_matched"]
    IngestMode -->|all<br/>全量接收| Fallback["按兜底策略入队<br/>未分类目录 / 首个 #标签 / 频道根目录"]
```

### 4.2 数据模型定义（`RoutingConfig`）

挂在每个订阅源（`sources.routing_rules_json`）以及全局默认预设（`web_settings.routing`）上，兼容旧 `categories` 配置自动无损迁移：

```json
{
  "routing_mode": "append_global",
  "tag_ingest_mode": "whitelist_only",
  "exclude_tags": ["广告", "预告", "花絮"],
  "multi_match_policy": "first_match",
  "fallback_mode": "uncategorized",
  "uncategorized_dir": "未分类",
  "saved_context_tag": {
    "enabled": true,
    "ttl_minutes": 10,
    "reset_tags": ["结束", "重置", "clear"]
  },
  "rules": [
    {
      "id": "rule_4k_doc",
      "name": "4K纪录片",
      "enabled": true,
      "action": "download",
      "match": {
        "tags": ["纪录片", "4K"],
        "tag_match": "all",
        "exclude_tags": ["片段"],
        "keywords": [],
        "min_height": 2160,
        "min_duration_sec": 600,
        "topic_ids": []
      },
      "target": {
        "target_dir": "/vol1/影视库/纪录片",
        "category_subdir": "4K精选",
        "media_mode": "movie",
        "naming_template": "",
        "priority": 10,
        "nfo_genres": ["纪录片"],
        "extra_nfo_tags": ["4K", "Telegram精选"]
      }
    }
  ]
}
```

#### 字段语义与边界校验
1. **`routing_mode`（与全局规则的关系）**：
   - `inherit_global`：直接使用全局路由规则（默认，零配置兼容旧用户）；
   - `append_global`：先跑本订阅规则，未命中再回落到全局规则；
   - `custom_only`：完全只跑本订阅规则，不受全局规则干扰。
2. **`tag_ingest_mode`（核心白名单开关）**：
   - `all`：即使没命中任何 `#标签` 规则也会下载，落盘按 `fallback_mode` 处理；
   - `whitelist_only`：**仅下载命中至少一条 `action='download'` 规则的视频**，未命中直接跳过（审计与扫描预览记 `tag_not_matched`）。
3. **标签匹配规范**：
   - 统一去除前导 `#`、去除首尾空白、大小写不敏感（`#4k` 匹配 `#4K`）；
   - `tag_match: "any"`（任一标签命中即成立，OR）或 `"all"`（规则内所有 `tags` 全部命中才成立，AND）；
   - 若同时配置了 `tags` 和 `keywords`：当 `tag_match="any"` 时二者取并集（命中任一标签或任一关键词）；当 `tag_match="all"` 时要求全部标签命中，且若填写了 `keywords` 需至少命中一个关键词；
   - `exclude_tags`（规则级 NOT）优先级高于本规则的 `tags` 命中。
4. **跨共享目录直投安全边界**：
   - 规则内 `target.target_dir` 为空时继承订阅源默认 `target_dir`；
   - 若指定了自定义 `target_dir`，保存和落盘前均必须经过 `config.ValidateAllowedPath(dir, AllowedRoots)` + `ProbeWritable` 校验，**严禁目录穿越或符号链接逃逸**。
5. **路由快照固化（避免中途改规则乱套）**：
   - 消息通过规则入队时，立即将命中的 `matched_rule_name`、`resolved_target_dir`、`resolved_category`、`resolved_media_mode`、`matched_tags_json` 持久化到 `download_tasks`；下载完成后严格按快照落盘，避免下载中途修改规则导致盘符容量核算失效。
6. **多标签归属策略（`multi_match_policy`）**：
   - `first_match`（默认）：命中排序最靠前的第一条规则；
   - `hardlink_all`（进阶开关）：命中多条规则时，主文件落盘到第一条命中规则的路径，其余命中规则若与主路径位于**同一文件系统挂载卷（相同 `dev_id`）**，通过 `os.Link` 创建零额外磁盘占用的硬链接（并补齐对应目录的 NFO 链接/副本）；若跨卷则安全跳过硬链接并在审计日志记录提示，不复制双份大文件。

### 4.3 杀手级场景：「收藏夹（Saved Messages）+ `#标签` 遥控器」

仅当 `source.peer_type == "saved"` 时，在订阅编辑抽屉中额外展示 **「收藏夹标签遥控器」** 配置区：

1. **单条带标签转发**：转发视频时在说明或合集首条带 `#电影` / `#健身`，正常触发 `#标签` 路由规则。
2. **上下文标签会话（`saved_context_tag`）**：
   - **解决痛点**：Telegram 手机端转发他人频道视频到收藏夹时，通常无法直接给转发消息添加新文字说明。
   - **工作机制**：
     - 用户在收藏夹先发送一条**纯文本标签消息**（例如只包含 `#纪录片` 或 `#健身 #核心` 且不含视频）；
     - `poller` 消费到该纯文本消息时，在数据库表 `source_context_tags` 记录 `{ source_id, tags_json, anchor_msg_id, anchor_date, expires_at = anchor_date + ttl_minutes*60 }`；
     - 在 `expires_at` 有效期内（按消息发送时间 `msg_date` 判定，避免轮询延迟导致失效！），后续转发进收藏夹的**本身不含 `#标签` 的视频消息**自动继承该上下文标签进入路由求值；
     - 若视频本身已带 `#标签`，优先使用视频自身标签（可选勾选“追加合并上下文标签”）；
     - 用户发送包含 `#结束` / `#重置` 的纯文本消息，立即清空当前上下文标签。
   - **历史扫描一致性**：历史扫描收藏夹时按 `msg_id ASC` 顺序回放，可选择是否应用同一套时间窗上下文规则。
3. **回复打标（P1 迭代）**：在收藏夹中回复某条已转发的视频并输入 `#电影`，轮询检测到 `reply_to_msg_id` 指向历史消息时，补拉该视频入队并套用 `#电影` 路由（若已下载则触发按新标签整理移动）。

### 4.4 降低配置门槛的 3 个核心交互

#### 1. 频道热门 `#标签` 一键嗅探（Tag Discovery）
- **入口**：编辑/添加订阅抽屉内「`#标签` 路由与分类」顶部，提供 **「扫描频道常用 `#标签`」** 按钮（可选最近 100 / 300 / 500 条消息）。
- **后端行为**：`POST /api/sources/{id}/discover-tags` 调用控制会话导出指定区间消息，按 `#标签` 频次降序统计（同时统计包含视频的消息数，过滤纯文本公告噪音），返回 Top 50 标签及每项 2 条示例标题。
- **前端交互**：以**标签云气泡**呈现（如 `#4K · 86条`、`#纪录片 · 42条`、`#广告 · 19条`）：
  - 左键点击气泡 → 弹出轻量菜单：**「设为下载分类规则」「加入黑名单排除」「查看示例消息」**；
  - 支持批量勾选多个标签一键生成对应分流规则。

#### 2. 规则试跑预览（Routing Dry-Run）
- **入口**：订阅抽屉底部（保存前可点）「试跑预览最近 100 条」。
- **后端行为**：`POST /api/sources/{id}/routing/preview` 使用表单中**尚未保存的草稿规则**对缓存或新拉取的最近消息做纯内存 `ruleengine` 求值（不入队、不改水位）。
- **前端展示**：
  - 总览统计：`扫描 100 条视频 → 预计下载 28 条（12.4 GB），跳过 72 条`；
  - 分类分布表：展示每个分类/目标目录命中多少条、预计体积，并展开 3~5 条**真实最终落盘路径示例**（如 `/vol1/影视库/纪录片/4K精选/地球脉动 S01E01.mp4`）；
  - 跳过原因分布胶囊（如 `未命中标签白名单 51`、`命中黑名单标签 12`、`时长过短 9`）。

#### 3. 存量整理升级（按订阅 + Dry-Run 预览）
- 将现有 [Settings.vue](file:///e:/Source%20Code/%E9%A3%9E%E7%89%9B%20NAS%20Telegram%20%E8%A7%86%E9%A2%91%E4%B8%8B%E8%BD%BD%E5%99%A8/web/src/Settings.vue#L46-L58) 的全局 `reorg` 扩展为支持：
  - 指定单个 `source_id` 或全局整理；
  - **强制两步式**：先 `dry_run: true` 展示“将移动 X 个文件、刷新 Y 份 NFO、涉及跨卷拷贝 Z 个”的明晰清单，用户确认后再执行 `dry_run: false`；
  - 同步将命中的分类名与原始 `#标签` 写入 `.nfo` 的 `<genre>` 与 `<tag>`，确保飞牛影视可直接按标签筛选。

### 4.5 预留扩展：Telegram 话题群组（Forum Topics）
- 当订阅源为开启了 Forum 话题模式的超级群组时，把消息元数据中的 `reply_to.forum_topic` / `topic_id` 提取为结构化字段，在规则条件 `match.topic_ids` 中支持按话题勾选订阅与自动按话题名建分类目录。

### 4.6 数据库与 API 变更汇总
- **SQLite 迁移**：
  - `sources` 新增列：`routing_rules_json TEXT NOT NULL DEFAULT ''`；
  - 新增表 `source_context_tags(source_id INTEGER PRIMARY KEY REFERENCES sources(id), tags_json TEXT NOT NULL DEFAULT '[]', anchor_msg_id INTEGER NOT NULL DEFAULT 0, anchor_date INTEGER NOT NULL DEFAULT 0, expires_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT (unixepoch()))`；
  - 历史数据兼容：若 `sources.routing_rules_json == ''`，运行时等效为 `routing_mode: "inherit_global"`，并无缝读取全局 `categories` 自动映射为 `RoutingConfig`。
- **新增 API**：
  - `POST /api/sources/{id}/discover-tags`（参数：`{ "sample_size": 300 }`）
  - `POST /api/sources/{id}/routing/preview`（参数：`{ "sample_size": 100, "routing": RoutingConfig, "filter_rules": PartialRule }`）
  - `POST /api/archive/reorg`（扩展参数：`{ "dry_run": true, "source_id": 0 }`）

---

## 5. 模块四：发散高价值功能规格（P0 / P1 / P2 路线图）

### 5.1 P0 功能规格（高投入产出比，紧随核心模块落地）

#### F1. 单链接「随手下」（Quick Link Download）
- **使用场景**：不想长期订阅某个频道，只想把刚看到的一条或几条视频链接直接发给飞牛 NAS 下载。
- **支持链接格式**：
  - 公开频道/群组：`https://t.me/<username>/<msg_id>`、`https://t.me/<username>/<topic_id>/<msg_id>`
  - 私有频道/超级群组：`https://t.me/c/<raw_channel_id>/<msg_id>`
  - 支持一次粘贴多行（单次上限 50 条）
- **交互流程**：
  1. 导航栏右上角常驻快捷入口 **「+ 链接下载」**（弹出模态框）；
  2. 粘贴链接 → 点「解析」→ 展示视频标题、体积、时长、分辨率、提取到的 `#标签`、以及若属 MediaGroup 合集可勾选「下载整组多段视频」；
  3. 选择落盘目录（默认取全局默认目录，也可直接套用全局 `#标签` 路由自动分目录）、影视布局、是否置顶；
  4. 确认入队（归属系统虚拟源 `quick_links`，同样享有三级去重、SHA-256 校验与 NFO/封面生成）。
- **外部快捷触发（Webhook API）**：
  - 新增 `POST /api/quick-download`（支持在「管理安全」生成独立长效 API Token，仅限提交链接权限，不可修改系统设置），方便用户配置 **iOS 快捷指令 / Android HTTP Shortcuts / 浏览器书签脚本**，在手机上一键把 Telegram 链接推送到飞牛 NAS 开下！

#### F2. 通知与告警中心（Notifications）
- **解决痛点**：NAS 长期后台运行，账号掉线、代理挂了、磁盘满、大批量下载完成需要主动通知。
- **支持渠道**：
  1. **Telegram Bot 推送**（填写 Bot Token + Chat ID，复用现有代理出口）；
  2. **通用 Webhook**（内置飞书、企业微信、钉钉、Bark、Gotify、自定义 JSON 模板）。
- **可订阅事件与防骚扰机制**：
  - `download_completed`：下载完成通知（支持**批次汇总模式**，例如每 10 分钟汇总一次“共入库 8 个视频，14.2 GB”，绝不每个视频弹一条刷屏）；
  - `task_failed`：任务最终失败告警；
  - `disk_low` / `storage_unavailable`：空间不足或存储卷异常告警（同类告警 6 小时内去重冷却）；
  - `auth_expired` / `flood_wait`：账号掉线或触发严重限流告警；
  - `proxy_down`：代理连续探测失败告警。
- **安全要求**：Bot Token 与 Webhook Secret 使用现有 AES-256-GCM 主密钥加密存库，且全链路经 `internal/redact` 脱敏。

#### F3. 飞牛影视与媒体库深度联动
- **NFO 元数据增强**：
  - `tvshow` / `movie` / `flat` 的 `.nfo` 统一规范写入 `<genre>`（命中分类名）、`<tag>`（所有原始 `#标签`）、`<premiered>`（消息发布日期）、`<uniqueid type="telegram">`（`peer_key:msg_id`）。
- **入库后回调（Post-Archive Webhook）**：
  - 支持配置入库回调 URL（兼容 Emby / Jellyfin `/Library/Refresh`、Plex、或自定义飞牛脚本触发），下完一批视频自动刷新媒体库。
- **可选 TMDB 辅助刮削（默认关闭，订阅级/分类级可开）**：
  - 当视频文件名或文案符合影视规范（提取出片名 + 年份，或 `S01E02`），调用用户自填的 TMDB API Key 自动补全高清海报、背景图、简介、演员表与评分；未匹配或网络异常时无感降级回本地 `ffmpeg` 截帧，绝不阻塞入库。

---

### 5.2 P1 功能规格（NAS 长期运行效率与存储治理）

| 编号 | 功能名称 | 核心规格要点 |
| :--- | :--- | :--- |
| **F4** | **分时段调度与限速** | 配置 7×24 时间段策略（如 `08:00–23:00` 限速 `5 MB/s` 或静默暂停，`23:00–08:00` 全速跑满会员带宽）；限速通过令牌桶/引擎参数生效。 |
| **F5** | **热盘下载 + 冷盘归档（SSD 临时目录）** | 在「下载与存储」允许将临时下载目录 `tmp_dir` 单独指定到已授权的 SSD 卷（默认仍在 `TRIM_PKGVAR/tmp`），避免多线程随机写损伤机械盘，校验完成后再顺序原子拷贝到 HDD 影视库。 |
| **F6** | **跨订阅全局去重 & 画质择优升级** | 除现有同源去重外，提供可选「跨订阅源 `FileUniqueID` 全局去重」开关（多搬运频道不重复下）；进阶支持「同标题高画质升级」（检测到同一影片分辨率从 720p 提升至 1080p/4K 时自动走覆盖替换流程）。 |
| **F7** | **订阅存储配额与自动淘汰** | 每个订阅源可设置「最大占用空间（GB）」或「最长保留天数（天）」，超限时按最旧完成时间自动淘汰本地文件及伴生资产（默认关闭，开启需显式勾选，且保留置顶/收藏保护标记防误删）。 |
| **F8** | **媒体资产看板（升级 FileIndex）** | 将 [FileIndex.vue](file:///e:/Source%20Code/%E9%A3%9E%E7%89%9B%20NAS%20Telegram%20%E8%A7%86%E9%A2%91%E4%B8%8B%E8%BD%BD%E5%99%A8/web/src/FileIndex.vue) 升级为可视化资产库：支持列表/封面网格切换、按订阅源/`#标签`/清晰度/体积筛选、**存储空间占用排行榜**（按订阅/按分类看谁最占盘）、批量检查缺失并一键重下、批量删记录/删物理文件。 |
| **F9** | **代理主备容灾 & 多 DC 测速** | 支持配置 1 个主代理 + 多个备用代理；当主代理连续失败 N 次或连续 N 分钟下载速度低于阈值时自动切备用节点并推告警；测速页分列展示 DC1 / DC4 / DC5 延迟，直接推荐最优地区节点。 |

---

### 5.3 P2 功能规格（中长期架构跃升与生态护城河）

| 编号 | 功能名称 | 解决的根本问题与架构思路 |
| :--- | :--- | :--- |
| **F10** | **内置原生 `gotd/td` 引擎** | 实现现有 `TelegramEngine` 接口的新后端，**一次解决 4 大天花板**：① 彻底取消双会话，永远只需登录 1 次即可全并发；② 单文件独立协程 + 分片持久化，实现真正**字节级断点续传**与毫秒级独立暂停（零连坐）；③ MTProto 长连接 **Real-time Push**，新消息秒级触发下载，无需频繁轮询；④ 原生读取完整账号资料、头像与 **Premium 会员状态**。同时摆脱对 AGPL v3 外部二进制的强依赖。 |
| **F11** | **多账号角色分工** | 复用数据库已预留的 `account_id`：支持绑定多个 Telegram 账号，既可用于家庭多成员隔离，也支持高阶玩法 **「小号监听杂频道 + Premium 主号高速拉取」**。 |
| **F12** | **私密订阅保护模式** | 订阅级开关「私密模式」：强制投递至独立隐私目录、跳过公共影视库 NFO/Webhook 刷新、管理台任务与索引列表默认模糊/隐藏，需二次密码解锁查看。 |
| **F13** | **多媒体类型按需扩展** | 在订阅过滤规则中开放媒体类型多选：除视频外，按需支持原图/相册、无损音频、文档（PDF/EPUB/压缩包），拓展壁纸、电子书、教程资源场景。 |
| **F14** | **账号风控仪表盘与自动降档** | 统计近 7 天 `FLOOD_WAIT` 频次与等待总时长；当 1 小时内触发限流 ≥ 3 次时自动临时下调并发/线程并通知用户，保护已开通会员的主力账号。 |

---

## 6. 非功能性需求、安全合规与兼容性边界

### 6.1 安全与权限红线（沿用并强化）
1. **目录白名单铁律**：所有路由规则指定的 `target_dir`、SSD `tmp_dir`、以及“删除本地文件”和“覆盖重下”涉及的路径，均必须经 `filepath.EvalSymlinks` 解析并确认位于 `TRIM_DATA_SHARE_PATHS` / `AllowedRoots` 内。
2. **凭据零明文泄露**：新增的 Telegram Bot Token、Webhook Secret、TMDB API Key、Quick-Download API Token 均必须使用 AES-256-GCM 加密存库（或仅存 SHA-256 哈希，API Token 创建后仅展示一次），严禁出现在日志、诊断包与前端二次回显中。
3. **原子性与防误删**：覆盖重下必须严格遵循“新文件校验落盘成功 → 再删旧文件”；删除物理文件仅允许删除数据库明确登记且校验路径匹配的文件及其同名伴生 `.nfo` / `-thumb.jpg` / `-poster.jpg`，绝不递归删目录。

### 6.2 升级与数据兼容性
- SQLite 严格遵循**只追加 Migration** 原则（`PRAGMA user_version` 顺序升级），从 v1.0.x 升级到 v2.0 时：
  - 已有订阅、水位、下载队列、去重索引、已登录 `tdl` 会话 **100% 原样保留**；
  - 原全局 `categories` 配置自动无损映射为全局 `routing` 配置，旧行为零破坏。

### 6.3 性能与资源约束
- 保持飞牛 NAS 原生单/双二进制轻量形态，免 Docker，空闲内存占用 ≤ 80 MB；
- 频道热门 `#标签` 嗅探与规则试跑预览均纳入 `Scheduler` Tier 1 交互槽位，受单次 60 秒超时保护，不阻塞已进行的下载任务（双会话模式下零影响）。

---

## 7. 推荐实施里程碑与验收清单

建议按 **4 个渐进式里程碑** 交付，每个里程碑均可独立打包发布 `.fpk` 验证：

| 里程碑 | 包含范围 | 核心验收标准（DoD） |
| :--- | :--- | :--- |
| **v2.0-M1：队列与账号体验重塑** | 模块一（Phase A 账号卡片、性能档位预设、双会话降噪引导）+ 模块二（活跃/历史双 Tab、安全/立即/定时暂停、一态一主按钮、覆盖/另存重下、删除分级、大文件独立成批、卡死看门狗） | ① 新装仅扫一次码走通全流程；② 活跃队列不再出现“软暂停/立即暂停”术语；③ 覆盖重下断网失败时原文件完好，成功后磁盘无重复文件；④ 单元测试与 `go vet` / `vue-tsc` 全绿。 |
| **v2.0-M2：`#标签` 智能路由引擎** | 模块三全部核心能力（订阅级白名单/全量模式、AND/OR/NOT、跨目录与布局路由、收藏夹上下文标签遥控器、热门标签一键嗅探、规则试跑预览、按订阅 Dry-Run 整理、NFO `<genre>/<tag>` 写入） | ① 白名单模式下未命中标签视频 100% 跳过不入队；② 收藏夹发 `#标签` 后 10 分钟内转发无文案视频自动归入对应目录；③ 跨目录路由越权路径被拦截；④ 存量整理先预览后移动，旧索引同步更新。 |
| **v2.0-M3：随手下与无人值守闭环** | F1 单链接随手下（含 Token API）+ F2 通知告警中心 + F3 飞牛影视 Webhook 与可选 TMDB 刮削 | ① 粘贴公开/私有链接及合集链接均可准确解析下载；② 模拟磁盘不足与下载完成可正常触发 Bot/Webhook 汇总推送；③ 所有新增密钥经审计日志脱敏检查无泄露。 |
| **v2.1 / v3.0：治理与原生引擎跃迁** | F4–F9（分时段限速、SSD 临时盘、跨源去重、存储配额、资产看板、代理容灾）→ F10 原生 `gotd/td` 引擎（彻底单次登录 + 字节续传 + 实时推送 + 原生 Premium 识别） | ① 原生引擎通过完整 Phase 0 实机验收基准；② 单文件下载中途暂停再恢复可从断点续传且不影响其他并行文件；③ 仅登录 1 次即可同时高速下载并秒级响应新消息。 |

---

## 8. 待确认决策项（进入研发前敲定）

1. **M1 与 M2 的排期先后**：你更希望先落地 **M1（队列重构 + 账号体验）**，还是先落地 **M2（订阅 `#标签` 白名单自动下载与分类）**？
2. **账号 Premium 识别策略**：短期内是先采用 **“自动读取昵称/DC/限流 + 手动勾选 Premium 档位”** 快速上线，还是直接立项做 **轻量 `gotd` 探针 / 替换原生 `gotd` 引擎** 一步到位？
3. **收藏夹上下文标签有效期**：默认 10 分钟（按消息发送时间算）是否符合你平时在手机刷完连续转发的习惯？
4. **单链接随手下权限**：是否需要支持外部 API Token（给 iOS 快捷指令 / 手机一键发链接到飞牛用）？
