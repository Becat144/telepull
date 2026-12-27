# Docker + Windows + macOS (Wails v2 独立窗口) 跨平台支持实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 100% 保持现有飞牛 fnOS (`.fpk`) 与群晖 DSM 7 (`.spk`) 向后兼容与全量单元测试通过的前提下，为 TelePull 新增 **Docker 双架构 (`linux/amd64` + `linux/arm64`，`full`/`lite`)**、**Windows 桌面端 (Wails v2 独立窗口 + 托盘)** 与 **macOS 桌面端 (Wails v2 `.app` 独立窗口 + 菜单栏)** 支持，并配备多平台打包脚本与 GitHub Actions CI/CD 流水线。

**Architecture:**
1. **后端统一底座 (`internal/`)**：扩展 `APP_PLATFORM` 支持 `docker`、`windows`、`darwin`，仅在新平台或 `LoadDesktop()` 下启用零配置默认目录（Docker: `/data` + `/downloads`；桌面端: `os.UserConfigDir()/TelePull` + `~/Downloads/TelePull`），保留 `AllowedRoots` 强隔离并通过 `atomic.Pointer[rootsSnapshot]` 支持桌面端原生文件夹选择器的动态根目录授权；补齐 macOS `Statfs`/PTY/进程组与 Windows Job Object (`CREATE_NO_WINDOW`) / Win32 ConPTY / 保留设备名清洗。
2. **Wails v2 独立窗口 (`cmd/desktop/`)**：采用独立 Go 子模块 (`cmd/desktop/go.mod`) 隔离 Wails GUI/CGO 依赖，进程内于 `127.0.0.1:0` 启动现有 `internal/server` 并通过 256-bit 一次性引导票据 (`GET /api/desktop/bootstrap?ticket=...`) 完成免密同源会话签发，使现有 `embed.FS`、REST API、CSRF/Cookie、WebSocket (`/ws`) 与 `<video>` Range 流 100% 零侵入运行；通过纯 Go `DesktopBridge` 接口暴露原生选目录、打开资源管理器/Finder、关闭隐藏至托盘能力。
3. **Docker 多阶段镜像 (`Dockerfile` + `docker/entrypoint.sh`)**：基于 `debian:bookworm-slim`（兼容 `sing-box` glibc 动态链接与 `ffmpeg`），内置 `tini` + `gosu` 实现 `PUID`/`PGID`/`UMASK`/`TZ` 权限降级，提供 `tg-fnos-dl healthcheck` 零外部依赖健康探针及 `full`/`lite` 双构建目标。

**Tech Stack:** Go 1.22, Vue 3 + TypeScript + Vite, Wails v2.12.0, SQLite (`modernc.org/sqlite`), Win32 Job Object & ConPTY (`golang.org/x/sys/windows`), POSIX `Statfs` & `creack/pty`, Docker Buildx, Python 3.12 打包校验脚本, GitHub Actions。

---

## 零、cospan 子 Agent 与模型编排矩阵

| 阶段 | 任务模块 | Harness & `--model` | `--effort` / 权限 | 验收门禁 |
| :--- | :--- | :--- | :--- | :--- |
| **阶段 0** | 全仓硬编码扫描 + Wails/跨平台契约设计 | `claude` (`auto/kimi-k3.2-flash`) + `agy` (`carbon`) | `medium`/`high` (`--readonly`) | 已完成，产出本计划 |
| **阶段 1** | Docker 平台配置、`healthcheck`、`UMASK`、`Dockerfile`、`entrypoint.sh`、`docker-compose.yml` | `agy` (`carbon`) 主实现 + `claude` (`auto/glm-5.3-flash`) 编排与文档 | `high` / `medium` | `go test ./...` + Linux `amd64`/`arm64` 交叉编译 + `claude` (`auto/deepseek-v4.1-flash`) 只读盲审 |
| **阶段 2A** | Go 跨平台底座（macOS `Statfs`/PTY/进程组 + Windows Job Object/ConPTY/保留名/回环防弹窗 + `DesktopBridge` & 动态 `AllowedRoots`） | `agy` (`carbon`) 主实现 + `claude` (`auto/deepseek-v4.1-flash`) 跨平台单测补全 | `high` / `medium` | `go test ./...` + `windows`/`darwin`/`linux` 全架构 `go build` & `go vet` |
| **阶段 2B** | Wails v2 独立窗口 (`cmd/desktop`) + Vue 3 前端全页面平台感知与桌面原生交互 | `agy` (`carbon`) 主实现 + `claude` (`auto/glm-5.3-flash`) 多平台中文文案巡检 | `high` / `medium` | `npm run typecheck && npm run build` + `wails build` Windows 桌面端实机编译通过 |
| **阶段 2C** | 第三方二进制清单 (Win/Mac SHA-256 + PE/Mach-O/ZIP) + 桌面打包脚本 + GitHub Actions CI/Release | `claude` (`auto/deepseek-v4.1-flash`) 脚本与资产 + `agy` (`carbon`) GitHub Actions | `medium` | Python `py_compile` + 资产清单与校验单元测试全绿 |
| **阶段 3** | 跨会话安全盲审 + 三端交叉编译 + Windows 实机 API 冒烟 + 内置 `browser` 三平台 UI 走查截图 + README 收尾 | 隔离会话 `agy` (`carbon`, `--readonly`) + 内置 `browser` (`flash`) + `claude` (`auto/kimi-k3.2-flash`) | `high` / `medium` | 全部测试全绿、实机探针 200、三平台截图无飞牛硬编码残留 |

---

## 一、阶段 1：Docker 双架构支持 (`docker` 平台 + 多阶段镜像 + 探针)

### Task 1.1: 扩展 `internal/config` 支持 `docker`/`windows`/`darwin`、零配置目录、`UMASK` 与首启环境变量

**Files:**
- Create: `internal/config/defaults.go`
- Modify: `internal/config/config.go`
- Modify: `internal/config/media_perm.go`
- Modify: `cmd/server/main_test.go`（补充 `t.Setenv("LISTEN_ADDR", "127.0.0.1")` 彻底消除 Windows 防火墙测试弹窗）
- Test: `internal/config/config_test.go`

- [x] **Step 1: 编写平台推断与默认路径单元测试 (`internal/config/config_test.go`)**
  - 验证现有 `TRIM_PKGVAR` 非空且 `APP_PLATFORM=""` 时仍返回 `Platform == "linux"`（100% 保持老测试不变）；
  - 验证 `APP_PLATFORM=docker` 未传 `TRIM_PKGVAR` / `TRIM_DATA_SHARE_PATHS` 时回填自定义根目录（测试中可通过可注入 base dir 或显式传入临时路径测试 `DefaultPlatformPaths`），且 `SetupAllowed(false) == true`；
  - 验证 `LoadDesktop()` 默认 `ListenAddr == "127.0.0.1"`、`Platform` 等于 `"windows"`/`"darwin"`；
  - 验证 `ADMIN_PASSWORD` / `ADMIN_PASSWORD_FILE` 在无 `init.json` 且 `!hasAdmin` 时可被 `ConsumeInit(false)` 消费，已有管理员时忽略；
  - 验证 `UMASK=002` 与 `UMASK=022` 下 `media_perm` 的目录/文件权限计算。

- [x] **Step 2: 实现 `internal/config/defaults.go`、`config.go`、`media_perm.go` 与 `cmd/server/main_test.go` 回环修复**
  - 新增常量 `PlatformFnOS="fnos"`, `PlatformSynology="synology"`, `PlatformLinux="linux"`, `PlatformDocker="docker"`, `PlatformWindows="windows"`, `PlatformDarwin="darwin"`；
  - 实现 `LoadOptions{Desktop bool}`、`LoadWithOptions(opts)`、`LoadDesktop()`、`IsDesktop()`；
  - 实现 `hasLegacyNASEnv()` 保护旧单测断言；
  - 在 `cmd/server/main_test.go` 所有启动 `run(ctx, nil, ...)` 的测试中设置 `t.Setenv("LISTEN_ADDR", "127.0.0.1")`。

- [x] **Step 3: 新增 `cmd/server/healthcheck.go` 子命令**
  - Modify: `cmd/server/main.go`（`usage` 与 `switch cmd` 增加 `"healthcheck"` 分支）
  - Create: `cmd/server/healthcheck.go`（直连 `127.0.0.1:<TRIM_SERVICE_PORT>/api/health`，兼容 HTTP 与本机自签 HTTPS，超时 3s，校验 HTTP 200 与 JSON `"version"` 字段）
  - Test: `cmd/server/cli_test.go` 增加 `TestHealthcheckCommand`。

### Task 1.2: 编写多阶段双架构 `Dockerfile`、`docker/entrypoint.sh`、`.dockerignore`、`docker-compose.yml` 与部署指南

**Files:**
- Create: `Dockerfile`
- Create: `.dockerignore`
- Create: `docker/entrypoint.sh`
- Create: `docker-compose.yml`
- Create: `docs/docker-guide.md`
- Test: `cmd/server/docker_test.go`（校验 Dockerfile stage 结构、`entrypoint.sh` LF 换行符与 bash 语法、`docker-compose.yml` YAML 合法性）

- [x] **Step 1: 实现 `Dockerfile`（`web-builder` -> `go-builder` -> `assets-fetcher` -> `runtime-base` -> `lite` / `full`）**
  - 运行时基于 `debian:bookworm-slim`，安装 `ca-certificates tzdata tini gosu ffmpeg`；
  - 复用 `scripts/binary_assets.py` 做 `tdl` 与 `sing-box` 的 SHA-256 + ELF `e_machine` 强校验；
  - `HEALTHCHECK` 调用 `/usr/local/bin/tg-fnos-dl healthcheck`。
- [x] **Step 2: 实现 `docker/entrypoint.sh`（强制 LF 换行，在 `.gitattributes` 锁定 `*.sh text eol=lf`）**
  - 支持 `PUID` / `PGID` / `UMASK` / `TZ`；
  - 对 `$TRIM_PKGVAR` (`/data`) 收敛 `0700` 与属主，对 `/downloads` 绝不递归 `chown -R` 既有大媒体库；
  - 使用 `exec gosu "${PUID}:${PGID}" /usr/local/bin/tg-fnos-dl "$@"` 降权运行。
- [x] **Step 3: 编写 `docker-compose.yml`、`docs/docker-guide.md` 与 `cmd/server/docker_test.go` 并执行阶段 1 门禁 + 只读盲审**
  - 运行 `go test -count=1 ./...`；
  - 运行 `GOOS=linux GOARCH=amd64 go build ./cmd/server` 与 `GOOS=linux GOARCH=arm64 go build ./cmd/server`。

---

## 二、阶段 2A：Go 跨平台底座（macOS + Windows + 动态授权目录 + `DesktopBridge`）

### Task 2A.1: 捆绑二进制发现与 Windows 保留设备名防护

**Files:**
- Modify: `internal/config/path.go`（新增 `bundledBinaryCandidates`、`DiscoverTDL`、`ValidateDynamicRoot`，升级 `DiscoverSingBox`、`DiscoverFFmpeg` 兼容 `<exeDir>`、`<exeDir>/bin`、macOS `../Resources/bin` 与 `/opt/homebrew/bin`）
- Modify: `internal/engine/tdl/adapter.go`（`tdl.New` 改调 `config.DiscoverTDL(cfg.TDLBin)`；`clearLogs` 对 Windows 文件占用重试 3 次）
- Modify: `internal/ruleengine/path.go`（`sanitize` 过滤 Windows 保留设备名 `CON`/`PRN`/`AUX`/`NUL`/`COM1-9`/`LPT1-9` 及其带扩展名形式如 `NUL.mp4`）
- Test: `internal/config/config_test.go`, `internal/ruleengine/routing_test.go`

- [x] **Step 1: 实现捆绑二进制发现、动态根目录安全校验 `ValidateDynamicRoot` 与 Windows 保留设备名过滤并补齐单测**

### Task 2A.2: macOS (`darwin`) 与 Windows (`windows`) 底层 OS 适配层补齐

**Files:**
- Create: `internal/server/volume_darwin.go` (`//go:build darwin`)
- Modify: `internal/server/volume_other.go` (`//go:build !linux && !windows && !darwin`)
- Create: `internal/downloader/space_darwin.go` (`//go:build darwin`)
- Modify: `internal/downloader/space_other.go` (`//go:build !linux && !windows && !darwin`)
- Create: `internal/childproc/process_darwin.go` (`//go:build darwin`)
- Create: `internal/childproc/process_windows.go` (`//go:build windows`：嵌套 Job Object `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` + `CREATE_NO_WINDOW` + `CreateToolhelp32Snapshot` 防 PID 复用进程树终止)
- Modify: `internal/childproc/process_other.go` (`//go:build !linux && !darwin && !windows`)
- Modify: `internal/proxy/process.go`（Windows `EWINDOWS`/`ErrUnsupported` 下立即 `cancel()` 跳过 3s 空等）
- Rename/Modify: `internal/engine/tdl/terminal_linux.go` -> `internal/engine/tdl/terminal_unix.go` (`//go:build linux || darwin`)
- Create: `internal/engine/tdl/terminal_windows.go` (`//go:build windows`：Win32 `CreatePseudoConsole` ConPTY 实现 + `.test.exe` 管道兼容)
- Modify: `internal/engine/tdl/terminal_other.go` (`//go:build !linux && !darwin && !windows`)
- Modify: `internal/engine/tdl/login.go`（`s.enter` 字段化 + ConPTY 光标定位 VT 序列剥离兼容）
- Test: `internal/childproc/process_windows_test.go`, `internal/engine/tdl/terminal_windows_test.go`

- [x] **Step 1: 实现全部 `darwin` 与 `windows` 系统调用文件及单元测试**
- [x] **Step 2: 验证 Windows 实机进程树杀死 & ConPTY 测试全绿，且 `GOOS=darwin GOARCH=arm64/amd64 go vet ./...` 零错误**

### Task 2A.3: `internal/auth` 会话签发、`internal/server/roots.go` 动态根目录快照与 `internal/server/desktop.go` 桥接路由

**Files:**
- Modify: `internal/auth/auth.go`（新增 `(m *Manager) IssueSession() (string, error)`）
- Create: `internal/server/roots.go`（`atomic.Pointer[rootsSnapshot]`、`s.allowedRoots()`、`s.accessibleRoots()`、`AuthorizeDesktopRoot`、`RevokeDesktopRoot`、启动恢复 `desktop_authorized_roots_v1`）
- Create: `internal/server/desktop.go`（`DesktopBridge` 纯 Go 接口、`/api/desktop/bootstrap`、`/api/desktop/state`、`/api/desktop/fs/pick-dir`、`/api/desktop/fs/roots`、`/api/desktop/fs/reveal`、`/api/desktop/window/close-action`）
- Modify: `internal/server/server.go` & 相关读取 `s.cfg.AllowedRoots` / `s.cfg.AccessibleRoots` 的 handler 统一走 `s.allowedRoots()` / `s.accessibleRoots()`；`GET /api/auth/status` 增加 `desktop: s.desktop != nil` 与 `loopback_local` 标识；用户主动修改管理员密码时将 `desktop_auto_login` 置为 `"0"`。
- Test: `internal/server/desktop_test.go`（覆盖一次性票据单次消费/重放拒绝/过期拒绝、动态授权目录热生效、被引用根目录 409 拒绝移除、沙箱外 `reveal` 403 拦截）

- [x] **Step 1: 实现 `IssueSession`、`roots.go`、`desktop.go` 及 `desktop_test.go` 并跑通全量 `go test ./...`**

---

## 三、阶段 2B：Vue 3 前端平台感知 + Wails v2 独立桌面窗口 (`cmd/desktop`)

### Task 2B.1: Vue 3 前端多平台文案去飞牛硬编码与桌面原生交互接入

**Files:**
- Modify: `web/src/models.ts`（扩展 `Platform = 'fnos' | 'synology' | 'linux' | 'docker' | 'windows' | 'darwin'`、`Auth` 新增 `desktop?: boolean`、`loopback_local?: boolean`，新增 `DesktopState` 类型）
- Create: `web/src/platform.ts`（集中封装平台显示名称、路径占位符如 `/downloads` vs `D:\Videos\TelePull` vs `/Users/you/Movies/TelePull` vs `/vol1/...`、重置密码命令提示、是否显示飞牛网关/CSP 设置项等纯函数）
- Modify: `web/src/api.ts`（新增 `desktopState`、`desktopPickDir`、`desktopRevokeRoot`、`desktopRevealPath`、`desktopSetCloseAction` API 方法）
- Modify: `web/src/Login.vue`（支持 `docker`/`windows`/`darwin` 平台标题与指引；`loopback_local` 回环免勾选局域网明文警告）
- Modify: `web/src/Directory.vue`（桌面端展示「选择本地文件夹」原生按钮、动态已授权目录列表与移除按钮、「在资源管理器/Finder 中打开」按钮；Docker/Win/Mac 下替换“请在 NAS 文件夹权限中授予读写权限”为对应平台指引）
- Modify: `web/src/Settings.vue`（桌面端新增「窗口关闭行为：最小化到系统托盘后台运行 / 直接退出程序」卡片；非 `fnos` 平台隐藏飞牛桌面内嵌 CSP `:5667` 专属提示）
- Modify: 清理非 `fnos` 平台下直出“飞牛/飞牛影视”字样的组件（在 `fnos` 下保留原样，其他平台显示通用文案“TelePull / 本地媒体库 (Emby / Jellyfin / Plex / 飞牛影视)”）：`web/src/Logs.vue`、`Queue.vue`、`Scans.vue`、`Sources.vue`、`Layout.vue`、`Notifications.vue`、`RoutingRules.vue`、`OnboardingWizard.vue`、`ConfigBackupPanel.vue`、`RetentionTrashPanel.vue`、`StoragePoolsPanel.vue`、`Account.vue`。

- [x] **Step 1: 完成前端多平台适配与桌面原生交互组件，执行 `npm run typecheck && npm run build` 零报错通过**

### Task 2B.2: 实现 `cmd/desktop` Wails v2 独立窗口应用（Windows & macOS）

**Files:**
- Create: `cmd/desktop/go.mod` & `cmd/desktop/go.sum`
- Create: `cmd/desktop/wails.json`
- Create: `cmd/desktop/main.go`（`SingleInstanceLock`、深色无闪烁引导页 HTML、Wails 窗口配置、`Mac.OnFileOpen`/`WindowShouldClose` 适配）
- Create: `cmd/desktop/app.go`（`DesktopApp` 实现 `server.DesktopBridge`：`127.0.0.1:0` 进程内启动 `server.Server`、首次随机高熵密码自动初始化、256-bit 一次性引导票据、原生 `OpenDirectoryDialog`、优雅停机顺序）
- Create: `cmd/desktop/reveal_windows.go` & `cmd/desktop/reveal_darwin.go` & `cmd/desktop/reveal_other.go`
- Create: `cmd/desktop/tray_windows.go`（纯 Go Win32 `Shell_NotifyIconW` 系统托盘图标 +「显示主窗口 / 打开默认下载目录 / 退出 TelePull」右键菜单，双击托盘唤醒主窗口）
- Create: `cmd/desktop/tray_darwin.go` & `cmd/desktop/tray_other.go`
- Create: `cmd/desktop/build/appicon.png`（复用 `fpk/ICON_256.PNG`）、`cmd/desktop/build/windows/icon.ico`（由 PNG 生成标准多尺寸 ICO）
- Test: `cmd/desktop/app_test.go`（测试桌面启动生命周期、一次性票据 302 签发 Cookie、关闭策略切换）

- [x] **Step 1: 创建 `cmd/desktop` 子模块并运行 `go mod tidy`、`go test ./...`**
- [x] **Step 2: 在 Windows 本机执行 `wails build`（或带 `-webview2 download` 纯 Go 构建）产出真实 `TelePull.exe` 独立桌面程序，并验证 `GOOS=darwin` 下 Go 代码层编译检查**

---

## 四、阶段 2C：多平台二进制资产清单、打包脚本与 GitHub Actions CI/Release

### Task 2C.1: 扩展 `scripts/third_party_assets.json` 与 `scripts/binary_assets.py` 支持 Win/Mac (ZIP + PE + Mach-O)

**Files:**
- Modify: `scripts/third_party_assets.json`（保留 `linux-amd64`/`linux-arm64` 完全不变以兼容 `fpk_test.go`，新增 `darwin-amd64`、`darwin-arm64`、`windows-amd64`、`windows-arm64` 官方 Release URL 与已核实 SHA-256）
- Modify: `scripts/binary_assets.py`（支持 `.zip` 安全防穿越解压；新增 Windows PE `IMAGE_FILE_MACHINE_AMD64 (0x8664)` / `ARM64 (0xAA64)` 头校验与 macOS Mach-O 64-bit `CPU_TYPE_X86_64 (0x01000007)` / `CPU_TYPE_ARM64 (0x0100000C)` 及 Fat Universal 头校验）
- Create: `scripts/build_desktop.py`（一键构建前端 -> 下载校验对应平台 `tdl` + `sing-box` -> 调用 `wails build` -> 组装 Windows 便携版 `.zip` / macOS `.app` + `.dmg` 目录结构并输出 SHA-256）
- Test: `cmd/server/fpk_test.go`（扩展测试覆盖新增的 Win/Mac 资产校验与 `build_desktop.py` `py_compile`）

**官方已核实 SHA-256 清单：**
- `tdl v0.20.4`:
  - `darwin-amd64` (`tdl_MacOS_64bit.tar.gz`, member `tdl`): `e9c41d70a706e301666e8973cf08c9cb711ba9c11ed0711c8a113835e2fc4e41`
  - `darwin-arm64` (`tdl_MacOS_arm64.tar.gz`, member `tdl`): `7ea79e68c3f46a5dccdbd0356220a3a689cc00d715fbce9dcabde7f18bb99365`
  - `windows-amd64` (`tdl_Windows_64bit.zip`, member `tdl.exe`): `3f219779c07a4be628c34491b9910c18a3b0a0ca0b0aa4f283bb83ab33b007c8`
  - `windows-arm64` (`tdl_Windows_arm64.zip`, member `tdl.exe`): `70d933fb511ffc96f22ee0f896e64e2d1921ba108c527fdf5f4a82c66c4b8ec7`
- `sing-box 1.14.11`:
  - `darwin-amd64` (`sing-box-1.14.11-darwin-amd64.tar.gz`, member `sing-box-1.14.11-darwin-amd64/sing-box`): `b279108c39f7ad7c5c949e41abf451277df2ef6b09c5561739d2df63eb53607b`
  - `darwin-arm64` (`sing-box-1.14.11-darwin-arm64.tar.gz`, member `sing-box-1.14.11-darwin-arm64/sing-box`): `d0a70b99f597a6c8fdda1e74f3d378f534dea04c2ca43517f25717545b33f01a`
  - `windows-amd64` (`sing-box-1.14.11-windows-amd64.zip`, member `sing-box-1.14.11-windows-amd64/sing-box.exe`): `8cccfc8e6c8f1fe5c52095f62140b86c0b507a94b94010db4281b7dec7c27405`
  - `windows-arm64` (`sing-box-1.14.11-windows-arm64.zip`, member `sing-box-1.14.11-windows-arm64/sing-box.exe`): `a5f7c429fd35d258310f47ecd5a2ba94e1758dd41ae7ef2608072389010c3312`

- [x] **Step 1: 更新 `third_party_assets.json`、`binary_assets.py`、新建 `build_desktop.py` 并通过测试**

### Task 2C.2: 新增 GitHub Actions 多平台 CI 与自动发布工作流

**Files:**
- Create: `.github/workflows/ci.yml`（PR / Push 自动跑：`ubuntu-latest` + `windows-latest` + `macos-14` Go 单测、前端 TypeCheck & Build、Docker Buildx 构建校验、Wails Windows/macOS 构建校验）
- Create: `.github/workflows/release.yml`（Tag `v*` 自动构建并发布：飞牛 `.fpk`、群晖 `.spk`、GHCR 双架构 Docker 镜像 `:latest`/`:lite`、Windows Wails 桌面包 `.zip`/NSIS 安装器、macOS `arm64`/`amd64` `.dmg` 及统一 `SHA256SUMS.txt`）

- [x] **Step 1: 编写 `.github/workflows/ci.yml` 与 `.github/workflows/release.yml` 并做 YAML 结构校验**

---

## 五、阶段 3：总审查、全量测试、实机与浏览器 UI 验收及文档收尾

- [x] **Step 1: 跨会话安全与质量盲审**
  - 启动全新只读 `cospan` 会话（`agy --model carbon --effort high --readonly` + `claude --model auto/deepseek-v4.1-flash --readonly`），重点审计：动态 `AllowedRoots` 是否有绕过原生对话框提权路径、`bootstrap` 票据防重放、Windows 子进程 `CREATE_NO_WINDOW` 与 Job Object 泄漏、Docker `entrypoint.sh` 符号链接/权限逃逸、向后兼容性；发现问题立即修复。
- [x] **Step 2: 确定性全量门禁验收**
  - 根目录 `go test -count=1 ./...` 全绿；
  - `cmd/desktop` 子模块 `go test -count=1 ./...` 全绿；
  - `web` 目录 `npm run typecheck && npm run build` 全绿；
  - 交叉编译矩阵：`linux/amd64`、`linux/arm64`、`windows/amd64`、`darwin/arm64`、`darwin/amd64` 服务端编译全绿，Windows 本机 Wails `TelePull.exe` 构建产物校验通过；
  - Windows 本机实机启动服务（绑定 `127.0.0.1`），执行 `tg-fnos-dl healthcheck` 探针与 `/api/auth/status` 实机核验。
- [x] **Step 3: 内置 `browser` 子 Agent (`flash`) 多平台 UI 视觉与交互验收**
  - 分别以 `APP_PLATFORM=docker`、`APP_PLATFORM=windows`（含模拟/真实桌面桥接态）、`APP_PLATFORM=darwin` 启动本地 Mock 服务（绑定 `127.0.0.1`），委派内置 `browser` 子 Agent 登录并走查首启/登录页、总览、存储目录页、系统设置页，截图验证无飞牛专属硬编码残留且平台特色交互正常。
- [x] **Step 4: 文档收尾 (`README.md`、`docs/desktop-guide.md`、`docs/docker-guide.md`)**
  - 由 `claude` (`auto/kimi-k3.2-flash`) 更新 `README.md` 支持矩阵（fnOS / Synology / Docker / Windows / macOS）与快速上手文档。
