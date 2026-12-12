# 飞牛 NAS（fnOS）Telegram 视频下载器系统设计文档（v3）

- **日期**：2026-12-12
- **应用标识**：`tg-fnos-dl`（飞牛桌面显示名：`TG 视频下载器`）
- **部署形态**：飞牛 NAS（fnOS）原生双二进制 `.fpk` 应用（免 Docker，支持 `x86` / `arm` 双架构独立构建）
- **核心技术栈**：Go 控制面 + 锁定版本 `tdl v0.20.4`（`iyear/tdl` 免 `api_id` 引擎）+ 纯 Go SQLite（`modernc.org/sqlite`）+ 内嵌 Vue 3 Web 管理界面

---

## 1. 背景与设计目标

### 1.1 核心需求
在飞牛 NAS 上以原生 `.fpk` 应用形式运行一套**无需用户申请 `api_id / api_hash`**、轻量、稳定、高速的 Telegram 视频自动同步与影视归档系统，覆盖以下核心场景：
1. **免 `api_id` 开箱登录**：无需访问 `my.telegram.org` 申请开发者凭证。首版主推**独立 QR 二维码登录**（独立设备会话，风控最低、无 AuthKey 复用冲突），辅以**手机号验证码 + 2FA 登录**，并内置 SOCKS5 / HTTP 代理配置与分层连通性检测。
2. **自动定时增量监听**：按订阅源（频道、超级群组、普通群组、个人「收藏夹 Saved Messages」）自动定时增量轮询新消息（间隔可配 1–60 分钟），自动捕获新发布或转发到收藏夹的视频并入队下载；支持**可选双独立会话模式**解决大文件下载期间轮询阻塞。
3. **历史批量拉取**：支持对指定订阅源按日期区间、消息 ID 区间、最近 N 条或全量历史**统一分段**批量扫描，支持预览估算（Dry Run）、暂停与断点续扫。
4. **多维度过滤与强一致去重**：支持文件大小、视频时长、分辨率、跳过 GIF 动图、关键词包含/排除、正则表达式过滤；支持实时/历史统一的持久化 MediaGroup 多视频合集归并；配合事务化三级去重与 `RENAME_NOREPLACE` 防覆盖发布杜绝重复下载与数据覆盖。
5. **规范归档与飞牛影视适配**：按来源分目录落盘、基于消息正文与日期规范命名；调用经校验的系统 `ffmpeg` 截取高清视频封面并生成兼容飞牛影视（Kodi / Emby 标准）的 `.nfo` 元数据（支持剧集/电影/平铺三种布局模式），支持媒体资产独立重试生成。
6. **NAS 原生 Web 管理界面**：按飞牛官方应用入口规范注册桌面图标，具备 HTTPS/安全传输边界、硬化首次初始化、管理员密码鉴权、实时下载进度与速率、队列控制、订阅管理、历史扫描与脱敏诊断日志。

### 1.2 非目标与首版边界（YAGNI）
- 首版聚焦**单 Telegram 账号绑定运行**（绑定 `telegram_user_id` 防误切账号污染队列；表结构预留 `account_id` 便于日后扩展）。
- **引擎能力诚实契约（基于 `tdl v0.20.4` 源码核查）**：`tdl v0.20.4` 提供的是**批次级已完成任务恢复**（`--continue` 记录已完成任务逻辑位置，未完成文件重新创建），**不提供单文件字节级断点续传**；因此首版默认禁用单文件中途强制抢占，以动态微批次 + 可选双独立会话模式解决并发响应问题。
- **首版禁用加密 Desktop `tdata` 导入**：因 `tdl v0.20.4` 仅支持命令行 `-p/--passcode` 传递锁屏密码（会暴露于 `/proc/<pid>/cmdline`），首版禁用加密 Desktop 导入；无密码 Desktop 导入仅作为高级可选项提供并严格隔离副本所有权。
- 不做视频转码、水印去除或在线播放器（播放交由飞牛影视与飞牛文件管理器原生承担）。
- 引擎层通过统一 `TelegramEngine` 接口抽象：首版内置 `tdl`（`v0.20.4`）生产引擎与 `mock` 测试引擎；未来若需要单文件字节级续传或毫秒级推送，可平滑扩展其他引擎实现而不改动上层业务。

---

## 2. 总体架构与模块边界

整个 `.fpk` 内含两个零依赖静态 Linux 二进制：`tg-fnos-dl`（Go 控制面，内嵌 Vue 3 前端构建产物）与 `tdl`（锁定版本 `v0.20.4`，构建期校验 SHA256），完全免 Docker（包体目标经 Phase 0 实机构建基准测定）。Go 控制面内部拆分为 11 个职责清晰、通过 Go Interface 协作的 `internal/` 模块：

```mermaid
flowchart LR
    UI["Web UI (内嵌 Vue 3 SPA)"] <-->|HTTPS/REST + WebSocket| Server["server (HTTP/TLS + WS + 鉴权/CSRF)"]
    Server --> Store["store (SQLite WAL 单写连接 + 事务去重)"]
    Server --> Engine["engine (TelegramEngine / tdl 公平协调器)"]
    Server --> Poller["poller (定时增量监听)"]
    Server --> Scan["scanner (全模式分段历史扫描)"]
    Server --> DL["downloader (批次调度 + 完成校验 + 原子发布)"]

    Engine <-->|PTY/CLI + 进程组隔离 + HOME 隔离| TDL["tdl v0.20.4 (免 api_id + 多线程)"]
    TDL <-->|独立 BoltDB 与 0700 HOME| TDLData["TRIM_PKGVAR/tdl_home/<ns>"]

    Poller --> Engine
    Scan --> Engine
    Poller --> Rule["ruleengine (纯无状态过滤 + 清洗 + 模板)"]
    Scan --> Rule
    Rule -->|判定结果| Store
    Store -->|领微批次任务| DL
    DL --> Engine
    TDL -->|写入未验证临时文件| Tmp["TRIM_PKGVAR/tmp/batch_xxx"]
    DL -->|完成校验 + SHA256 + RENAME_NOREPLACE + fsync| FS["NAS 共享目录 / 飞牛影视目录"]
    DL --> Media["media (幂等 ffmpeg 截帧 + NFO 生成)"]
    Media --> FS
```

### 各模块职责与依赖契约

| 模块 | 职责 | 对外核心能力 | 直接依赖 |
| :--- | :--- | :--- | :--- |
| `internal/config` | 加载 `TRIM_*` 环境变量、运行模式（`production`/`development`）、主密钥与安全路径探针 | 配置读写、`ffmpeg`/`tdl` 可信路径校验、防符号链接目录探针 | 无 |
| `internal/redact` | 统一敏感信息脱敏管道（代理密码、手机号、验证码、2FA、JWT、会话令牌） | `RedactString`/`RedactMap`/日志 Hook | 无 |
| `internal/store` | SQLite WAL 持久化（单写连接 + 只读连接池）、迁移、事务化去重入队与恢复状态读写 | `EnqueueOrRetryTx`、合集缓冲事务、批次与分集号持久化 | `modernc.org/sqlite` |
| `internal/auth` | Web 后台管理员密码鉴权、令牌版本失效、防爆破锁定与 CSRF 校验 | bcrypt 校验、JWT Cookie + `token_version`、Origin/CSRF 中间件 | `store` |
| `internal/engine` | `TelegramEngine` 接口与 `tdl`（`v0.20.4`）/ `mock` 实现、三级公平时间片调度、进程组生命周期与双独立会话管理 | `LoginQR`/`LoginCode`/`ListDialogs`/`ExportMessages`/`DownloadBatch`/`ProbeAuth`/`TestProxy` | `config`, `redact`, `creack/pty` |
| `internal/poller` | 订阅源增量轮询、空频道初始化水位、有界分段追赶与合集入缓冲 | `Start`/`Stop`/`TriggerNow`/`ReloadSources` | `engine`, `ruleengine`, `store` |
| `internal/scanner` | 全模式分段历史扫描、队列高水位背压、Dry Run 估算与断点游标推进 | `StartScan`/`PauseScan`/`ResumeScan`/`PreviewScan` | `engine`, `ruleengine`, `store` |
| `internal/ruleengine` | **纯无状态**过滤判定、MediaGroup 标题继承与有效视频编号、安全文件名截断与模板渲染 | `EvaluateGroup(group, rule) -> []RuleResult`、`RenderPath(...)` | 无外部 I/O 与数据库依赖 |
| `internal/downloader` | 微批次构建、完成态验证与 SHA-256 指纹计算、分卷容量核算、Write-Ahead Intent、`RENAME_NOREPLACE` + `fsync` 原子发布与崩溃恢复 | `Start`/`PauseTask`/`CancelTask`/`RetryTask`/`RecoverOnStartup` | `engine`, `store`, `media` |
| `internal/media` | 飞牛影视适配：幂等 `ffmpeg` 截帧封面与原子写入 `.nfo` XML，支持独立重试 | `GenerateAssets(task, finalPath, mode)`、`RegenerateAssets(taskID)` | 系统 `ffmpeg`（可选降级） |
| `internal/server` | HTTP/HTTPS REST API、Origin 校验的 WebSocket、定向登录事件推送与内嵌 SPA | 监听 `TRIM_SERVICE_PORT`（默认 `18880`） | 上述业务服务接口 |

---

## 3. 飞牛 NAS（fnOS）原生 `.fpk` 集成与合规设计

### 3.1 `.fpk` 打包目录结构
构建脚本交叉编译 `tg-fnos-dl`（`CGO_ENABLED=0`），按架构拉取锁定版本 `tdl v0.20.4`（强制校验官方 Release SHA256），连同第三方许可证文件经 `fnpack build` 分别产出 `x86` 与 `arm` 安装包：

```text
fpk/
├── manifest                     # 应用元数据（INI 格式）
├── ICON.PNG                     # 64x64 图标
├── ICON_256.PNG                 # 256x256 高清图标
├── THIRD_PARTY_LICENSES/
│   ├── tdl-LICENSE              # tdl v0.20.4 GNU AGPL v3 全文与来源/校验和清单
│   └── NOTICE.txt               # 第三方组件版本、校验值与对应源码获取说明
├── config/
│   ├── privilege                # run-as=package（最小权限专用用户，不申请 root）
│   └── resource                 # data-share 默认共享文件夹声明
├── wizard/
│   └── install                  # 安装向导：必填初始 Web 管理员密码 + 可选无密代理地址
├── cmd/
│   ├── main                     # 生命周期脚本：start / stop / status（含 flock 防重入）
│   └── install_callback         # 安装时将向导参数写入 TRIM_PKGVAR/init.json（权限 0600）
└── app/
    ├── bin/
    │   ├── tg-fnos-dl           # Go 控制面单二进制（内嵌 web/dist）
    │   └── tdl                  # 锁定版本 v0.20.4 的 tdl 静态二进制
    └── ui/
        ├── config               # 飞牛桌面图标与管理员可见性锁定声明
        └── images/
            ├── icon_64.png
            └── icon_256.png
```

### 3.2 关键配置文件规范

1. **`manifest`**：
   ```ini
   appname = tg-fnos-dl
   version = 1.0.0
   display_name = TG 视频下载器
   desc = 飞牛 NAS 原生免 API 凭证 Telegram 视频自动同步、历史批量下载与飞牛影视归档工具
   source = thirdparty
   platform = x86
   os_min_version = 1.2.0
   service_port = 18880
   checkport = true
   ctl_stop = true
   desktop_uidir = ui
   desktop_applaunchname = tg-fnos-dl.main
   ```
   *(ARM64 打包时将 `platform` 设为 `arm`。端口由 `manifest.service_port` 配合 `checkport = true` 固定托管。)*

2. **`config/resource`**（默认下载共享文件夹）：
   ```json
   {
     "data-share": {
       "shares": [
         {
           "name": "tg-fnos-dl",
           "description": "Telegram 视频默认下载与归档目录"
         }
       ]
     }
   }
   ```

3. **`config/privilege`**（最小权限运行）：
   ```json
   {
     "defaults": {
       "run-as": "package"
     }
   }
   ```

4. **`app/ui/config`**（遵循飞牛官方 `app-entry` 管理员锁定规范）：
   ```json
   {
     ".url": {
       "tg-fnos-dl.main": {
         "title": "TG 视频下载器",
         "icon": "images/icon_{0}.png",
         "type": "iframe",
         "protocol": "http",
         "port": "18880",
         "url": "/",
         "allUsers": false,
         "control": {
           "accessPerm": "readonly"
         }
       }
     }
   }
   ```
   - `allUsers: false` 与 `control.accessPerm: "readonly"` 共同锁定桌面图标仅管理员可见且不可被非预期篡改。
   - **重要安全边界**：隐藏桌面图标不等于关闭服务端口。独立端口服务必须依赖强制的 Web 管理员登录鉴权与 HTTPS/反代传输保护（见 7.1 节）。

### 3.3 路径隔离、权限安全边界与升级/卸载留存策略
- **应用状态目录（`TRIM_PKGVAR`，统一 `0700` 权限）**：
  - `${TRIM_PKGVAR}/app.lock`：单实例排他文件锁（防止重复启动）。
  - `${TRIM_PKGVAR}/db/app.db`：SQLite 数据库与 WAL/SHM 文件。
  - `${TRIM_PKGVAR}/secret.key`：首次启动生成的 32 字节随机主密钥（权限 `0600`），用于 AES-256-GCM 加密代理凭据。
  - `${TRIM_PKGVAR}/init.json`：安装向导写入的初始参数（权限 `0600`），主程序首次启动消费（密码 `bcrypt` 哈希入库、配置加密入库）后立即删除；**生产模式（`APP_ENV=production`）下若缺失 `init.json` 且数据库无管理员密码，默认拒绝开放 Web `/setup` 页面**（返回 `503` 并引导通过飞牛重装或 CLI `tg-fnos-dl reset-password` 初始化），仅显式设置 `APP_ENV=development` 时开放本地开发初始化页。
  - `${TRIM_PKGVAR}/tdl_home/<namespace>/`：`tdl` 子进程专用隔离 `HOME` 与工作目录（权限 `0700`），内含 `.tdl/`、BoltDB `data/` 与 `tdl` 自身日志，**彻底阻止 `tdl` 写入系统真实用户 `$HOME`**（核查自 `tdl v0.20.4` `consts.go:8-24`、`root.go:74-80`）。
  - `${TRIM_PKGVAR}/tmp/`：仅存放应用自有下载临时文件、导出 JSON 与临时导入副本；严格限制清理逻辑只操作 `${TRIM_PKGVAR}/tmp/` 与数据库中明确登记的 `staging_path`。
  - `${TRIM_PKGVAR}/logs/app.log`：经 `internal/redact` 脱敏的轮转日志（单文件 20MB，最多保留 5 份）。
- **视频落盘目录与文件系统安全边界**：
  - 默认目标为 `${TRIM_DATA_SHARE_PATHS%%:*}`；用户可在飞牛「系统设置 → 应用 → TG 视频下载器 → 文件夹权限」额外授权已有飞牛影视共享目录。
  - **目录授权白名单与防符号链接逃逸**：`/api/fs/browse`、订阅源目标目录与任何导入路径均须先经 `filepath.EvalSymlinks` 解析真实路径，强制校验其落在已批准根目录白名单内（`TRIM_DATA_SHARE_PATHS` 及已授权的 `/vol*` 共享根目录），禁止通过符号链接逃逸至系统敏感目录。
  - **排他随机写探针**：保存目标目录前的写权限探测使用 `os.CreateTemp(dir, ".tg-fnos-dl-probe-*")`（`O_CREATE|O_EXCL`）创建并精准删除自身句柄文件，绝不误删用户已有的 `.write_test`。
- **升级与卸载数据留存矩阵**：
  - **应用升级**：保留 `${TRIM_PKGVAR}`（数据库、主密钥、已登录 `tdl` 会话）及全部 NAS 共享目录中的已归档视频；自动执行幂等 SQLite Schema 迁移。
  - **应用卸载**：删除 `TRIM_APPDEST` 程序本体；`${TRIM_PKGVAR}` 按飞牛卸载选项保留或清理；**任何情况下绝不删除 NAS 共享目录中已落盘归档的视频、封面与 `.nfo` 文件**。

### 3.4 进程组生命周期与孤儿回收（`cmd/main` + 内核约束）
- **`cmd/main`**：
  - `start`：使用 `flock` 保护 `${TRIM_PKGVAR}/app.lock`，注入 `APP_ENV=production`、`TDL_BIN=${TRIM_APPDEST}/bin/tdl` 拉起主进程并写 PID 文件，轮询 `/api/health` 确认监听就绪。
  - `stop`：核验 `/proc/$PID/cmdline` 确认为 `tg-fnos-dl`（防止 PID 重用误杀其他进程）后发送 `SIGTERM`，主进程停止调度并向活跃子进程组发信号、刷新 SQLite WAL（最长等 15s），超时再 `SIGKILL` 主进程组。
  - `status`：同时校验 PID 文件存在且 `/proc/$PID/cmdline` 匹配 `tg-fnos-dl`，存活返回 `0`，否则返回 `3`。
- **防孤儿 `tdl` 死锁 BoltDB**：Go 控制面拉起每个 `tdl` / `ffmpeg` 子进程时统一设置 Linux `SysProcAttr{Setpgid: true, Pdeathsig: unix.SIGKILL}`。即使主进程遭遇 `SIGKILL` 或 OOM 被强杀，Linux 内核也会立即终止其子进程组并释放 BoltDB 文件锁；取消/超时场景则直接向 `-pgid` 发送信号确保子进程树完整退出。

### 3.5 第三方开源许可证合规交付（GNU AGPL v3）
- 官方 `tdl v0.20.4` 采用 **GNU AGPL v3** 许可证：
  - 仅用于个人 NAS 本地自用不涉及公开分发义务。
  - 若对外公开分发包含 `tdl` 二进制的 `.fpk` 安装包，正式发布门禁强制要求：在包内附带 `THIRD_PARTY_LICENSES/tdl-LICENSE` 全文、版本来源与 SHA256 清单、对应版本源码获取方式，并依据实际分发模式遵守 AGPL v3 合规义务（若未来需要完全闭源商业分发，须改用独立下载/用户自备引擎或替换为自研引擎）。

---

## 4. `tdl v0.20.4` 引擎契约、公平调度与核心数据流

### 4.1 引擎能力契约与双会话 / 公平时间片调度
结合 `tdl v0.20.4` 源码事实（`dl.go:157-213`、`iter.go:244-270`、`progress.go:56-83`），系统采用诚实的引擎契约与**单会话公平调度 + 可选双独立会话并行**两种运行模式：

1. **模式 1（默认）：单会话分级公平时间片调度**
   - **能力边界**：`tdl v0.20.4` 支持**批次级已完成任务恢复**，**不支持单文件字节级断点续传**；因此**默认禁止在单文件下载中途强制中断抢占**，避免低速网络下 4GB 视频反复重下。
   - **三级公平调度（带时间上限与背压）**：
     - **Tier 1（交互操作）**：登录控制、手动刷新对话列表、手动触发检查。设置连续配额上限（最多连续执行 2 次即让出），单次调用强超时（`chat ls <= 60s`、登录交互 `<= 180s`）。
     - **Tier 2（定时增量轮询 `poller`）**：在下载微批次边界穿插执行，单次导出有界分段（最多 2000 条 ID，硬超时 `120s`）。
     - **Tier 3（历史扫描 `scanner` vs 微批次下载 `downloader`）**：
       - **全部历史扫描模式**（`all`、`date_range`、`msg_id_range`、`recent_n`）统一按有界切片执行（单次切片硬超时 `120s`），与下载微批次按 **1 切片 : 1 微批次** 交替推进，既保轮次公平也保时间上界。
       - **队列背压保护**：当 `pending` 队列深度超过高水位（默认 `200` 条）自动暂停历史扫描，消化至低水位（默认 `100` 条）再恢复。
       - **限流即时释放锁**：检测到 `FLOOD_WAIT` 时立即结束当前子进程并**释放协调器执行槽位**，仅记录退避时间点，绝不持锁空等。
   - **动态微批次与显式轮询 SLA**：
     - 根据 EWMA 实测下载速率动态控制微批次目标总耗时 `<= 600s`、最多 `max(global_limit * 2, 4)` 条任务；超过预算的单一大文件单独成批。
     - Web UI 与 API 明确展示「配置轮询周期（`poll_interval_sec`）」与「实际轮询延迟（`actual_poll_lag_sec`）」；大文件下载期间顶部状态栏提示「大文件传输中，轮询将在本批次完成后执行」，并引导按需开启双独立会话模式。

2. **模式 2（高级推荐，解决大文件阻塞轮询）：双独立会话并行模式**
   - 用户使用**同一个 Telegram 账号**分别独立扫码登录两个隔离命名空间：
     - `control`（`${TRIM_PKGVAR}/tdl_home/control`）：专责定时轮询、历史扫描、对话列表查询。
     - `download`（`${TRIM_PKGVAR}/tdl_home/download`）：专责 `tdl dl` 多线程下载。
   - 两个命名空间在 Telegram 侧属于两个合法独立设备会话（各自拥有独立 AuthKey 与独立 BoltDB），**彻底消除大文件下载对轮询和扫描的任何阻塞**。
   - 强制校验：开启双会话时自动核验两个命名空间登录的 `telegram_user_id` 必须完全一致，否则拒绝启用。

### 4.2 代理安全传递、凭据零命令行暴露与全链路脱敏
- **零命令行明文凭据原则**：
  - 代理地址（含 `username:password`）优先通过子进程环境变量传递（Linux `/proc/<pid>/environ` 默认 `0400` 仅应用用户可读），在 Phase 0 实测核验 `tdl v0.20.4` 支持的环境变量名（如 `ALL_PROXY` / `HTTP_PROXY` / `TDL_PROXY`）；若实测确认 `tdl` 仅认 `--proxy` 且上游代理需要账号密码，则首版在未通过可验证的隔离方案前禁止明文凭据走命令行（触发第 10 章硬停止门禁或仅放行无密码代理，绝不把明文密码写入 world-readable 的 `/proc/<pid>/cmdline` 或开放未认证本机端口）。
  - Desktop 锁屏密码因 `tdl v0.20.4` 仅支持命令行 `-p`，首版直接**禁用加密 Desktop 导入**，不以风险提示代替凭据保护。
- **全链路日志脱敏（`internal/redact`）**：
  - 覆盖控制面结构化日志、SQLite `audit_logs`、WebSocket 事件及诊断导出包。
  - PTY 原始交互字节流**严禁原样落盘**；`tdl` 自身产生在 `tdl_home/<ns>/` 下的原生日志默认关闭调试级别、定期截断清理，且诊断导出包收集前强制经 `internal/redact` 脱敏扫描。
- **三层代理连通性检测**：
  - ① 代理主机 TCP 可达与代理认证校验 → ② 经代理连 Telegram DC 入口 TCP/RTT 测速 → ③（已登录态下）经 `tdl` 执行一次真实轻量化 RPC 校验，避免“测速通但真实会话不通”。

### 4.3 免 `api_id` 登录状态机与账号严格绑定

```mermaid
stateDiagram-v2
    [*] --> LoggedOut: 无有效 tdl 会话
    LoggedOut --> QRWaiting: 发起 QR 扫码 (推荐主路径, tdl login -T qr)
    LoggedOut --> CodeWaiting: 手机号登录 (tdl login -T code)
    LoggedOut --> DesktopImporting: 导入无密码 Desktop tdata (高级可选)
    QRWaiting --> LoggedIn: 手机确认 (无 2FA)
    QRWaiting --> PasswordRequired: 手机确认 (需 2FA 云密码)
    CodeWaiting --> LoggedIn: 验证码通过 (无 2FA)
    CodeWaiting --> PasswordRequired: 验证码通过 (需 2FA 云密码)
    DesktopImporting --> AccountSelect: 检测到多账号或退出原会话提示
    AccountSelect --> LoggedIn: 用户完成选择并确认
    DesktopImporting --> LoggedIn: 单账号无密码导入成功
    PasswordRequired --> LoggedIn: 2FA 验证通过
    LoggedIn --> AccountCheck: 探测当前 telegram_user_id
    AccountCheck --> Ready: 与 bound_telegram_user_id 一致 (或首次绑定)
    AccountCheck --> AccountMismatch: 与已绑定账号不一致 (自动暂停旧源与旧队列)
    Ready --> LoggedOut: 用户登出 / 会话失效
```

- **登录主次策略**：
  1. **独立 QR 二维码登录（主推）**：后端经 PTY 启动 `tdl login -T qr`（隔离 `HOME` 与 `--storage`），解析登录令牌/二维码并通过定向 WebSocket 仅推送给发起该登录请求的已认证管理员会话；若遇 2FA 则定向弹窗经 PTY stdin 注入。
  2. **手机号验证码 + 2FA（备选）**：Web 分步输入手机号、验证码与 2FA 密码，经 PTY 状态机桥接 `tdl login -T code`，带 180s 硬超时与随时取消回收子进程组。
  3. **无密码 Desktop 导入（高级可选，默认折叠）**：仅允许未设本地锁屏密码的 `tdata`；明确覆盖 `desktop.go:67-100` 的多账号选择与“是否登出原 Desktop”提示；若用户上传 zip 须校验解压总量（<=200MB）、文件数（<=500）且拒绝符号链接/路径穿越，解压于应用自有临时目录并在导入后仅删除该自有临时目录；若用户选择共享目录路径，**只读复制到自有临时目录后导入，绝不删除或修改用户原件**。
- **轻量登录态与身份探测**：替代原 `chat ls -f "false"`（会遍历全部对话且拿不到本人身份），改用对「收藏夹 Saved Messages」执行 `tdl chat export -T last -i 1 --all`（单次 RPC，顶层 `id` 即当前登录用户数字 ID，具体由 Phase 0 验证），校验并持久化 `bound_telegram_user_id`。若检测到切换为其他 Telegram 账号，自动将旧订阅源与旧任务置为 `paused`（`pause_reason = 'account_mismatch'`），防止跨账号误操作。

### 4.4 统一带类型 Peer 标识与精准增量同步（`poller` & `scanner`）
- **带类型内部 Peer 标识（消除 Telegram 跨类型数字 ID 碰撞）**：
  - Telegram 官方文档明确用户、普通群组与频道的数字 ID 空间相互独立可能重叠。系统全链路使用规范化 **`peer_key`** = `<peer_type>:<raw_peer_id>`（例如 `saved:12345`、`user:12345`、`chat:67890`、`channel:100123456`），贯穿 `tg_dialogs_cache`、`sources`、`pending_media_groups`、`download_tasks`、`downloaded_index` 与临时下载子目录映射；同时在 Phase 0 核验 `tdl` `tutil.go:94-117` 对数字 ID 的解析顺序，确保向 `tdl -c` 传递无歧义标识（如优先使用已解析类型或准确格式）。
- **无漏消息、无溢出的增量水位算法（`poller`）**：
  - 分离 `watermark_initialized`（布尔）与 `last_seen_msg_id`（整型）：
    - `watermark_initialized = false` 时首次初始化：执行 `tdl chat export -c <target> -T last -i 1 --all`；若返回非空则记录最新消息 ID 并将 `watermark_initialized = true`；若为空频道（返回 0 条）则记录 `last_seen_msg_id = 0` 且 `watermark_initialized = true`——此后第一条真实视频到达时绝不会被当成基准消息跳过。
    - 后续增量轮询：先用 `-T last -i 1 --all` 获取当前真实最新 `latest_id`（若 `latest_id <= last_seen_msg_id` 直接结束，零浪费）；否则按**有界窗口** `[last_seen_msg_id + 1, min(last_seen_msg_id + 2000, latest_id)]` 配合 **`--all --with-content --raw`** 导出（完全避开 `2147483647` 在 `export.go:110-117` 加 `+1` 溢出的隐患，同时确保纯文本期间也能推进水位）。
- **全模式分段历史扫描（`scanner`）**：
  - 所有 4 种模式（`all`、`date_range`、`msg_id_range`、`recent_n`）均先探测目标区间上下界，统一拆分为每段不超过 `2000` 条 ID（或有界时间窗）的切片分批执行；`recent_n` 在 UI 显式说明按 `--all` 原始消息条数定位区间（或用户可选媒体消息条数），Dry Run 固定上界 `latest_id` 与规则版本快照并提示实盘可能因消息增删存在微小差异。
- **实时与历史统一的持久化 MediaGroup 归并（`pending_media_groups`）**：
  - 无论来自 `poller` 还是 `scanner`，导出消息均先按 `msg_id ASC` 规范化排序，再按 `grouped_id` 合并进独立的 `pending_media_groups` 表（与游标推进、任务入队处于**同一个 `BEGIN IMMEDIATE` 事务**，彻底消除重启丢失缓冲或跨边界截断）。
  - **混合媒体合集规则**：主 `caption` 可从组内任意成员（含首条图片/文本消息）继承；`part_index / part_total` 仅对组内**通过过滤的有效视频成员**按 `msg_id ASC` 连续编号（`P01/03`–`P03/03`）。
  - **确定性刷新条件**：新分段/新轮询中出现非该 `grouped_id` 的更大 `msg_id`、扫描抵达终点、或距离 `last_seen_at` 超过 15 秒（实时模式）即触发原子归并入队并清理缓冲行。

### 4.5 持久化微批次调度、可信完成校验与断电安全发布（`downloader`）

```mermaid
sequenceDiagram
    participant Sched as Scheduler (微批次调度器)
    participant DB as SQLite (单写连接 / BEGIN IMMEDIATE)
    participant Engine as tdl Engine (公平协调器 / 进程组)
    participant Tmp as TRIM_PKGVAR/tmp/batch_<id>
    participant FS as NAS 影视共享目录
    participant Media as Media (ffmpeg + NFO)

    Sched->>Sched: 按卷独立核算 tmp/target 剩余空间 (不扣未验证文件)
    Sched->>DB: 创建 download_batches 并固化有序清单 + 任务 attempt_id
    Sched->>Tmp: 按 peer_key 写出有序 chat_<n>.json 清单 (同批严禁不同 peer_key 撞同一数字 DialogID)
    Sched->>Engine: 申请下载槽位并启动 tdl dl (Setpgid + Pdeathsig)
    par 每 500ms 进度与运行期空间监控
        Sched->>Tmp: 解析 PTY 进度 (兜底查 Blocks*512) + 检查剩余空间
        Sched-->>Sched: 更新 EWMA 与 WebSocket 进度
    and tdl 多线程拉取
        Engine->>Tmp: 写入 <dialog_id>_<msg_id>.<ext>
    end
    Engine-->>Sched: 进程退出 (记录退出码与单任务完成事件)
    loop 每个经引擎正确认完成的任务
        Sched->>Tmp: 核验大小 == file_size 并单次顺序计算 verified_sha256
        Sched->>DB: 写入 download_verified_at / verified_sha256 / publish_state='verified'
        Sched->>DB: 预分配并持久化 intended_final_path / staging_path / season_year / episode_num (publish_state='intent_persisted')
        Sched->>FS: fsync(文件) -> RENAME_NOREPLACE (跨卷先拷贝至任务唯一 staging_path) -> fsync(父目录)
        Note right of FS: 若遇 EEXIST: 用 verified_sha256 执行 L3 判定，新路径先持久化再重试发布
        Sched->>DB: 更新 publish_state='published' / final_path
        Sched->>Media: 幂等生成高清封面与原子写 .nfo (publish_state='assets_done')
        Sched->>DB: 单一事务写入 downloaded_index + status='completed' + publish_state='committed'
        Sched->>Tmp: 清理已提交任务的临时文件
    end
```

- **三态文件严格区分与可信完成校验**：
  - 严格区分：① 引擎写入中的未验证临时文件、② 经引擎明确确认完成且计算完 `verified_sha256` 的**已验证产物**、③ 已发布至目标目录的归档文件。
  - **严禁仅凭 `stat.Size == file_size` 判定下载完成**（多线程乱序写末尾分片可在中间仍缺洞时提前撑大逻辑大小）。只有同时满足「`tdl` 进程对该任务给出正面完成证据（退出码 `0` 或非交互完成日志确认）+ 文件字节数 `== file_size`」后，才顺序读取一次计算 `verified_sha256` 并持久化 `download_verified_at`、`verified_size`、`verified_sha256`、`publish_state = 'verified'`。
- **断电持久化发布顺序（防覆盖 + 防目录项丢失）**：
  1. 持久化落盘意图：`intended_final_path`、`staging_path`（强制包含任务与代次唯一标识 `.<base>.tgdl_<task_id>_<attempt_id>.tmp`）、以及 `tvshow` 模式的 `season_year`/`episode_num`（首次分配后永久复用，不再重领）。
  2. 对待发布文件执行 `fsync(file)`；同卷发布使用 Linux **`renameat2(..., RENAME_NOREPLACE)`**（绝不用会静默覆盖的普通 `os.Rename`）；若返回 `EXDEV`（即使 `Fsid` 相同也可能因挂载/子卷边界触发），**立即重新核算目标卷剩余空间**，满足要求后流式复制至 `staging_path`、核验字节数、`fsync(staging_path)` 再执行同目录 `RENAME_NOREPLACE`。
  3. 若目标文件系统不支持 `RENAME_NOREPLACE`（`ENOSYS`/`EINVAL`），降级使用 POSIX 原子 `link(2)` + `unlink(2)`（`link` 遇目标存在必返回 `EEXIST` 不覆盖）；若亦不支持，则安全失败并记录明确错误，绝不静默覆盖。
  4. 遇到 `EEXIST` 冲突时，使用已持久化的 `verified_sha256` 与目标现有文件执行 L3 判定；若需追加 `_{msg_id}` 后缀，**必须先将新 `intended_final_path` 持久化到 SQLite，再重试 `RENAME_NOREPLACE`**。
  5. 发布成功后对目标父目录（同卷时含源父目录）执行 **`fsync(dir)`**，再推进 `publish_state = 'published'` → 幂等执行 `media.GenerateAssets` → 单一 `BEGIN IMMEDIATE` 事务提交 `downloaded_index` 与 `status = 'completed'` → 最后清理来源临时文件。
- **暂停、取消与批次代次隔离**：
  - 为 `download_tasks` 引入 `pause_reason`（`none`/`user`/`disk_low`/`storage_unavailable`/`account_mismatch`/`auth_expired`）与递增 `attempt_id`。所有异步状态推进均以 `WHERE id=? AND attempt_id=? AND batch_id=?` 乐观围栏校验，旧批次迟到事件绝不覆盖新状态。
  - 系统自动恢复磁盘空间或存储挂载时，**仅恢复对应系统原因暂停的任务**，绝不误恢复 `pause_reason = 'user'` 的任务。
  - 单任务暂停策略透明化：若目标任务已在当前批次活跃下载中，默认「等待本批完成后不继续重试（软暂停）」，同时提供「立即中断当前批次」操作（明确告知：已完成兄弟任务会立即校验并落盘，未完成兄弟任务标记为高优 `pending` 从头重下）。
- **分卷精细磁盘容量核算（含运行期监控）**：
  - 每次组批前按 `statfs.Fsid` 区分同卷/跨卷核算剩余空间，**不扣减任何未验证临时文件**，并为 NFO/封面预留额外余量（每批 `+50MB`）。
  - 下载运行期每 15 秒巡检各活跃卷剩余容量，发现外部写入导致逼近保留阈值（默认 2GB）时暂停后续新批次调度并推送告警。

---

## 5. 过滤规则、归档命名、去重与飞牛影视适配

### 5.1 多维度可组合过滤规则（纯无状态 `ruleengine`）
支持**全局默认规则**与**单订阅源覆盖规则**（未覆盖项继承全局默认），按以下顺序短路判定，跳过原因写入 `audit_logs`：
1. **媒体类型**：仅接受视频（`DocumentAttributeVideo` / `mime_type` 为 `video/*` / 扩展名属于 `.mp4/.mkv/.mov/.webm/.ts/.avi/.m4v`）；默认跳过动图 GIF（`DocumentAttributeAnimated`），可按源开启。
2. **文件大小**：`min_size_mb`（默认 `5 MB`）与 `max_size_mb`（默认 `0` 不限）。
3. **视频时长**：`min_duration_sec`（默认 `10s`）与 `max_duration_sec`（默认 `0` 不限）。
4. **最低分辨率（可选）**：`min_height`（默认 `0` 不限，可设 `720`/`1080`）。
5. **关键词与正则**（同时匹配消息 `caption` 与原始文件名）：`exclude_keywords` → `exclude_regex` → `include_keywords`。

### 5.2 统一事务化三级去重机制（全入口一致，无重试旁路）
去重逻辑由 `internal/store` 在 **`BEGIN IMMEDIATE` 单写事务**中统一执行，**覆盖轮询入队、历史扫描入队、以及所有 `failed -> retry` 入口**：
- **L1 — 消息级去重（`(peer_key, msg_id)`）**：
  - `downloaded_index` 建唯一索引 `(peer_key, msg_id)`（支持用户显式勾选「强制重下」时先清除或绕过旧索引）。
  - `download_tasks` 建部分唯一索引：
    ```sql
    CREATE UNIQUE INDEX uq_active_download
    ON download_tasks(account_id, peer_key, msg_id)
    WHERE status IN ('pending', 'downloading', 'paused', 'moving');
    ```
  - 失败任务重试进入 `pending` 前，在同一个 `BEGIN IMMEDIATE` 事务中重新校验 `downloaded_index` 与 `uq_active_download`，彻底杜绝重试绕过。
- **L2 — Telegram 文件指纹去重（`tg_file_unique_id`）**：
  - 基于 `raw` 元数据中的 `dc_id:document_id` 生成指纹。
  - 当未开启“允许跨频道重复”时，在同一个 `BEGIN IMMEDIATE` 事务中同时查询 `downloaded_index` **与活跃中的 `download_tasks`**（由部分索引 `idx_active_file_uid` 加速），覆盖入队与重试全路径。
- **L3 — 落盘文件名冲突与防覆盖校验**：
  - 正常无冲突路径零额外校验开销；仅当 `RENAME_NOREPLACE` 返回 `EEXIST` 时触发：
    1. 目标文件大小与 `verified_size` 不同 → 直接生成 `_{msg_id}`（或 `_{msg_id}_{n}`）新路径，**持久化后重试发布**，保留双文件。
    2. 目标文件大小相等 → 计算现有目标文件的 SHA-256 并与任务已持久化的 `verified_sha256` 比对：
       - **SHA-256 一致**：确认为相同内容文件，释放临时文件并把现有路径补录进 `downloaded_index`。
       - **SHA-256 不一致或校验异常**：严禁覆盖或跳过，生成后缀新路径、先持久化再重试发布，同时保留两个文件并记入审计日志。
- **已删文件检测与主动重下**：提供「检查缺失文件」与「强制重新下载」操作，允许用户删除 NAS 上某条已下载视频后显式重新拉取而不被永久索引死锁。

### 5.3 智能命名模板与预留预算的安全截断
- **标题提取优先级**：① 归并后主 `caption` 首行有效文本（剥离纯 URL 行与过长末尾 `#hashtag`）→ ② Telegram 原始文件名（去扩展名）→ ③ 回退 `Video_{msg_id}`。
- **模板变量**：`{channel}`、`{year}`、`{month}`、`{date}`（`YYYY-MM-DD`）、`{msg_id}`、`{title}`、`{part}`（合集有效视频为 `P01`/`P02`，单视频为空）、`{ext}`。
- **先留余量再截断（防止截断破坏唯一性）**：先替换非法字符 `/ \ : * ? " < > |`、去除控制字符与 `..`、剥离首尾点号空白，并将 `{channel}` 限制在 `<= 64` UTF-8 字节内；随后按模板计算固定部分及附加后缀预算（扩展名 + 最坏冲突后缀 `_2147483647_99` + 媒体附属后缀 `-poster.jpg` / `-thumb.jpg` 共保留 `45` 字节），仅对 `{title}` 执行 UTF-8 字符边界安全截断，确保完整文件名始终 `<= 240` 字节且 `{msg_id}` 与 `{part}` 永不被截断！

### 5.4 飞牛影视深度适配（目录布局 + 封面 + NFO）
按订阅源可选择 3 种落盘布局模式：
1. **频道剧集模式（`tvshow`，推荐持续更新频道）**：
   ```text
   <目标目录>/<频道名>/
   ├── tvshow.nfo
   ├── poster.jpg                                    # 首集自动生成，支持 Web UI 替换
   └── Season 2026/
       ├── <频道名> S2026E0001 - <标题>.mp4
       ├── <频道名> S2026E0001 - <标题>.nfo            # <episodedetails>
       └── <频道名> S2026E0001 - <标题>-thumb.jpg
   ```
   - **分集编号语义明确**：`E0001` 按该频道对应发布年份的**首次落盘分配顺序**从 `source_season_counters` 原子递增并永久持久化到 `download_tasks`（历史补录若需严格按时间编号，按时间正序扫描即可；单集 `<aired>` 字段始终保留原始发布日期）。
2. **独立影片文件夹模式（`movie`，适合长片/独立视频）**：`<目标目录>/<频道名>/<YYYY-MM-DD>_<标题>_<msg_id>/` 下包含同名 `.mp4`、`.nfo`（`<movie>`）、`poster.jpg`（10% 截帧）与 `fanart.jpg`（35% 截帧）。
3. **平铺简洁模式（`flat`，适合“其他视频”库）**：`<目标目录>/<频道名>/` 下直接存放视频及可选同名 `.nfo` / `-poster.jpg`。

#### 封面生成、可信 `ffmpeg` 校验与独立重试
- 启动时依次探测可信路径（`/usr/bin/ffmpeg`、`/usr/local/bin/ffmpeg`、`/usr/trim/bin/ffmpeg` 或管理员配置且经非全局可写/常规可执行权限校验的路径），执行快速截帧（`-ss <10%> -i <video> -frames:v 1 -q:v 2`，实际耗时以 Phase 0 实机基准为准）。
- 若未检测到可用 `ffmpeg` 或单次截帧失败，记录告警并标记 `poster_generated = false`，**不阻断视频主文件归档**；Web UI 对缺失封面或 NFO 的已完成任务提供「一键重新生成媒体元数据」独立重试入口。
- **NFO XML 字段映射**（使用 `encoding/xml` 原子写入临时文件 + `fsync` + 重命名）：
  - 电影 `<movie>`：`<title>`、`<plot>`、`<outline>`、`<year>`、`<premiered>`、`<studio>`、`<runtime>`、多个 `<tag>`（提取 `#标签`）、`<uniqueid type="telegram" default="true">`。
  - 剧集 `<episodedetails>`：额外包含必选的 **`<season>`**（发布年份）与 **`<episode>`**（持久化分集号）、`<aired>`，频道根目录生成 `<tvshow>`。

---

## 6. 数据存储模型、连接池纪律与任务状态机

### 6.1 SQLite 连接池与持久性纪律
- **逐连接 PRAGMA 强制初始化**：通过连接驱动 DSN 参数（`modernc.org/sqlite` `_pragma=`）保证每条打开的物理连接必然生效：
  - `PRAGMA journal_mode = WAL;`
  - `PRAGMA synchronous = FULL;`（NAS 突发断电最高持久性）
  - `PRAGMA foreign_keys = ON;`
  - `PRAGMA busy_timeout = 5000;`
- **读写分离连接池**：
  - 写池：`MaxOpenConns(1)`，所有写事务固定在同一连接上以 `BEGIN IMMEDIATE` 执行，彻底消除 `SQLITE_BUSY` 写锁升级死锁。
  - 读池：`?mode=ro`，`MaxOpenConns(4)`，供 Web API 与列表查询并发无阻塞读取。
- **事务边界铁律**：严禁在持有 SQLite 写事务期间运行 `tdl`、`ffmpeg`、网络调用或计算大文件 SHA-256；空闲周期执行 `PRAGMA wal_checkpoint(TRUNCATE)` 控制 WAL 体积。

### 6.2 核心数据表

| 表名 | 核心字段 | 说明与索引 |
| :--- | :--- | :--- |
| `app_settings` | `key (PK)`, `value`, `encrypted`, `updated_at` | 全局配置（代理、并发 `-l`/`-t`、`bound_telegram_user_id`、`dual_session_enabled`、`token_version`、默认目录、过滤规则、`ffmpeg` 路径、管理员密码哈希、磁盘保护阈值） |
| `tg_dialogs_cache` | `peer_key (PK)`, `peer_type`, `raw_peer_id`, `tdl_chat_arg`, `title`, `username`, `updated_at` | 带类型对话列表缓存，消除跨类型数字 ID 碰撞 |
| `sources` | `id (PK)`, `account_id`, `peer_key`, `peer_type`, `raw_peer_id`, `tdl_chat_arg`, `title`, `username`, `enabled`, `auto_watch`, `poll_interval_sec`, `watermark_initialized`, `last_seen_msg_id`, `last_polled_at`, `target_dir`, `media_mode`, `naming_template`, `filter_rules_json`, `updated_at` | 订阅源与精准增量水位；唯一索引 `(account_id, peer_key)` |
| `pending_media_groups` | `id (PK)`, `source_id (FK)`, `peer_key`, `grouped_id`, `origin`, `messages_json`, `first_seen_at`, `last_seen_at` | 实时与历史统一的持久化 MediaGroup 合集缓冲；唯一索引 `(peer_key, grouped_id, origin)` |
| `source_season_counters` | `source_id (FK)`, `season_year`, `next_episode` | 剧集模式按源+年份原子递增分集号；联合主键 `(source_id, season_year)` |
| `scan_jobs` | `id (PK)`, `source_id (FK)`, `mode`, `params_json`, `upper_bound_msg_id`, `cursor_msg_id`, `status`, `scanned_count`, `matched_count`, `skipped_count`, `error_msg`, `created_at`, `updated_at` | 全模式分段历史扫描任务与游标；索引 `(source_id, status)` |
| `download_batches` | `id (PK)`, `namespace`, `batch_dir`, `manifest_files_json`, `task_ids_json`, `status`, `interrupted_reason`, `can_continue`, `created_at`, `updated_at` | 持久化微批次清单与状态（`running`/`interrupted`/`completed`/`abandoned`） |
| `download_tasks` | `id (PK)`, `account_id`, `source_id (FK)`, `scan_job_id`, `batch_id (FK)`, `attempt_id`, `peer_key`, `msg_id`, `grouped_id`, `part_index`, `part_total`, `tg_file_unique_id`, `file_name`, `file_size`, `duration_sec`, `width`, `height`, `mime_type`, `caption`, `msg_date`, `tdl_msg_json`, `season_year`, `episode_num`, `download_verified_at`, `verified_size`, `verified_sha256`, `publish_state`, `intended_final_path`, `staging_path`, `final_path`, `status`, `pause_reason`, `downloaded_bytes`, `retry_count`, `error_code`, `error_msg`, `nfo_generated`, `poster_generated`, `priority`, `created_at`, `completed_at` | 下载队列核心表；索引 `(status, priority DESC, created_at ASC)`、部分索引 `idx_active_file_uid(account_id, tg_file_unique_id) WHERE status IN ('pending','downloading','paused','moving')` 及**部分唯一索引** `uq_active_download(account_id, peer_key, msg_id) WHERE status IN ('pending','downloading','paused','moving')` |
| `downloaded_index` | `id (PK)`, `account_id`, `peer_key`, `msg_id`, `tg_file_unique_id`, `file_size`, `file_sha256`, `final_path`, `created_at` | 永久去重索引；唯一索引 `(account_id, peer_key, msg_id)`，索引 `(account_id, tg_file_unique_id)` |
| `audit_logs` | `id (PK)`, `level`, `category`, `source_id`, `task_id`, `message`, `detail_json`, `created_at` | 脱敏审计日志（不存原始敏感正文与凭据，定时清理 30 天前记录） |

### 6.3 下载任务状态机

```mermaid
stateDiagram-v2
    [*] --> pending: 统一去重事务入队
    pending --> downloading: 调度器编入微批次 (attempt_id++)
    downloading --> paused: 软暂停 / 磁盘不足 / 认证失效 (记录 pause_reason)
    paused --> pending: 用户恢复 / 系统仅恢复对应原因暂停项
    downloading --> moving: 引擎确认完成 + SHA256 校验通过 (download_verified_at != NULL)
    moving --> completed: RENAME_NOREPLACE + fsync + 媒体生成 + 事务提交
    downloading --> pending: 兄弟任务被动中断 / 可重试网络或限流异常
    downloading --> failed: 超过最大重试次数或消息已删除
    moving --> failed: 目录无权限或 I/O 失败 (保留已验证产物)
    failed --> moving: 重试落盘 (产物仍完整且 SHA256 一致)
    failed --> pending: 统一去重事务重试下载 (无有效产物时)
    pending --> cancelled: 用户取消
    downloading --> cancelled: 用户取消 (代次围栏隔离并清理临时文件)
    paused --> cancelled: 用户取消 (清理临时文件)
```

---

## 7. Web 管理界面与安全边界设计

### 7.1 传输安全、鉴权、CSRF 与 WebSocket 隔离
- **传输层安全边界**：
  - 推荐通过**飞牛系统 HTTPS 入口 / 反向代理**访问，且后端可选启用内置 HTTPS（支持配置证书路径或自动生成自签证书），避免验证码、2FA、管理员密码和代理密码在非受信网络明文传输；当检测为明文 HTTP 访问时在登录页与设置页给出明确传输安全提示。
- **鉴权与会话失效**：
  - 除 `/api/health`、`/api/auth/login`（及仅 `APP_ENV=development` 下的 `/api/auth/setup`）外，全部 `/api/*` 与 `/ws` 强制校验 JWT Cookie。
  - Cookie 强制 `HttpOnly`、`SameSite=Lax`，在 HTTPS 或 `X-Forwarded-Proto: https` 下自动启用 `Secure`；有效期 24h 滑动 / 7 天绝对过期；携带 `token_version` 与 `session_id`，**修改管理员密码或点击「退出全部设备」时递增 `token_version` 使全部旧会话立刻失效**；登录失败 5 次锁定 5 分钟。
- **iframe、CSRF 与 WebSocket 防护**：
  - 响应头配置受控的 `Content-Security-Policy: frame-ancestors 'self' <trusted_fnos_origins>`（支持配置可信飞牛域名/IP），避免任意第三方网站嵌套点击劫持。
  - 所有写操作（`POST`/`PUT`/`PATCH`/`DELETE`）强制校验自定义头 + `Origin`/`Referer` 同源校验（或双提交 CSRF Token）。
  - WebSocket `/ws` 握手前强制校验 `Origin` 白名单与有效 JWT Cookie；敏感登录交互事件（`login_qr`、`login_need_2fa`、`login_code_prompt`）**仅定向推送给发起该登录流程的 `session_id` 连接**，绝不向其他连接广播。

### 7.2 核心 REST 路由与页面架构（Vue 3 + TypeScript）
- **核心路由分组**：
  - `/api/auth/*`：登录、登出、退出全部设备、修改密码（开发模式含初始化）。
  - `/api/telegram/*`：三层代理测速与配置、登录状态与 `bound_telegram_user_id` 查询、QR 扫码登录、手机号验证码/2FA 登录、高级无密码 Desktop 导入、双独立会话管理、登出、对话列表缓存查询与手动刷新。
  - `/api/sources/*`：订阅源增删改、监听开关、轮询间隔与实际延迟观测、立即检查、自定义频道海报。
  - `/api/scans/*`：创建/Dry Run 估算/暂停/恢复/取消历史扫描。
  - `/api/tasks/*`：队列分页、软暂停/中断暂停/恢复/重试/取消/置顶、**独立重生成媒体元数据**、清理记录；`/api/index/*` 支持缺失文件检查与强制重下。
  - `/api/fs/browse`：受白名单与防符号链接保护的目录浏览及随机排他写探针检测。
  - `/api/settings/*` & `/api/dashboard` & `/api/logs`：全局参数、分卷容量、健康状态与脱敏诊断包导出。
- **Web UI 页面**：① 两步免 `api_id` 开箱引导（代理测速 → QR 扫码主推）② 总览仪表盘（引擎版本、双会话状态、实际轮询延迟、实时速度、分卷剩余空间）③ 下载队列中心（区分用户暂停/系统暂停、单任务媒体重试）④ 订阅与监听管理 ⑤ 历史扫描中心 ⑥ 系统设置与脱敏日志。

---

## 8. 确定性崩溃恢复与自愈策略

### 8.1 启动恢复铁律（先挂载检查 → 再状态恢复 → 最后清理）
1. **挂载与权限前置守护**：恢复扫描每个任务前先检查其目标根目录所在卷是否已挂载且可访问；若存储池启动尚未挂载或临时无权限，立刻将该任务标记为 `paused`（`pause_reason = 'storage_unavailable'`），**严禁把未挂载卷误判为“目标文件不存在”而删除临时文件或重下**。
2. **先恢复判定，再清理无用文件**：绝不在完成状态核对之前清扫临时目录或 `.tgdl_tmp`。

### 8.2 完整崩溃恢复决策矩阵

| 持久化状态与磁盘核查结果 | 确定性恢复动作 |
| :--- | :--- |
| **`status='completed'` 或 `publish_state='committed'`，但来源临时文件仍在** | 核验 `final_path` 存在且大小匹配后，安全删除残留临时文件与已结束批次目录。 |
| **`publish_state IN ('published','assets_done')` 且 `final_path` 存在且大小 `== verified_size`** | 幂等补齐 `.nfo`/封面 → 单一事务提交 `downloaded_index` 与 `completed` → 删除残留临时文件（若 `final_path` 意外缺失，则转入下方核查已验证临时文件/人工介入，绝不盲目补录索引）。 |
| **`publish_state='intent_persisted'`，`intended_final_path` 存在且大小 `== verified_size`** | 计算目标文件 SHA-256 与 `verified_sha256` 比对：一致则 `fsync(父目录)` 并走发布后流程；不一致则判定为外部并发同名文件，按 L3 追加 `_{msg_id}` 持久化新路径后从已验证产物发布。 |
| **`publish_state='intent_persisted'`，`intended_final_path` 存在但大小不同** | 直接触发 L3 冲突后缀，先持久化新 `intended_final_path`，再从已验证产物（或完整 `staging_path`）执行 `RENAME_NOREPLACE`。 |
| **`staging_path` 存在且大小与 `verified_sha256` 匹配（即使原临时文件已缺失）** | `fsync(staging_path)` → 直接以 `RENAME_NOREPLACE` 发布至 `intended_final_path` → `fsync(父目录)` → 补齐媒体资产并提交。 |
| **`download_verified_at != NULL` 且来源临时文件匹配 `verified_sha256`，目标缺失** | 删除不完整的残留 `staging_path`，直接复用原 `season_year`/`episode_num` 恢复 `moving` 落盘（无需重新下载）。 |
| **`download_verified_at == NULL`（或临时文件缺失/SHA-256 不匹配），且无已验证产物** | 判定下载未完成或可能存在乱序空洞：删除未验证临时文件与残留 `staging_path`，重置任务为 `pending`；若原 `download_batches` 仍 `running` 且进程已死，标记批次为 `interrupted`（清单损坏则置 `abandoned` 重新组批）。 |
| **目标存储池未挂载或目录临时不可访问** | 置任务 `paused`（`pause_reason='storage_unavailable'`），保留全部临时文件与状态不变，待用户恢复挂载后重新触发恢复。 |

---

## 9. 自动化测试与故障注入验收矩阵

### 9.1 单元测试与 15 项必测故障注入用例（F01–F15）
- **常规模块单测**：`ruleengine`（纯规则、混合合集、预留预算截断）、`redact`（全通道脱敏）、`store`（逐连接 PRAGMA、单写并发、迁移幂等）、`engine/tdl`（Fake `tdl` 进程组回收、HOME 隔离、三级公平调度与超时取消）、`media`（电影/剧集 `<season>`/`<episode>` XML 与降级）。
- **故障注入验收套件（Automated Fault-Injection Suite）**：
  - [ ] **F01 高并发去重**：100 个并发协程同时提交同一 `(peer_key, msg_id)` 及同 `tg_file_unique_id` 转发消息，仅产生 1 条活跃任务。
  - [ ] **F02 落盘后提交前断电**：模拟 `RENAME_NOREPLACE` + `fsync` 成功但 DB 提交前终止进程，重启后命中恢复表自动补齐媒体与索引，不重复下载。
  - [ ] **F03 跨卷复制中途磁盘耗尽**：模拟复制到 `staging_path` 触发 `ENOSPC`，确认清理残留 staging、目标目录无半成品、任务挂起 `pause_reason='disk_low'`。
  - [ ] **F04 单任务暂停隔离**：4 任务批次中暂停第 2 个任务，验证已完成兄弟任务落盘、未完成兄弟任务回到高优 `pending`、第 2 个任务保持 `pause_reason='user'`。
  - [ ] **F05 同名同大小异内容防护**：构造同名同大小但内容不同的文件触发 L3，验证 SHA-256 检出差异后持久化新路径并保留双文件。
  - [ ] **F06 跨分段混合 MediaGroup**：在 2000-ID 分段边界构造“1 图带正文 + 3 视频”跨段合集（并模拟中断重启），验证 3 视频均继承标题并编号 `P01/03`–`P03/03`。
  - [ ] **F07 公平调度与队列背压**：大文件批次与 50,000 条历史扫描并行，验证 1:1 交替、队列高水位背压生效及轮询延迟指标准确。
  - [ ] **F08 逻辑大小完整但中间缺洞**：模拟多线程乱序写入使未验证临时文件逻辑大小 `== file_size` 但缺洞后断电，验证重启**绝不落盘或写去重索引**。
  - [ ] **F09 并发外部创建同名文件**：在 L3 检查后、发布前由外部并发创建同名目标文件，验证 `RENAME_NOREPLACE` 触发 `EEXIST` 且原文件零损坏。
  - [ ] **F10 冲突改名发布后断电**：验证冲突重算新 `intended_final_path` 先持久化再发布，断电重启关联正确新路径而非旧路径。
  - [ ] **F11 `fsync` 文件/目录失败**：注入 `fsync` 失败错误，验证绝不提交虚假 `completed` 状态。
  - [ ] **F12 失败重试与跨频道转发并发**：模拟失败任务点击重试与另一频道同指纹视频同时入队，验证统一事务拦截重复活跃任务（及拦截已完成消息重试）。
  - [ ] **F13 暂停/取消与完成事件并发到达**：验证 `attempt_id` 与 `batch_id` 围栏保证状态唯一且旧事件绝不覆盖新状态。
  - [ ] **F14 启动时目标存储池未挂载**：模拟目标卷未挂载启动恢复，验证进入 `storage_unavailable`、不误删临时文件、不写错误目录。
  - [ ] **F15 主进程 `SIGKILL` 子进程组回收**：强杀控制面进程，验证 Linux `Pdeathsig` 联动终止 `tdl` 子进程组且重启后无 BoltDB 锁死与重复下载。

### 9.2 集成、安全与 fnOS 实机验收
- **Mock 集成测试**：覆盖生产模式缺失 `init.json` 拒绝开放 `/setup`、Cookie `token_version` 改密失效、WS `Origin` 与定向登录事件隔离、目录符号链接逃逸拦截及脱敏诊断包检查。
- **fnOS 实机验收**：`x86` / `arm` 构建产出 → 飞牛应用中心安装/向导/启停/管理员锁定桌面入口 → HTTPS 入口登录与代理真实生效 → QR 扫码（含双会话验证）→ 收藏夹与频道历史下载 + `ffmpeg` 截帧与飞牛影视海报墙验证 → 卸载重装保留已归档视频。

---

## 10. Phase 0 技术预研门禁（正式开发前必须完成，预估 3–5 工程日）

正式冻结实施计划与大规模编码前，必须在锁定版本 **`tdl v0.20.4`** 与目标飞牛 NAS 环境中完成以下 **18 项实测验证**，保留可复现命令记录与实测数据：

| 编号 | 验证项 | 核心验证方法与通过标准 |
| :---: | :--- | :--- |
| 1 | `--raw` 导出字段完整性 | 实测视频、GIF、混合 MediaGroup、缺失字段、64 位整数 ID 及已编辑消息的真实 JSON 结构。 |
| 2 | 多 `-f` 跨频道并发下载 | 实测不同 `peer_key`（含跨频道相同 `msg_id`）、单文件失败及部分成功时的退出码与产物分布。 |
| 3 | `SIGINT` 中断与批次恢复代价 | 实测 `tdl v0.20.4` 批次级 `--continue` 行为与单文件中断重传代价，确认最终批次粒度策略。 |
| 4 | 临时文件写入与完成判定 | 观测多线程写入中 `stat.Size`、`stat.Blocks * 512`、PTY 输出及异常退出后的文件残留特征。 |
| 5 | 代理环境变量真实支持 | 核实 `tdl v0.20.4` 对 `ALL_PROXY`/`HTTP_PROXY`/`TDL_PROXY` 的真实生效情况（不依赖 `--proxy` 传密码）。 |
| 6 | 跨类型 Peer ID 解析一致性 | 实测收藏夹（含空历史）、私有频道、公开频道、普通群组与超级群组在 `chat ls`/`export`/`dl` 中的 ID 一致性与 `tutil.go` 歧义。 |
| 7 | `ffmpeg` 路径、权限与耗时 | 在飞牛 `run-as=package` 环境下实测 `ffmpeg` 可执行性、截帧耗时与缺省降级。 |
| 8 | fnOS 最小 `.fpk` 原型 | 完成 `x86`/`arm` 构建，目标飞牛实机验证手动安装、`install_callback`、桌面图标权限锁定及 `start`/`stop`/`status`。 |
| 9 | `package` 用户与 `HOME` 隔离 | 注入独立 `HOME` 后实测 `tdl` 无任何系统 `$HOME` 写入，重启后会话正常加载。 |
| 10 | 双独立会话并行验证 | 同账号独立两次 QR 授权 `control` 与 `download`，同时跑大文件下载与频道导出，确认零锁冲突、零踢线。 |
| 11 | 登录交互全路径 | 实测 QR 令牌刷新、手机号验证码、2FA 云密码、取消登录、超时回收与无密码 Desktop 多账号选择。 |
| 12 | 非交互下载与逐任务结果识别 | 验证可可靠区分每个任务的成功、失败、消息已删除与 `--skip-same` 跳过事件。 |
| 13 | 增量范围与空频道边界 | 实测空频道首条视频不漏、纯文本消息 `--all` 推进水位、有界 ID 窗口不溢出不重扫。 |
| 14 | 强制终止与产物鉴别 | 分别注入 `SIGINT`/`SIGTERM`/`SIGKILL`，验证子进程组联动退出且重启能准确区分已验证与未验证产物。 |
| 15 | 飞牛共享目录权限与防覆盖发布 | 实机验证飞牛应用授权共享目录 ACL、跨存储池复制与 `RENAME_NOREPLACE`（或 `link+unlink`）防覆盖。 |
| 16 | HTTPS、iframe 与 WebSocket | 在飞牛实际 HTTPS/桌面入口验证 iframe `frame-ancestors`、Cookie `Secure`、CSRF 与 WebSocket 联通。 |
| 17 | 全通道敏感信息落地巡检 | 检查 `ps aux`、控制面日志、`tdl` 原生日志、SQLite 审计表及诊断导出包均零明文凭据。 |
| 18 | 代理端到端真实生效 | 断开直连路由，通过真实下载与导出验证代理链路全流量走代理而非仅测速通过。 |

### 硬性停止条件（Go / No-Go 门禁）

| 验证失败情形 | 强制决策 |
| :--- | :--- |
| 多 `-f` 跨频道并发不可靠 | 允许降级为按单 `peer_key` 组批（同频道内仍启用 `-l`/`-t` 并发） |
| 进度无法精确解析 | 允许降级为阶段式状态展示 + 批次完成进度 |
| `ffmpeg` 不可用 | 允许降级为仅生成 `.nfo` |
| 无密码 Desktop 交互不稳定 | 直接移除 Desktop 导入，仅保留 QR + 手机号登录 |
| **无法可靠识别单任务完成状态** | **硬停止：阻止下载模块进入正式开发** |
| **无法保证原子发布不覆盖已有文件** | **硬停止：阻止归档模块进入正式开发** |
| **无法在不暴露凭据前提下完成代理/登录** | **硬停止：阻止生产登录与代理方案准入** |
| **无法可靠绑定账号与无歧义消息身份** | **硬停止：阻止同步及去重方案准入** |
