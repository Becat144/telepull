# 飞牛 NAS（fnOS）Telegram 视频下载器分阶段实现计划

> **For agentic workers:** 实现方为 Codex（`gpt-6.3-astra`），审核与测试验证方为 Antigravity。每阶段完成后必须通过独立的测试、编译与 diff 审计，再进入下一阶段。

**Goal:** 按 [2026-12-12-fnos-telegram-video-downloader-design.md](../specs/2026-12-12-fnos-telegram-video-downloader-design.md)（v3 规范）完整实现可运行、可交叉编译为 Linux `amd64`/`arm64` 静态二进制并打包为飞牛 NAS（fnOS）原生 `.fpk` 应用的免 `api_id` Telegram 视频下载与飞牛影视归档系统。

**Architecture:** Go 控制面（11 个 `internal/` 包 + 内嵌 Vue 3 SPA）配合锁定版本 `tdl v0.20.4`（免 `api_id` 引擎）与纯 Go SQLite（`modernc.org/sqlite`，WAL + 单写连接池）。Windows 开发机运行全部离线单元测试与集成测试，Linux 特定系统调用（`renameat2 RENAME_NOREPLACE`、`statfs`、`Setpgid`/`Pdeathsig`、`creack/pty`）通过 `*_linux.go` / `*_other.go` 构建标签隔离，保障本地 Windows 测试与 Linux `CGO_ENABLED=0` 双架构编译同时零错误通过。

**Tech Stack:** Go 1.22（`modernc.org/sqlite`, `golang.org/x/crypto`, `golang.org/x/sys`, `github.com/golang-jwt/jwt/v5`, `github.com/gorilla/websocket`, `github.com/creack/pty`）、Vue 3 + TypeScript + Vite 5、`tdl v0.20.4`、系统 `ffmpeg`、fnOS `.fpk`（`fnpack`）。

---

## 目录与包规划

```text
.
├── cmd/server/main.go               # CLI 入口：serve / reset-password / verify-tdl / version
├── internal/
│   ├── config/                      # TRIM_* 环境变量、APP_ENV、主密钥、AES-GCM、安全路径探针、ffmpeg 校验
│   ├── redact/                      # 全通道敏感信息脱敏管道
│   ├── store/                       # SQLite WAL 单写/多读池、内嵌迁移、事务化去重入队与恢复状态读写
│   ├── auth/                        # bcrypt、JWT + token_version、防爆破锁定、CSRF/Origin 中间件
│   ├── ruleengine/                  # 纯无状态视频过滤、混合 MediaGroup 归并、预算截断与路径模板
│   ├── engine/                      # TelegramEngine 接口、分级公平调度器、tdl v0.20.4 适配器、mock 引擎
│   ├── poller/                      # 增量轮询、空频道初始化水位、有界分段追赶
│   ├── scanner/                     # 全模式分段历史扫描、Dry Run 估算、队列高水位背压
│   ├── downloader/                  # 微批次调度、完成校验+SHA256、RENAME_NOREPLACE+fsync、8 场景崩溃恢复
│   ├── media/                       # movie/tvshow/flat 布局、ffmpeg 截帧封面、XML NFO、独立重试
│   └── server/                      # REST API、HTTPS/TLS、Origin 校验 WS、定向登录推送、go:embed webdist
├── web/                             # Vue 3 + TypeScript + Vite SPA
├── fpk/                             # 飞牛原生 .fpk 打包结构、图标、脚本、AGPL v3 许可证声明
├── scripts/                         # Linux amd64/arm64 交叉编译、tdl 下载校验与 .fpk 打包脚本
└── docs/superpowers/                # 设计文档与实现计划
```

---

## Milestone 1：核心底座（Config / Redact / Store / Auth / RuleEngine）

**Deliverables:**
- `go.mod`（`go 1.22`）及基础依赖。
- `internal/config`：`TRIM_PKGVAR` / `TRIM_DATA_SHARE_PATHS` / `TRIM_SERVICE_PORT` / `APP_ENV` / `TDL_BIN` 解析；`0600` 32 字节 `secret.key` 自动生成与 AES-256-GCM 编解码；`init.json` 安全消费并删除；`filepath.EvalSymlinks` 白名单目录校验；`os.CreateTemp(..., ".tg-fnos-dl-probe-*")` 随机排他写探针；可信 `ffmpeg` 路径权限校验。
- `internal/redact`：脱敏代理 URL 密码、手机号、验证码、2FA 密码、JWT、会话令牌与密钥，支持字符串/Map/日志包装器。
- `internal/store`：写池 `MaxOpenConns(1)` + 读池 `?mode=ro` `MaxOpenConns(4)`，DSN 逐连接初始化 `WAL / synchronous=FULL / foreign_keys=ON / busy_timeout=5000`；完整版本化 SQL 迁移涵盖设计文档 6.2 节全部 10 张表及所有索引（含 `uq_active_download` 与 `idx_active_file_uid`）；统一 `EnqueueOrRetryTx`（覆盖 L1/L2 与 `downloaded_index` 全路径，禁止重试旁路）；`pending_media_groups` 事务读写；`source_season_counters` 原子分集号递增；`download_batches` 持久化。
- `internal/auth`：bcrypt 密码校验、5 次失败锁定 5 分钟、JWT（含 `token_version`、`session_id`、24h/7d 过期、动态 `Secure` Cookie）、改密递增 `token_version`、Origin/Referer + 自定义头 CSRF 校验。
- `internal/ruleengine`：纯无状态视频过滤（类型/GIF/大小/时长/分辨率/黑白关键词/正则）、`tdl --raw` 消息规范解析、混合 MediaGroup 标题继承与有效视频连续编号、先扣 45 字节后缀预算且 `{channel}<=64B` 后截断 `{title}` 的安全命名与路径渲染。
- **单元测试**：包含并发 100 协程去重（**F01**）、失败重试与跨频道并发拦截（**F12**）、逐连接 PRAGMA 校验、符号链接逃逸拦截、脱敏全覆盖与命名截断边界测试。

**Audit Gate 1:** `go test -v -count=1 ./internal/config ./internal/redact ./internal/store ./internal/auth ./internal/ruleengine` 全部通过；`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...` 与 `arm64` 均零错误。

---

## Milestone 2：引擎、同步、下载发布与影视归档（Engine / Poller / Scanner / Downloader / Media + F01–F15）

**Deliverables:**
- `internal/engine`：
  - 统一 `TelegramEngine` 接口与带类型 `peer_key` 规范化。
  - `internal/engine/tdl`：锁定 `v0.20.4` 契约；三级公平调度器（Tier 1 配额+强超时 / Tier 2 轮询 / Tier 3 1:1 交替 + 限流即时释放锁）；双独立会话（`control` + `download`）及 `telegram_user_id` 一致性强制核验；隔离 `HOME=${TRIM_PKGVAR}/tdl_home/<ns>`（`0700`）与 `TMPDIR`；代理环境变量注入与三层连通性检测；PTY 驱动 QR 扫码、手机号验证码+2FA、可选无密码 Desktop 导入（含 zip-bomb/symlink 校验与绝不删除用户原件）；Linux `Setpgid + Pdeathsig` 子进程组隔离（`*_linux.go` / `*_other.go`）。
  - `internal/engine/mock`：完整可编程模拟引擎，支持模拟频道/群组/收藏夹、合集、进度流、故障注入（限流、乱序缺洞、退出中断、`ENOSPC` 等）。
- `internal/poller`：分离 `watermark_initialized` 与 `last_seen_msg_id`（空频道首条视频零漏）；有界窗口 `[last+1, min(last+2000, latest)]` + `--all --with-content --raw`；实际轮询延迟 `actual_poll_lag_sec` 统计；统一落入 `pending_media_groups` 事务。
- `internal/scanner`：4 种模式统一分段切片 + 队列高水位（200）/低水位（100）背压 + 固定上界 Dry Run 估算 + 跨分段合集持久化归并。
- `internal/downloader`：
  - EWMA 动态微批次（禁用单文件强制抢占，同批严禁不同 `peer_key` 撞同一数字 `DialogID`）、持久化 `download_batches`、单任务软暂停/中断暂停与 `attempt_id`/`batch_id` 乐观围栏、`pause_reason` 精细区分。
  - 三态文件校验（完成正面证据 + 单次计算 `verified_sha256`）、Write-Ahead Intent、Linux `RENAME_NOREPLACE`（降级 `link+unlink`）+ `fsync(file)` + `fsync(dir)`、冲突改名先持久化再重试、唯一 `staging_path`、分卷 `statfs` 核算 + `EXDEV` 复查 + 15s 运行期容量监测。
  - 完整 8 场景启动崩溃恢复矩阵（先挂载检查 → 再恢复判定 → 最后清理）。
- `internal/media`：`tvshow` / `movie` / `flat` 布局、可信 `ffmpeg` 快速截帧（10% poster / 35% fanart）、XML NFO（含 `<season>`/`<episode>`/`<tag>` 原子写+`fsync`）、无 `ffmpeg` 优雅降级及单任务独立重生成接口。
- **全套故障注入自动化测试（F01–F15）** 全部可离线稳定通过。

**Audit Gate 2:** `go test -v -count=1 ./...` 100% 通过（含全部 F01–F15 与 Fake `tdl` 测试）；Linux `amd64`/`arm64` 交叉编译通过。

---

## Milestone 3：HTTP/HTTPS 服务、WebSocket、CLI 与 Vue 3 Web 管理界面

**Deliverables:**
- `internal/server`：全部 REST API 路由、生产模式禁止开放 `/setup`、可选内置 HTTPS/TLS、动态 `Secure` Cookie + `token_version` 校验、CSP `frame-ancestors`、CSRF/Origin 保护、Origin 校验 WebSocket `/ws`（500ms 进度广播 + `session_id` 定向推送敏感登录事件）、`go:embed` 内嵌前端静态产物。
- `cmd/server/main.go`：`serve`、`reset-password`、`verify-tdl`（内置 Phase 0 18 项实测验证运行器，输出结构化验收报告）、`version`。
- `web/`：Vue 3 + TypeScript + Vite 响应式暗/浅双色 NAS 风格管理台，完整实现：登录页、开发模式初始化页、免 `api_id` 两步引导（代理测速 → QR 扫码主推 / 验证码 / 高级无密码 Desktop）、总览仪表盘、下载队列中心、订阅源与目录浏览器、历史扫描（含 Dry Run 预览）、系统设置与脱敏日志下载，支持飞牛 iframe 内嵌与新窗口打开。

**Audit Gate 3:** `npm run build` & `npx vue-tsc --noEmit` 通过；前后端内嵌后 `go test -v -count=1 ./...` 全通过；本地真实启动二进制（mock 模式 + 真实本地 `ffmpeg`）执行端到端 API + 文件落盘 + 封面截帧 + NFO 实测验证。

---

## Milestone 4：飞牛 NAS `.fpk` 原生打包、构建脚本与文档

**Deliverables:**
- `fpk/` 完整官方规范文件：`manifest`、`ICON.PNG`（64x64）、`ICON_256.PNG`（256x256）、`config/privilege`、`config/resource`、`wizard/install`、`cmd/main`（`flock` + `/proc/$PID/cmdline` 防重用 + `0`/`3` 返回码）、`cmd/install_callback`（`0600` `init.json`）、`app/ui/config`（`allUsers: false` + `control.accessPerm: "readonly"`）、`app/ui/images/icon_64.png`、`icon_256.png`、`THIRD_PARTY_LICENSES/tdl-LICENSE`（AGPL v3）与 `NOTICE.txt`。
- `scripts/build-fpk.sh` & `scripts/build-fpk.ps1`：自动构建前端、交叉编译 Linux `amd64`/`arm64` 静态二进制、下载并校验 `tdl v0.20.4` SHA256、组装 `x86`/`arm` 包目录并调用 `fnpack build`（缺 `fnpack` 时输出完整校验后的 staging 目录与兼容打包提示）。
- `README.md`：包含架构说明、本地构建、Phase 0 `verify-tdl` 实机验证步骤、飞牛 `.fpk` 安装与文件夹权限授权、HTTPS 入口配置、飞牛影视媒体库配置与 AGPL v3 许可说明。

**Final Audit Gate:** 全量单测 + 故障测试 F01–F15 + 前端类型检查/构建 + Linux `amd64`/`arm64` 真实二进制产出 + 实机 E2E 冒烟测试 + `.fpk` 配置文件/图标规格/权限校验全部通过。
