# TG 视频下载器 · tg-fnos-dl (v2.0)

在飞牛 NAS 上同步 Telegram 频道、群组和收藏夹的视频，支持 **订阅级 `#标签` 白名单自动筛选与跨目录分流、收藏夹 `#标签` 遥控器、单链接随手下、消息通知与飞牛影视联动**。使用自己的 Telegram 账号授权，无需申请 `api_id` 或 `api_hash`。请只下载有权访问和保存的内容。

**首次部署**建议先用少量测试视频走通 [安装与授权](#安装与授权)、[HTTPS 访问](#https-访问) 和 [实机验收](#phase-0-实机验收)，再开启大批量历史扫描。

> **群晖 Synology DSM 7 用户**：现已支持群晖套件中心原生 `.spk` 手动安装包（`x86_64` / `arm64` 双架构，免 Docker），完整的群晖安装向导、共享文件夹「系统内部帐号」授权、群晖反向代理 WebSocket 配置与运维说明请参阅 **[《群晖 Synology DSM 7 安装与使用指南》(docs/synology-dsm7-guide.md)](docs/synology-dsm7-guide.md)**。

## 工作方式

- Vue 3 管理台通过 REST 和 WebSocket 访问 Go 服务。Vite 构建结果嵌入单个服务程序，无需在 NAS 上安装 Node.js、Python 或 Docker。
- Go 服务管理单管理员登录、订阅轮询、历史扫描、任务队列与断点恢复。SQLite 保存设置、消息水位和下载索引，下载完成后校验产物，遇到同名异内容文件会保留已有文件。
- 服务通过独立子进程调用固定版本的 `iyear/tdl v0.20.4`。控制与下载可共用一个会话，也能分别授权。系统 FFmpeg 可选，用于截帧生成本地封面。
- **标准包内置代理核心 `SagerNet/sing-box v1.14.11`**（位于 `bin/sing-box`，无需 root / TUN 权限，也不额外开放端口），作为独立子进程在本地回环提供带认证 SOCKS5，供主程序和 `tdl` 复用。支持外部代理（SOCKS5 / HTTP / HTTPS）与内置代理两种模式，内置代理支持 **VLESS / VMess / Trojan / Shadowsocks (SS) / Hysteria2 / SOCKS / HTTP** 协议及 **Base64 订阅导入**。
- 启动脚本在 `bin/sing-box` 存在且可执行时自动导出 `SING_BOX_BIN`；Lite 轻量包（`--without-sing-box` / `--lite`）不包含 `bin/sing-box`，也可通过外部环境变量 `SING_BOX_BIN` 指定受信任的 `sing-box` 可执行文件绝对路径。
- 应用以专用用户运行。私有目录 `TRIM_PKGVAR` 存放 `db/app.db`、`secret.key`、`tdl_home/`、`tmp/` 和 `logs/app.log`。归档视频放在授权共享目录中。勿把私有目录加入媒体库或共享给其他用户。

## 安装与授权

1. 目标系统为 fnOS 1.2.0 及以上。用 `uname -m` 确认硬件，`x86_64` 选择 `x86.fpk`，`aarch64` 选择 `arm.fpk`。两者都是 64 位包。检查 TCP 18880 空闲，系统具备 Bash、flock、setsid、realpath、curl 和常用 GNU 文件工具。
2. 对照构建输出核验 SHA-256。在「应用中心 → 手动安装」选择对应安装包。本地未签名包可能触发未经验证提示，限测试设备使用。签名校验失败时请重新核实包来源与证书，参阅[官方安装指南](https://developer.fnnas.com/docs/quick-started/test-application/)。
3. 在安装向导中设置独立的 Web 管理员强密码，UTF-8 编码最多 72 字节。代理可留空，或填写不含账号、密码的 `socks5://192.168.1.10:1080`、HTTP 或 HTTPS 代理地址，须含端口。带认证的代理请在管理台通过 HTTPS 配置。
4. 启动应用。默认共享目录为 `tg-fnos-dl`。如需使用已有媒体目录，在「系统设置 → 应用 → TG 视频下载器 → 文件夹权限」授予目标目录读写权限，再给飞牛影视该目录的读取权限。重启下载器，在「系统设置 → 下载与归档」浏览、选择目录并保存。已有订阅请分别编辑目标，改变默认值不会搬迁旧文件。
5. 启动脚本将 `TRIM_DATA_ACCESSIBLE_PATHS` 中的额外授权追加到 `TRIM_DATA_SHARE_PATHS`，保留默认共享目录在首位。若看不到目录，先核对授权、挂载状态和应用用户的写权限。符号链接不能绕过目录白名单。请勿对整个存储池开放写权限。

在 NAS 上执行 `curl -fsS http://127.0.0.1:18880/api/health`，应返回版本、`engine_mode` 和 `engine_ready`。生产模式应为 `tdl` 且引擎就绪。HTTP 返回成功只代表服务可访问，仍需检查引擎状态及 Telegram 授权。

## HTTPS 访问

桌面图标只对管理员可见，独立的 18880 端口仍需网络访问控制。**先在防火墙上限制直连，再输入密码、代理凭据或 Telegram 验证码。** 推荐使用 NAS 上的 HTTPS 反向代理，将独立域名的根路径转到 `http://127.0.0.1:18880`，仅允许受信网络或 VPN 访问。不要直接映射该端口到公网。

以下 Nginx 片段放在已配置可信证书的 HTTPS `server` 中。代理应覆盖客户端提供的转发协议，保留浏览器实际访问的主机和端口，并支持 WebSocket 升级。

```nginx
location / {
    proxy_pass http://127.0.0.1:18880;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 3600s;
    client_max_body_size 55m;
}
```

通过 `https://tg.example.com/` 独立打开管理台。检查会话 Cookie 带 `Secure`、`HttpOnly`，浏览器的 `/ws` 请求应返回 `101`。出现 403 时先核对 Host、Origin 和外部协议。桌面入口按设计使用 HTTP iframe，HTTPS 桌面可能拦截混合内容，此时直接使用 HTTPS 独立窗口。需要内嵌时在「系统设置 → 管理安全 → 飞牛内嵌访问」逐行添加确切的桌面来源，如 `https://nas.example.com:5667`，不带路径。此设置只控制 CSP，无法解除浏览器的混合内容或跨站 Cookie 限制。

自行运行 `serve` 时，也可以同时设置 `TLS_CERT_FILE` 与 `TLS_KEY_FILE` 启用内置 HTTPS。`TLS_AUTO_SELF_SIGNED=true` 仅适合临时测试。原生包的桌面入口和本机健康检查按 HTTP 配套，默认使用反代终止 TLS。

## 登录、账号画像与队列调度

1. 用安装向导设置的管理员密码登录。在「系统设置 → 网络与代理」选择外部代理或内置代理模式（内置支持 VLESS / VMess / Trojan / SS / Hysteria2 / SOCKS / HTTP 节点链接与 Base64 订阅导入），测试连通性与代理测速并保存设置。
2. **默认只需扫码登录 1 次**即可完整运行监听、扫描与下载：在 Telegram 手机端打开「设置 → 设备 → 连接桌面设备」扫描二维码（或使用手机号登录、导入未设锁屏密码的 Desktop `tdata`）。
3. 登录后在「系统设置 → Telegram 账号」可查看 **账号画像卡片**（昵称、`@username`、今日/累计入库统计、数据中心 DC 节点建议、限流冷却状态），并按是否开通 **Telegram Premium 会员** 一键应用推荐并发档位：
   - **稳健档（普通账号推荐）**：2 并发 × 4 线程
   - **均衡档**：2 并发 × 8 线程
   - **会员高速档（Premium 推荐）**：4 并发 × 12 线程
4. **进阶可选 · 并发加速通道（边下边扫）**：仅当长期下载数 GB 大视频且希望同时零阻塞检查新消息时，展开底部「并发加速通道」用**同一 Telegram 账号**额外授权一次专用下载通道即可开启双会话并行（请勿手动复制会话文件）。
5. **人性化下载队列**：
   - 队列拆分为 **「活跃队列」** 与 **「已完成与历史」** 双视图，支持文件名/`#标签`/消息号实时检索。
   - **全局暂停**：支持 **安全暂停**（等当前正在传输的文件完成后自动停下，不浪费已下载流量）、**立即停止**，以及 **暂停 1 小时 / 暂停至今晚 23:00 自动恢复**。
   - **单任务控制**：一态一主按钮 + `⋯` 更多菜单；大文件（默认 ≥ 300 MB）自动独立成批防波及，连续无进度（默认 90 秒）自动触发看门狗重连。
   - **覆盖重下与分级删除**：已完成任务重新下载可选 **「覆盖原文件（先校验新文件再原子替换，不留重复副本）」** 或 **「保留原文件另存」**；删除记录可选仅清记录或同时删除 NAS 本地视频与伴生封面/NFO。

## `#标签` 智能路由、单链接随手下与通知联动

1. **订阅级 `#标签` 自动下载与跨目录分流**：
   - 在「订阅源 → 编辑与标签」中，支持将接收策略切换为 **「白名单模式：仅下载命中 `#标签` 规则的视频」**，或配置黑名单排除 `#标签`（如 `#广告`、`#预告`）。
   - 每条分流规则支持 `OR / AND / NOT` 标签组合、关键词叠加、**跨已授权共享目录直投**、独立覆盖飞牛影视布局（剧集/电影/平铺）、自动高优置顶，以及同存储卷硬链接多分类归档（零额外磁盘占用）。
   - 编辑订阅时可点击 **「嗅探频道 `#标签`」** 从最近消息高频标签气泡云中一键点选建规则，并用 **「试跑预览」** 核对真实落盘路径示例；已下载存量文件支持先预览移动清单再一键整理。
2. **收藏夹 `#标签` 遥控器**：
   - 订阅个人「收藏夹 Saved Messages」并启用遥控器后，手机转发他人视频无法附带文字时，只需先在收藏夹发一条纯文本（如 `#纪录片`），接下来指定时间窗（默认 10 分钟）内连续转发的无标签视频会自动继承该标签并分类入库（发送 `#结束` 立即重置）。
3. **单链接「随手下」与快捷指令 API**：
   - 顶部栏常驻 **「链接下载」** 按钮，粘贴单条或多条 `https://t.me/频道名/123` 或 `https://t.me/c/频道ID/78` 链接即可解析视频/合集并入队。
   - 在「系统设置 → 管理安全」可生成仅限入队权限的 **快捷下载 API 令牌**，供 iOS 快捷指令 / 手机端通过 `POST /api/quick-download/webhook`（携带 `Authorization: Bearer <令牌>`）一键推送链接到飞牛。
4. **消息推送与媒体库刷新回调**：
   - 在「系统设置 → 通知与联动」支持配置 **Telegram Bot 推送**（可复用应用代理）、**飞书 / 企业微信 / Bark / 通用 JSON Webhook**（支持入库批次汇总防刷屏与空间不足/掉线/限流告警），以及入库后自动触发 Emby / Jellyfin / 自定义媒体库刷新 Webhook。

## 飞牛影视媒体库

建议按布局分开建库，媒体库根目录选频道文件夹的上一级。给飞牛影视读取权限后，在媒体库中优先使用本地 NFO 与图片，关闭可能覆盖自定义标题和封面的在线刮削，再重新扫描。

| 下载器布局 | 默认视频相对路径示例 | 建库方式与本地元数据 |
| --- | --- | --- |
| 频道剧集 `tvshow` | `旅行/Season 2026/旅行 S2026E0001 - 海边.mp4` | 电视剧库。频道为剧名，年份为季，读取 `tvshow.nfo`、`poster.jpg`、分集 NFO 和 `-thumb.jpg` |
| 独立影片 `movie` | `旅行/2026-01-02_海边_42/2026-01-02_海边_42.mp4` | 电影库。每片一个目录，读取同名 NFO、`poster.jpg` 和 `fanart.jpg` |
| 平铺视频 `flat` | `旅行/海边_42.mp4` | 按文件夹浏览或使用本地视频库，读取同名 NFO 和 `-poster.jpg`，适合短视频 |

多段视频会附加分段编号。模板仅控制文件名，可用 `{channel}`、`{category}`、`{tag}`、`{filename}`、`{year}`、`{month}`、`{date}`、`{title}`、`{msg_id}`、`{part}`、`{ext}`，扩展名放在末尾。命中的分类规则与原始 `#标签` 会自动写入 `.nfo` 的 `<genre>` 与 `<tag>`，方便在飞牛影视中按类型筛选。保留默认剧集模板有助于识别季集号。FFmpeg 缺失时仍可写入 NFO。可在下载与归档设置中指定可信、可执行且非全局可写的 FFmpeg 绝对路径，再重建媒体资源。

## Phase 0 实机验收

在两种架构的目标 NAS 上分别运行。以应用专用用户打开 Bash，确认路径与安装实例对应。以下示例通过飞牛的 `target` 和 `var` 链接定位真实目录，**将共享路径替换为本机已授权的实际目录**。报告保存在应用私有目录，避免泄露到共享盘。

```bash
umask 077
app=/var/apps/tg-fnos-dl
export TRIM_APPDEST="$(realpath -e "$app/target")"
export TRIM_PKGVAR="$(realpath -e "$app/var")"
export TRIM_DATA_SHARE_PATHS="/vol1/tg-fnos-dl"
export TDL_BIN="$TRIM_APPDEST/bin/tdl"
cli="$TRIM_APPDEST/bin/tg-fnos-dl"
"$cli" version
"$cli" verify-tdl --target "${TRIM_DATA_SHARE_PATHS%%:*}" --format markdown > "$TRIM_PKGVAR/phase0.md"
```

基础命令会探测 tdl 版本与隔离环境、FFmpeg、进程组、目标目录防覆盖发布及日志脱敏，输出含 **18 项**检查的报告。不指定 `--target` 且没有共享路径时只会测试临时目录。可附加 `--ffmpeg /usr/bin/ffmpeg --sample /实际路径/样本.mp4`，或使用 `--raw /实际路径/export.json` 核验本地导出样本。全部参数见 `"$cli" verify-tdl --help`。

**在线样本需要先登录控制会话，再从应用中心停服**，避免与服务争用会话锁。把示例数字替换为已授权频道的原始正整数 ID 和视频消息 ID。验收进程会使用 `control` 会话。需要代理时通过下面的隐藏输入设置，勿将凭据写入命令历史。

```bash
read -rsp '验收代理地址，直连请留空 ' VERIFY_TDL_PROXY
echo
export VERIFY_TDL_PROXY
"$cli" verify-tdl --peer channel:123 --download channel:123/42 \
  --download channel:456/42 --target "${TRIM_DATA_SHARE_PATHS%%:*}" \
  --format json > "$TRIM_PKGVAR/phase0-live.json"
result=$?
unset VERIFY_TDL_PROXY
echo "验收退出码 $result"
```

`--raw` 与 `--peer` 互斥。每个对话最多一条下载样本，总计最多 4 条、128 MiB，测试批次结束会清理样本。测试后从应用中心重新启动服务。

- `NO-GO` 或 `failed` 表示探测失败。`PENDING`、`partial` 和 `manual` 表示仍有人工验证项，`degraded` 表示功能降级。默认退出码为零不能代替完整验收。`--strict` 会在仍需人工核验时返回非零。
- 按报告逐项补齐证据，尤其是安装向导与启停、重启保留登录、双会话并行、跨盘防覆盖、异常中断恢复、HTTPS 与 WebSocket、脱敏巡检，以及禁止直连后的真实代理导出与下载。记录系统版本、架构、命令、样本和结果，移除敏感信息。
- 逐任务完成状态、原子防覆盖、凭据保密或账号与消息身份有任何一项无法确认时，停止生产部署。完整标准见[设计文档第 10 章](docs/superpowers/specs/2026-12-12-fnos-telegram-video-downloader-design.md)。

## 本地开发与 Mock 模式

准备 Go 1.22 或兼容版本、Node.js 20 与 npm。在仓库根目录按 `web/package-lock.json` 安装依赖并生成嵌入资源。

```bash
npm --prefix web ci
npm --prefix web run typecheck
npm --prefix web run build
go test -v -count=1 ./...
go vet ./...
```

在隔离的开发网络中运行，服务会监听所有接口。使用独立测试目录，勿指向 NAS 的生产数据。

```bash
mkdir -p .localdata/mock-share
export APP_ENV=development ENGINE_MODE=mock
export TRIM_PKGVAR="$PWD/.localdata/mock-var"
export TRIM_DATA_SHARE_PATHS="$PWD/.localdata/mock-share"
go run ./cmd/server serve
```

Windows PowerShell 可使用以下命令。

```powershell
New-Item -ItemType Directory -Force .localdata/mock-share | Out-Null
$env:APP_ENV = 'development'
$env:ENGINE_MODE = 'mock'
$env:TRIM_PKGVAR = Join-Path $PWD '.localdata/mock-var'
$env:TRIM_DATA_SHARE_PATHS = Join-Path $PWD '.localdata/mock-share'
go run ./cmd/server serve
```

打开 `http://127.0.0.1:18880/` 设置开发密码。Mock 内置演示频道、群组和收藏夹，无需连接 Telegram。默认生成模拟字节，验证真实截帧前可设置 `MOCK_VIDEO_PATH` 为本机 MP4 绝对路径，`MOCK_VIDEO_DURATION_SEC` 为实际秒数。另开终端执行 `npm --prefix web run dev` 可使用 Vite 热更新，`/api` 和 `/ws` 会转发到 18880。

## 构建双架构安装包

在构建机准备 Python 3.9+、curl、Go、Node.js 与 npm。首次运行 `npm --prefix web ci` 和 `go mod download`。两个入口共享 `scripts/build_fpk.py`，无需额外 Python 包。建议将[官方 fnpack](https://developer.fnnas.com/docs/cli/fnpack/) 放入 PATH。

```powershell
powershell -ExecutionPolicy Bypass -File scripts/build-fpk.ps1 -Arch all
powershell -ExecutionPolicy Bypass -File scripts/build-fpk.ps1 -Arch arm -Version 2.0.0 -TdlCacheDir D:\tdl-cache -CacheDir D:\proxy-cache -Offline
powershell -ExecutionPolicy Bypass -File scripts/build-fpk.ps1 -Arch x86 -Lite
```

```bash
bash scripts/build-fpk.sh --arch all
bash scripts/build-fpk.sh --arch x86 --version 2.0.0 --tdl-cache-dir /opt/tdl-cache --cache-dir /opt/proxy-cache --offline
bash scripts/build-fpk.sh --arch arm --sing-box-bin /opt/bin/sing-box
bash scripts/build-fpk.sh --arch all --without-sing-box
```

- `x86` 对应 Linux amd64，`arm` 对应 Linux arm64，默认 `all`、版本 `2.0.0`。脚本先做 Vue 类型检查和构建，再交叉编译静态服务，写入版本、Git 提交号和 UTC 构建时间。
- 第三方资产清单与公共下载/校验/安全解压逻辑位于 `scripts/third_party_assets.json` 与 `scripts/binary_assets.py`（强制 SHA-256 校验、防 tar slip 与符号链接遍历、校验 ELF 64 位目标架构头 `x86_64` / `aarch64`）。
- 默认缓存：`tdl` 位于 `dist/tdl-cache/v0.20.4/`，`sing-box` 位于 `dist/proxy-cache/sing-box/1.14.11/`。已有缓存文件也会强制重算 SHA-256；`--offline`（`-Offline`）模式下缺失缓存文件会直接报错且不联网。
- 新增构建参数：
  - `--sing-box-bin <路径>` / `-SingBoxBin <路径>`：使用本地 `sing-box` Linux ELF 二进制覆盖（需配合单一 `--arch`）。
  - `--without-sing-box` / `--lite` / `-WithoutSingBox` / `-Lite`：生成不含 `bin/sing-box` 的轻量包（输出文件带 `-lite` 后缀）。
  - `--cache-dir <目录>`（别名 `--proxy-cache-dir`）/ `-CacheDir <目录>`：指定 `sing-box` 发布归档缓存目录。
  - `--offline` / `-Offline`：禁用联网下载，仅使用本地缓存。
- 暂存目录为 `dist/stage-x86/` 与 `dist/stage-arm/`，每次重新生成。结果为 `dist/tg-fnos-dl-2.0.0-x86.fpk` 和 `dist/tg-fnos-dl-2.0.0-arm.fpk`（轻量包为 `-lite.fpk`）。构建日志包含精确字节数、组件摘要与 SHA-256。时间戳会使不同构建的摘要变化。
- 有 `fnpack` 时调用官方构建命令。未配置开发者证书时使用支持 `--nosign` 的版本进行本地调试。Windows 下未签名包会重写 Linux 执行权限。缺少 `fnpack` 时按同样的双层压缩结构生成未签名包，外层清单校验内层 `app.tgz`。
- **未签名包仅供本地测试。** 正式发布请在 Linux 上按[飞牛签名指南](https://developer.fnnas.com/docs/quick-started/app-signing/)配置证书后重新构建并实机复测。也可以在 Linux 上从已准备好执行权限的暂存目录运行 `fnpack build --directory dist/stage-x86` 或 `fnpack build --directory dist/stage-arm`。请勿修改签名后的包。

### 构建群晖 DSM 7 双架构安装包 (`.spk`)

与飞牛 `.fpk` 共用 `dist/tdl-cache/v0.20.4/` 与 `dist/proxy-cache/sing-box/1.14.11/` 缓存，并支持相同的 `--sing-box-bin`、`--without-sing-box` / `--lite`、`--cache-dir` / `--proxy-cache-dir` 与 `--offline` 参数，无需额外依赖即可生成 `dist/tg-syno-dl-2.0.0-x86_64.spk` 与 `dist/tg-syno-dl-2.0.0-arm64.spk`（轻量包带 `-lite.spk` 后缀），详见[群晖 DSM 7 安装与使用指南](docs/synology-dsm7-guide.md)：

```powershell
powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch all
powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch x86_64 -Lite
```

```bash
bash scripts/build-spk.sh --arch all
bash scripts/build-spk.sh --arch arm64 --cache-dir /opt/proxy-cache --offline
```

## 运维与恢复

首次启动会消费并删除权限为 `0600` 的 `init.json`。管理员密码以 bcrypt 哈希保存，代理凭据通过主密钥加密。已有管理员不会被安装向导覆盖。生产环境缺失初始化信息时不会开放网页初始化入口。

忘记密码时，以应用专用用户按实机验收示例设置路径，停服后在 Bash 中执行以下命令，随后重启。旧登录会话会失效。

```bash
read -rsp '新管理员密码 ' newpw
echo
printf '%s\n' "$newpw" | "$cli" reset-password --stdin
unset newpw
```

升级或卸载前先停服并安全备份整个私有目录，尤其是数据库、密钥和 Telegram 会话。卸载时按飞牛选项决定是否保留应用数据。应用卸载脚本不会主动删除共享目录内的视频、封面或 NFO。若启动失败，先检查端口、`logs/app.log`、目录挂载和执行权限。

## 第三方开源许可

安装包按架构附带以下未经修改的独立第三方可执行文件（不静态链接至主程序），完整许可声明、SHA-256 校验和与源码获取说明位于 [fpk/THIRD_PARTY_LICENSES/NOTICE.txt](fpk/THIRD_PARTY_LICENSES/NOTICE.txt)，安装后也可在 `target/THIRD_PARTY_LICENSES/` 查阅（构建时同时复制根目录 [LICENSE](LICENSE) 为 `tg-fnos-dl-LICENSE`）：

- **[iyear/tdl v0.20.4](https://github.com/iyear/tdl/releases/tag/v0.20.4)**：GNU AGPL v3，见[完整许可文本](fpk/THIRD_PARTY_LICENSES/tdl-LICENSE)和[对应版本源码](https://github.com/iyear/tdl/tree/v0.20.4)。
- **[SagerNet/sing-box v1.14.11](https://github.com/SagerNet/sing-box/releases/tag/v1.14.11)**（标准包附带 `bin/sing-box`）：GNU GPL v3 or later（附名称与关联使用限制声明），见[上游许可声明](fpk/THIRD_PARTY_LICENSES/sing-box-LICENSE)、[GNU GPL v3 完整条款](fpk/THIRD_PARTY_LICENSES/GPL-3.0.txt)和[对应版本源码](https://github.com/SagerNet/sing-box/tree/v1.14.11)。本应用不暗示与 SagerNet / sing-box 上游存在任何官方授权、合作或背书关系。

对外分发前须按实际分发方式履行许可义务，保留声明，确保接收者可获取完整对应源码及所需构建脚本。网络分发时在安装包下载处提供清晰、持续有效且不另收费的源码获取方式。若修改 tdl 并提供网络交互，还需核对第 13 条的远程用户源码提供要求。
