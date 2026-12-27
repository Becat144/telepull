<div align="center">

<img src="docs/images/hero-banner.svg" alt="TelePull · TG 视频下载器" width="100%" />

<br />

[![Version](https://img.shields.io/badge/release-v2.6.0-1D63ED?style=flat-square)](docs/releases.md)
[![CI](https://img.shields.io/github/actions/workflow/status/Becat144/telepull/ci.yml?branch=master&label=CI&style=flat-square)](https://github.com/Becat144/telepull/actions/workflows/ci.yml)
[![fnOS](https://img.shields.io/badge/fnOS-1.2.0%2B%20(.fpk)-0EA5E9?style=flat-square)](#下载与版本信息)
[![Synology](https://img.shields.io/badge/Synology-DSM%207%2B%20(.spk)-10B981?style=flat-square)](docs/synology-dsm7-guide.md)
[![Docker](https://img.shields.io/badge/Docker-ghcr.io%20amd64%2Farm64-2496ED?style=flat-square)](docs/docker-guide.md)
[![Windows](https://img.shields.io/badge/Windows-10%2F11%20Wails%20Desktop-0078D4?style=flat-square)](docs/desktop-guide.md)
[![macOS](https://img.shields.io/badge/macOS-Apple%20Silicon%20%7C%20Intel-000000?style=flat-square)](docs/desktop-guide.md)
[![Arch](https://img.shields.io/badge/arch-x86__64%20%7C%20ARM64-6366F1?style=flat-square)](#构建双架构安装包)
[![Stack](https://img.shields.io/badge/stack-Go%20%2B%20Vue%203%20%2B%20SQLite-334155?style=flat-square)](#本地开发与-mock-模式)
[![License](https://img.shields.io/badge/license-MIT-22C55E?style=flat-square)](LICENSE)

<p>
  <strong>全平台（飞牛 fnOS · 群晖 DSM 7 · Docker 双架构 · Windows / macOS 独立桌面端）的 Telegram 视频自动同步、<code>#标签</code> 智能分流、媒体库管理与影视归档工具</strong><br />
  使用自己的 Telegram 账号扫码授权，无需申请 <code>api_id</code> 或 <code>api_hash</code>。请仅下载有权访问和保存的内容。
</p>

<p>
  <a href="#界面预览与功能导览">🖼️ 界面预览</a> ·
  <a href="#核心特性">✨ 核心特性</a> ·
  <a href="#下载与版本信息">⬇️ 下载与校验</a> ·
  <a href="docs/releases.md">📝 更新日志</a> ·
  <a href="#3-分钟快速上手">🚀 快速上手</a> ·
  <a href="docs/docker-guide.md">🐳 Docker 部署指南</a> ·
  <a href="docs/desktop-guide.md">💻 Windows / macOS 桌面指南</a> ·
  <a href="docs/synology-dsm7-guide.md">📘 群晖 DSM 7 指南</a> ·
  <a href="docs/google-drive-guide.md">☁️ Google Drive 指南</a> ·
  <a href="#本地开发与-mock-模式">🛠️ 本地开发</a>
</p>

</div>

---

> [!TIP]
> - **Docker 用户**：现已发布 GHCR 官方双架构镜像（`linux/amd64` + `linux/arm64`），支持 Compose 一键部署，详见 👉 **[《Docker 通用部署指南》](docs/docker-guide.md)**。
> - **Windows / macOS 桌面用户**：支持 Wails 独立窗口与系统托盘常驻、免密打开管理台、原生文件夹授权，解压 / 拖拽安装即用 👉 **[《Windows / macOS 桌面版安装与使用指南》](docs/desktop-guide.md)**。
> - **群晖 Synology DSM 7 用户**：支持套件中心原生 `.spk` 安装包（`x86_64` / `arm64` 双架构，免 Docker），完整的安装向导、共享文件夹「系统内部帐号」授权与反向代理配置请直达 👉 **[《群晖 Synology DSM 7 安装与使用指南》](docs/synology-dsm7-guide.md)**。

---

## 界面预览与功能导览

> 下方截图来自 **新版工作台（Mock 演示模式）**。从 v2.5.1 及更早版本升级时，可对照下表快速找到对应入口。

| 想做什么 | 新版工作台 (v2.5.5+) | 旧版 (v2.5.1 及更早) |
| --- | --- | --- |
| 粘贴链接或导入清单 | 工作台 → 快速下载 / 批量导入 | 顶栏 → 链接下载 |
| 管理当前账号的任务 | 下载任务 → 进行中 / 已完成 | 下载与文件 → 进行中 / 已完成 |
| 查看所有账号的任务 | 下载任务 → 跨账号队列 | 统一队列 |
| 查找已入库视频 | 媒体库 | 下载与文件 → 媒体库 |
| 挑选频道中的视频 | 资源浏览 | 订阅与扫描 → 资源浏览 |
| 管理订阅、扫描历史或查看跳过原因 | 频道订阅 | 订阅与扫描 |
| 设置标签分流 | 分类规则 | 分类与路由 |
| 配置账号、代理或网盘 | 账号与连接 | 连接配置 |

新版按 **Ctrl+K**（macOS 用 **⌘K**）打开全局搜索，可查找页面、快捷操作、订阅频道和最近入库的视频。用 ↑ / ↓ 选择，Enter 打开，Esc 关闭。查找更早的视频请进入「媒体库」。手机端可点底部 **＋** 新建下载、添加订阅、批量导入或扫描历史消息。

### 1. 工作台与系统健康监控

工作台显示下载速度、传输中的任务、今日入库和剩余空间。可直接暂停、继续或重试任务。点击「通知与告警」查看下载失败、存储空间不足、Telegram 限流或实时连接中断的提示。展开「传输趋势与系统指标」可查看下载统计、频道排行和进程资源趋势。

<p align="center">
  <img src="docs/images/screenshots/dashboard.png" alt="TelePull 总览与监控仪表盘" width="96%" />
</p>

### 2. 下载队列与媒体库管理

<table>
  <tr>
    <td width="50%" valign="top">
      <p><strong>进行中队列（排序 · 分组 · 批处理）</strong><br />支持按订阅源 / 入队批次 / 日期 / 分类分组，提供安全暂停、定时恢复、封面预览与列表导出。</p>
      <img src="docs/images/screenshots/tasks.png" alt="下载队列页面" width="100%" />
    </td>
    <td width="50%" valign="top">
      <p><strong>媒体库（海报墙 · 网格 · 列表）</strong><br />统一浏览 Telegram 下载与外部导入视频，支持完整性检查、自动补档、九宫格预览与转码管理。</p>
      <img src="docs/images/screenshots/media-library.png" alt="媒体库页面" width="100%" />
    </td>
  </tr>
</table>

### 3. 订阅管理与联合资源浏览

<table>
  <tr>
    <td width="50%" valign="top">
      <p><strong>订阅源与批量订阅</strong><br />集中管理频道、群组与收藏夹监听状态，支持批量导入订阅与健康度巡检。</p>
      <img src="docs/images/screenshots/sources.png" alt="订阅源管理页面" width="100%" />
    </td>
    <td width="50%" valign="top">
      <p><strong>资源浏览（高清预览 · 联合搜索 · 下载计划）</strong><br />在不自动下载完整视频的前提下建立本地候选索引，支持高清缩略图渐进缓存、未下载视频在线流式预览、<code>#标签</code> 搜索与勾选入队。</p>
      <img src="docs/images/screenshots/catalog.png" alt="资源浏览页面" width="100%" />
    </td>
  </tr>
</table>

### 4. `#标签` 智能路由与存储管理

<table>
  <tr>
    <td width="50%" valign="top">
      <p><strong>分类与路由（全局规则 · 黑白名单）</strong><br />支持从已下载视频提取高频 <code>#标签</code> 一键建规则、多标签策略与存量文件整理预览。</p>
      <img src="docs/images/screenshots/routing.png" alt="分类与路由页面" width="100%" />
    </td>
    <td width="50%" valign="top">
      <p><strong>存储管理（多存储池 · 去重 · 回收站）</strong><br />统一查看 NAS 卷、云盘配额、重复文件去重、多存储池策略、自动清理与外部存量视频导入。</p>
      <img src="docs/images/screenshots/storage.png" alt="存储管理页面" width="100%" />
    </td>
  </tr>
</table>

### 5. 多账号管理与下载调度设置

<table>
  <tr>
    <td width="50%" valign="top">
      <p><strong>多账号管理与跨账号去重</strong><br />支持多个 Telegram 账号同时在线、独立会话与代理、DC 节点延迟建议及可选双通道加速。</p>
      <img src="docs/images/screenshots/connect-account.png" alt="Telegram 账号管理页面" width="100%" />
    </td>
    <td width="50%" valign="top">
      <p><strong>下载与归档（调度 · 限速 · 额度 · 转码）</strong><br />内置速度档位、归档布局、基础与广告过滤、分时段下载计划、带宽限速、每日额度与自动转码策略。</p>
      <img src="docs/images/screenshots/settings-download.png" alt="下载与归档设置页面" width="100%" />
    </td>
  </tr>
</table>

---

## 下载与版本信息

从 **[GitHub Releases](https://github.com/Becat144/telepull/releases)** 下载正式安装包和同版校验清单，或直接拉取 GHCR 容器镜像。**[更新日志与下载信息页](docs/releases.md)** 汇总了最新正式包及历史版本的 SHA-256 校验值。

| 平台 | 安装包 / 镜像命名格式 | 架构 | 适用系统 |
| :--- | :--- | :--- | :--- |
| **飞牛 fnOS** | `tg-fnos-dl-<version>-x86.fpk` | `x86_64` | fnOS `1.2.0+` |
| **飞牛 fnOS** | `tg-fnos-dl-<version>-arm.fpk` | `ARM64` (`aarch64`) | fnOS `1.2.0+` |
| **群晖 DSM 7** | `tg-syno-dl-<version>-x86_64.spk` | `x86_64` | DSM `7.0+` |
| **群晖 DSM 7** | `tg-syno-dl-<version>-arm64.spk` | `ARM64` (`aarch64`) | DSM `7.0+` |
| **Docker** | `ghcr.io/becat144/telepull:latest` / `:full` / `:<version>`（含 `sing-box`）<br/>`ghcr.io/becat144/telepull:lite` / `:<version>-lite`（不含 `sing-box`） | `linux/amd64` + `linux/arm64` | 任意 Docker / Compose / NAS Container Manager |
| **Windows 桌面版** | `TelePull-<version>-windows-amd64.zip` / `TelePull-<version>-windows-arm64.zip` | `x86_64` / `ARM64` | Windows 10 / 11（自动兼容 WebView2） |
| **macOS 桌面版** | `TelePull-<version>-macos-arm64.dmg` / `TelePull-<version>-macos-amd64.dmg` | Apple Silicon (`arm64`) / Intel (`x86_64`) | macOS `12.0+` |

> [!TIP]
> - 安装前请按[校验步骤](docs/releases.md#校验安装包)核对同版 `SHA256SUMS.txt`（GitHub Release 自动汇总全平台校验清单；本地运行 `scripts/build_desktop.py` 构建桌面版时输出 `dist/SHA256SUMS-desktop.txt`）。
> - 不含内置 `sing-box` 的轻量包：NAS 包以 `-lite.fpk` / `-lite.spk` 结尾，Docker 镜像使用 `:lite`（或 `:<version>-lite`），桌面包以 `-lite.zip` / `-lite.dmg` 结尾（详见 [桌面版指南](docs/desktop-guide.md)）。

---

## 核心特性

| 能力模块 | 说明 |
| :--- | :--- |
| 🖥️ **全平台原生 · 免 Docker 亦可桌面直装** | Vue 3 管理台内嵌于单一 Go 服务：NAS 原生提供飞牛 `.fpk` 与群晖 `.spk`（免 Docker）；同时提供 GHCR `linux/amd64` + `linux/arm64` Docker 镜像，以及基于 Wails v2 的 Windows / macOS 独立窗口桌面端（系统托盘常驻、原生文件夹授权） |
| 🐳 **Docker 双架构 & 💻 桌面独立窗口** | Docker 支持 `PUID`/`PGID`/`UMASK` 权限降级与内置健康探针；桌面端免密引导直达管理台，支持「最小化到系统托盘后台下载 vs 直接退出」切换、自定义密码隐私锁与「选择本地文件夹」沙箱授权 |
| 🔐 **免 API 凭证 · 多账号在线** | 直接扫码 / 手机号 / `tdata` 登录，无需申请 `api_id`；支持**多个 Telegram 账号同时在线**、统一任务队列汇总与**跨账号视频去重** |
| 🎬 **媒体库 & 资源浏览 (v2.5)** | 内置海报墙 / 网格 / 列表媒体库，支持完整性检查、九宫格预览、自动转码（Remux / H.264 / HEVC）、频道联合搜索与选择下载计划 |
| 🏷️ **`#标签` 智能分流 & 广告过滤** | 订阅级白名单/黑名单、`OR / AND / NOT` 规则组合、跨授权目录直投、同卷硬链接、广告过滤与规则模板、**收藏夹遥控无标签视频** |
| ⏱️ **调度限速 & 队列分组 (v2.5)** | 支持分时段下载计划（IANA 时区）、SOCKS5 限速桶、每日下载额度、智能并发调节、队列分组排序与已跳过视频回溯 |
| 🗄️ **多存储池 & 云端协议 (v2.5)** | 除本地 NAS 卷与 **Google Drive 边下边传** 外，新增多存储池、重复文件去重、自动清理与回收站、**WebDAV / S3 云存储适配** |
| 🌐 **内置 `sing-box` 代理核心** | 标准包内置 `sing-box v1.14.11`（无需 root/TUN），支持 VLESS / VMess / Trojan / SS / Hysteria2 / AnyTLS、订阅导入测速与**代理自愈排行** |
| 🤖 **Bot 指令 · 统计备份 · 健康监控 (v2.5)** | 支持 Telegram Bot 远程指令、配置备份恢复、按日/周/月下载统计与频道排行、系统进程与资源趋势监控、飞书/企微/Bark/Webhook 通知 |

---

## 工作原理

<div align="center">
  <img src="docs/images/workflow-overview.svg" alt="TelePull 全链路工作流程" width="100%" />
</div>

- **架构精简**：Vue 3 管理台通过 REST + WebSocket 与 Go 服务通信；SQLite 持久化配置、消息水位与下载索引，支持断点恢复与同名异内容防覆盖保护。
- **独立引擎子进程**：下载核心采用固定版本 `iyear/tdl v0.20.4`，控制与下载默认共用单会话（扫码 1 次即用），大文件高频场景可按需启用双会话并发加速；可选调用系统 FFmpeg 生成视频封面。
- **最小权限隔离**：NAS 套件以专用低权限用户运行，Docker 容器通过 `gosu` 按 `PUID`/`PGID` 降权运行，私有数据（数据库、主密钥、`tdl` 会话、日志与缓存）严格隔离在状态目录（`TRIM_PKGVAR` / `/data` / 桌面系统配置目录）；归档视频仅允许写入显式授权的目录（NAS 共享目录、Docker `TRIM_DATA_SHARE_PATHS` 白名单或桌面端原生系统对话框选定的沙箱目录）。

---

## 3 分钟快速上手

> [!NOTE]
> 首次部署建议先用少量测试视频走通「安装授权 → HTTPS 访问 → 单条下载」，确认无误后再开启大批量历史扫描。

### 1. 安装飞牛 fnOS 套件（`.fpk`）

1. **确认架构**：要求 fnOS `1.2.0+`，在 SSH 执行 `uname -m`：`x86_64` 选 `x86.fpk`，`aarch64` 选 `arm.fpk`；确保 `TCP 18880` 端口空闲。
2. **手动安装**：在飞牛「应用中心 → 手动安装」上传对应 `.fpk`（本地未签名包仅供测试，请核对构建日志中的 SHA-256）。
3. **初始化向导**：设置独立 Web 管理员强密码（UTF-8 最多 72 字节）；代理可留空或在管理台配置（带认证的代理建议安装后通过 HTTPS 配置）。
4. **授权媒体目录**：默认共享目录为 `tg-fnos-dl`。如需直投到已有影视目录，请在飞牛「系统设置 → 应用 → TG 视频下载器 → 文件夹权限」授予读写权限，重启应用后在管理台选择目标目录。
5. **健康检查**：在 NAS 上执行 `curl -fsS http://127.0.0.1:18880/api/health`，确认返回 `engine_mode: "tdl"` 且 `engine_ready: true`。

### 1B. 或者：Docker 一键启动 / Windows / macOS 桌面版双击即用

**🐳 Docker 一键启动（双架构镜像自动匹配）**

将仓库根目录的 [`docker-compose.yml`](docker-compose.yml) 放到服务器或 NAS 目录（如 `/opt/telepull`），执行：

```bash
mkdir -p data downloads && chmod 700 data
docker compose up -d
```

浏览器访问 `http://NAS-IP:18880/`，按页面引导设置初始管理员密码即可。完整环境变量、挂载白名单与代理说明见 **[🐳 Docker 部署指南](docs/docker-guide.md)**。

**💻 Windows / macOS 桌面版双击即用（免 Docker、免浏览器输网址）**

- **Windows 10/11**：下载并**完整解压** `TelePull-<version>-windows-amd64.zip`（或 `-arm64.zip`），双击 `TelePull.exe` 即可自动打开独立窗口并免密进入管理台，自动常驻系统托盘。
- **macOS 12+**：打开 `TelePull-<version>-macos-arm64.dmg`（Intel 选 `-amd64.dmg`）将 `TelePull.app` 拖入 `Applications` 启动；未公证构建首次若被 Gatekeeper 拦截，执行 `xattr -cr /Applications/TelePull.app` 或在「系统设置 → 隐私与安全性」点「仍要打开」。
- 下载到其他盘符/移动硬盘请在管理台点击「选择本地文件夹」通过系统对话框授权；详细目录说明、关闭窗口策略与密码锁见 **[💻 Windows / macOS 桌面指南](docs/desktop-guide.md)**。

### 2. 配置代理与扫码登录

1. 用管理员密码登录 Web 管理台（桌面版默认免密直接进入），进入 **「账号与连接 → 网络与代理」** 选择外部代理或内置 `sing-box` 代理（支持节点链接 / Base64 订阅 / Mihomo YAML），测速连通后保存。
2. 进入 **「账号与连接 → Telegram 账号」**，使用 Telegram 手机端「设置 → 设备 → 连接桌面设备」**扫码 1 次**即可同时开启监听、扫描与下载（亦支持手机号登录或导入未加密的 Desktop `tdata`）。
3. 登录后可在账号画像卡片按是否开通 **Telegram Premium** 一键应用并发档位：

| 推荐档位 | 适用账号 | 并发 × 线程 |
| :--- | :--- | :--- |
| **稳健档** | 普通账号推荐 | `2 并发 × 4 线程` |
| **均衡档** | 网络稳定 / 中等任务量 | `2 并发 × 8 线程` |
| **会员高速档** | Telegram Premium 推荐 | `4 并发 × 12 线程` |

### 3. 配置 HTTPS 访问（推荐）

> [!WARNING]
> **切勿将 `18880` 端口直接暴露到公网。** 请在防火墙限制直连，推荐通过飞牛桌面 Unix Socket 网关（`app.sock`）或 HTTPS 反向代理访问管理台。

<details>
<summary>📋 点击展开 Nginx HTTPS 反向代理配置示例与监听选项</summary>

将以下 `location` 放入已配置可信证书的 HTTPS `server` 块中，确保支持 WebSocket（`/ws` 应返回 `101`）：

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

- **仅允许本机回环访问**：若已配置飞牛网关或反向代理，可在 `$TRIM_PKGVAR/service.env` 设置 `LISTEN_ADDR=127.0.0.1`。
- **飞牛内嵌访问**：如需在飞牛桌面内嵌打开，可在「系统设置 → 安全与快捷指令 → 飞牛内嵌访问」逐行添加精确来源（如 `https://nas.example.com:5667`，不带路径）。
- **内置 TLS**：自行运行 `serve` 时可设置 `TLS_CERT_FILE` 与 `TLS_KEY_FILE`（`TLS_AUTO_SELF_SIGNED=true` 仅限临时测试）。

</details>

---

## 核心玩法

### 🏷️ `#标签` 智能分流与收藏夹遥控器

```mermaid
flowchart LR
    A["📱 订阅频道 / 群组"] --> C{"🏷️ 标签策略匹配<br/>白名单 / 黑名单<br/>OR · AND · NOT"}
    B["⭐ 收藏夹遥控器<br/>先发 #纪录片<br/>10 分钟内转发视频"] --> C
    C -- "命中规则" --> D["📂 跨共享目录直投<br/>+ 独立影视布局<br/>+ 高优置顶"]
    C -- "命中多规则" --> E["🔗 同存储卷硬链接<br/>零额外磁盘占用"]
    C -- "未命中 / 黑名单" --> F["⏭️ 自动跳过"]
```

- **白名单 & 黑名单**：订阅源可切换为「仅下载命中 `#标签` 规则的视频」，或排除 `#广告`、`#预告` 等标签。
- **标签嗅探 & 试跑预览**：编辑订阅时点击 **「嗅探频道 `#标签`」** 从最近消息高频标签云一键建规则，支持先预览真实落盘路径与存量文件整理清单。
- **收藏夹 `#标签` 遥控器**：手机转发他人视频无法改文案时，先在收藏夹发一条纯文本（如 `#纪录片`），接下来默认 10 分钟内连续转发的无标签视频会自动继承该标签归档（发 `#结束` 立即重置）。

### 👥 多账号在线、统一队列与存储保护

- **多 Telegram 账号**：在「账号与连接 → Telegram 账号 → 多账号管理」添加账号，每个账号独立维护会话、订阅、队列、索引、代理与默认子目录；可随时停用或切换，不中断后台下载。
- **统一队列 & 跨账号去重**：在「下载任务 → 跨账号队列」聚合筛选任务；开启「跨账号视频去重」后，按 Telegram DC 与文件标识自动避免多账号重复下载同一视频。
- **人性化队列控制**：分为「进行中」与「已完成」，支持封面预览、安全暂停（等当前文件下完再停）、定时恢复（1 小时 / 今晚 23:00）、大文件独立成批防波及、90 秒无进度看门狗重连，以及覆盖重下与分级删除。
- **存储管理 & 挂载保护**：「存储管理」统一展示 NAS、挂载卷与 Google Drive 配额；Linux 下载器自动校验目标目录挂载点与远端来源，发现挂载掉线或变更时自动暂停任务防止误写。

### 资源浏览与媒体库

- **先预览挑选再下载**。进入「资源浏览」，点击「同步频道索引」更新本地候选列表（不会自动下载完整视频）。卡片支持按需限流拉取并缓存 Telegram `"m"` 档高清缩略图（先平滑预览占位、后自动升级高清）；点击封面「预览」可直接在线流式播放未下载视频（支持进度条拖拽与过期引用自动刷新），按订阅源、文件名、文案或 `#标签` 勾选后点击「选入下载计划」提交。
- **查找已入库的视频**。在「媒体库」组合筛选订阅源、类型、标签、入库时间和文件大小。例如选择「近 7 天入库」和「至少 1 GiB」可找出最近入库的大文件。时间按入库时刻计算，与频道发帖时间无关。点击「清除筛选」恢复全部结果。
- **查看封面**。任务与媒体库优先使用本地封面，符合条件的本地视频可通过 FFmpeg 按需截帧并缓存；未完成或网盘直传的任务可显示已保存消息中的预览图。

### ⚡ 单链接「随手下」与通知联动

- **随手下**：在 **「工作台 → 快速下载」** 粘贴 `https://t.me/...` 链接，点击「解析下载」，核对视频或合集后点击「立即加入下载队列」。多条链接也可通过「批量导入」预览 TXT、CSV 或 JSON 清单后确认入队。
- **快捷指令 Webhook API**：在「系统设置 → 安全与快捷指令」生成仅限入队权限的令牌，供 iOS 快捷指令调用 `POST /api/quick-download/webhook`（携带 `Authorization: Bearer <令牌>`）一键推送到 NAS。
- **推送与媒体库刷新**：在「系统设置 → 通知与联动」配置 **Telegram Bot / 飞书 / 企业微信 / Bark / 通用 Webhook**（支持入库批次汇总与空间/掉线/限流告警），并可触发 Emby / Jellyfin / 自定义媒体库刷新。

### ☁️ Google Drive 边下载边上传

适用于使用内置 `tdl` 的 Linux 环境（**飞牛 fnOS、群晖 DSM 7 及 Linux Docker 容器**）。开启后，选中订阅的视频直接流式上传至 Google Drive，**不在本地媒体目录保留副本**（注：WebDAV / S3 云存储适配支持全部平台）。

> 完整图文步骤与常见问题请查看 **[Google Drive（谷歌网盘）添加与配置指南](docs/google-drive-guide.md)**。

1. 进入 **「账号与连接 → 网盘直传」**（`/connect/drive`），在 **「添加网盘账号」** 中选择 `Google Drive`。
2. **使用内置默认凭据（推荐）**：直接点击 **「一键获取登录码」**，无需配置回调地址，内网 HTTP 即可授权；若需使用自有凭据，则在 [Google Cloud 控制台](https://console.cloud.google.com/) 启用 Google Drive API，创建 **电视和受限输入设备** 类型 OAuth 客户端并填入 `Client ID` / `Client Secret`。
3. 打开授权链接并输入授权码，同意 `https://www.googleapis.com/auth/drive.file` 权限（页面每 3 秒自动刷新连接状态）。
4. 连接成功后，在 **「已连接网盘账号与订阅分配」** 中勾选需要直传的订阅并点击 **「保存订阅分配」**（默认 256 MB 硬盘滚动缓存，可选 16–256 MB `/dev/shm` 内存缓存）。

<details>
<summary>⚙️ 点击展开 Google Drive 缓存机制、空间控制与断点恢复说明</summary>

- **硬盘滚动缓存（默认）**：使用 `TRIM_PKGVAR/tmp/drive-cache`，默认 256 MB（可设 16–4096 MB），启动前保留「磁盘安全预留空间」。
- **内存缓存**：使用 `/dev/shm` tmpfs，默认 16 MB（可设 16–256 MB），启动时另留 8 MB 余量。
- **流控与释放**：单视频单线程顺序下载、按 4 MB 分块上传；未释放数据达上限 75% 暂停下载，降至 25% 恢复，云端确认后即时打孔释放。
- **命名与校验**：云端命名为 `订阅编号_消息编号_原文件名`，采用 [Google Drive 可恢复上传](https://developers.google.com/workspace/drive/api/guides/manage-uploads)，末块回执丢失时校验文件大小与 SHA-256；直传不执行本地分流、硬链接、FFmpeg 或 NFO 生成。

</details>

### 🎬 飞牛影视 / Emby / Jellyfin 媒体库布局

建议按布局分别建库（媒体库根目录选频道目录的上一级），在影视端开启「优先使用本地 NFO 与图片」并关闭覆盖标题/封面的在线刮削：

| 归档布局 | 默认路径示例 | 推荐建库类型与本地元数据 |
| :--- | :--- | :--- |
| **频道剧集** `tvshow` | `旅行/Season 2026/旅行 S2026E0001 - 海边.mp4` | 电视剧库；读取 `tvshow.nfo`、`poster.jpg`、分集 NFO 与 `-thumb.jpg` |
| **独立影片** `movie` | `旅行/2026-01-02_海边_42/2026-01-02_海边_42.mp4` | 电影库；每片独立目录，读取同名 NFO、`poster.jpg` 与 `fanart.jpg` |
| **平铺视频** `flat` | `旅行/海边_42.mp4` | 本地视频库 / 文件夹浏览；读取同名 NFO 与 `-poster.jpg`，适合短视频 |

> 文件名模板支持变量：`{channel}`、`{category}`、`{tag}`、`{filename}`、`{year}`、`{month}`、`{date}`、`{title}`、`{msg_id}`、`{part}`、`{ext}`。命中的规则与 `#标签` 会自动写入 `.nfo` 的 `<genre>` 与 `<tag>`。

---

## 本地开发与 Mock 模式

环境要求：**Go 1.22+**、**Node.js 20+** 与 **npm**。

```bash
# 1. 安装前端依赖、校验并构建嵌入资源
npm --prefix web ci
npm --prefix web run typecheck
npm --prefix web run build

# 2. 运行后端测试与静态检查
go test -v -count=1 ./...
go vet ./...
```

使用 **Mock 模式** 无需连接真实 Telegram 即可完整调试前后端（内置演示频道、群组与收藏夹）：

```bash
# Linux / macOS
mkdir -p .localdata/mock-share
export APP_ENV=development ENGINE_MODE=mock
export TRIM_PKGVAR="$PWD/.localdata/mock-var"
export TRIM_DATA_SHARE_PATHS="$PWD/.localdata/mock-share"
go run ./cmd/server serve
```

```powershell
# Windows PowerShell
New-Item -ItemType Directory -Force .localdata/mock-share | Out-Null
$env:APP_ENV = 'development'
$env:ENGINE_MODE = 'mock'
$env:TRIM_PKGVAR = Join-Path $PWD '.localdata/mock-var'
$env:TRIM_DATA_SHARE_PATHS = Join-Path $PWD '.localdata/mock-share'
go run ./cmd/server serve
```

浏览器访问 `http://127.0.0.1:18880/` 即可初始化开发密码；另开终端运行 `npm --prefix web run dev` 可享 Vite 热更新（`/api` 与 `/ws` 自动代理到 `18880`）。验证真实截帧可设置 `MOCK_VIDEO_PATH` 与 `MOCK_VIDEO_DURATION_SEC`。

---

## 构建双架构安装包

环境要求：Python 3.9+、curl、Go、Node.js 与 npm（构建 `.fpk` 建议将官方 [fnpack](https://developer.fnnas.com/docs/cli/fnpack/) 加入 PATH）。

### Docker 与 Windows / macOS 桌面版构建

```bash
# Docker Buildx 双架构镜像（full 标准版内置 sing-box / lite 轻量版）
docker buildx build --platform linux/amd64,linux/arm64 --target full -t ghcr.io/becat144/telepull:latest .
docker buildx build --platform linux/amd64,linux/arm64 --target lite -t ghcr.io/becat144/telepull:lite .
# 本地单机测试可省略 --platform 或仅指定当前架构并加 --load 导入本地 Docker

# Windows / macOS Wails 桌面版一键打包（需在目标桌面 OS 上构建，另需安装 wails v2.12.0 CLI）
python scripts/build_desktop.py --platform auto --variant all
```

- 桌面脚本自动完成前端构建、`wails build`、下载并强校验目标平台 `tdl` 与 `sing-box`（PE / Mach-O 架构头 + SHA-256），在 `dist/` 生成便携 `.zip`（Windows）、`.dmg`（macOS）及 `SHA256SUMS-desktop.txt`；支持 `--nsis`、`--offline`、`--version` 等参数，详见 [桌面版指南第 7 节](docs/desktop-guide.md#7-从源码构建桌面版)。

```powershell
# 飞牛 fnOS (.fpk) — Windows PowerShell
powershell -ExecutionPolicy Bypass -File scripts/build-fpk.ps1 -Arch all
powershell -ExecutionPolicy Bypass -File scripts/build-fpk.ps1 -Arch x86 -Lite

# 群晖 DSM 7 (.spk) — Windows PowerShell
powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch all
powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch x86_64 -Lite
```

```bash
# 飞牛 fnOS (.fpk) — Linux / macOS
bash scripts/build-fpk.sh --arch all
bash scripts/build-fpk.sh --arch all --without-sing-box

# 群晖 DSM 7 (.spk) — Linux / macOS
bash scripts/build-spk.sh --arch all
bash scripts/build-spk.sh --arch arm64 --cache-dir /opt/proxy-cache --offline
```

<details>
<summary>📦 点击展开构建参数、离线缓存与签名说明</summary>

- **输出产物**（脚本默认版本为 `2.0.0`，可用 `-Version` 或 `--version` 指定版本号）
  - 飞牛：`dist/tg-fnos-dl-2.0.0-x86.fpk`、`dist/tg-fnos-dl-2.0.0-arm.fpk`（轻量包带 `-lite.fpk`）
  - 群晖：`dist/tg-syno-dl-2.0.0-x86_64.spk`、`dist/tg-syno-dl-2.0.0-arm64.spk`（轻量包带 `-lite.spk`）
- **第三方资产缓存与安全校验**：清单位于 `scripts/third_party_assets.json`，默认缓存路径为 `dist/tdl-cache/v0.20.4/` 与 `dist/proxy-cache/sing-box/1.14.11/`，每次构建强制重算 SHA-256 并校验 ELF 64 位架构头。
- **常用参数**：
  - `--without-sing-box` / `--lite`（`-Lite`）：生成不含内置 `sing-box` 的轻量包（仍可通过环境变量 `SING_BOX_BIN` 外挂）。
  - `--sing-box-bin <路径>`（`-SingBoxBin`）：覆盖使用本地 Linux ELF `sing-box` 二进制（需配合单一 `--arch`）。
  - `--cache-dir <目录>`（`-CacheDir`）与 `--offline`（`-Offline`）：离线使用本地缓存构建。
- **签名提示**：未签名包仅供本地测试；正式发布请按[飞牛签名指南](https://developer.fnnas.com/docs/quick-started/app-signing/)在 Linux 上配置证书重新构建。

</details>

<details>
<summary>🧪 点击展开 Phase 0 实机验收命令（进阶 / 发版自检）</summary>

在目标 NAS 上以应用专用用户运行 `verify-tdl`，输出 18 项基础环境探测报告至私有目录（替换 `TRIM_DATA_SHARE_PATHS` 为实际授权路径）：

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

在线样本验收需先停服避免争用会话锁，通过隐藏输入传递代理避免凭据留存历史：

```bash
read -rsp '验收代理地址，直连请留空 ' VERIFY_TDL_PROXY
echo
export VERIFY_TDL_PROXY
"$cli" verify-tdl --peer channel:123 --download channel:123/42 \
  --target "${TRIM_DATA_SHARE_PATHS%%:*}" \
  --format json > "$TRIM_PKGVAR/phase0-live.json"
result=$?
unset VERIFY_TDL_PROXY
echo "验收退出码 $result"
```

> 完整验收标准参阅 [设计文档第 10 章](docs/superpowers/specs/2026-12-12-fnos-telegram-video-downloader-design.md)。`NO-GO` / `failed` 表示探测失败，`--strict` 在仍有人工核验项时返回非零。

</details>

---

## 运维与密码重置

- **数据备份**：升级或卸载前请先停服并备份整个私有目录 `TRIM_PKGVAR`（含 `db/app.db`、`secret.key`、`tdl_home/` 及多账号 `accounts/` 目录）。卸载不会删除共享目录中的已归档视频。
- **故障排查**：优先检查 `18880` 端口占用、`$TRIM_PKGVAR/logs/app.log`、共享目录挂载状态与执行权限。

<details>
<summary>🔑 忘记 Web 管理员密码？点击展开命令行重置步骤</summary>

停服后以应用专用用户设置 `TRIM_APPDEST` 与 `TRIM_PKGVAR`，执行以下命令并重启服务（旧登录会话会立即失效）：

```bash
read -rsp '新管理员密码 ' newpw
echo
printf '%s\n' "$newpw" | "$TRIM_APPDEST/bin/tg-fnos-dl" reset-password --stdin
unset newpw
```

</details>

---

## 文档导航与社区规范

| 文档 | 说明 |
| :--- | :--- |
| 📝 **[版本更新日志与下载校验](docs/releases.md)** | 各版本新特性、全平台发行产物矩阵与 SHA-256 校验方法 |
| 🐳 **[Docker 通用部署指南](docs/docker-guide.md)** | GHCR 双架构镜像、`docker-compose.yml`、`PUID`/`PGID` 权限与代理配置 |
| 💻 **[Windows / macOS 桌面版指南](docs/desktop-guide.md)** | Wails 独立窗口、系统托盘、Powerbox 目录授权、密码锁与桌面端打包 |
| 📘 **[群晖 Synology DSM 7 安装指南](docs/synology-dsm7-guide.md)** | 原生 `.spk` 安装、`sc-tg-syno-dl` 共享文件夹授权与反向代理 WebSocket 配置 |
| ☁️ **[Google Drive 添加与配置指南](docs/google-drive-guide.md)** | OAuth 设备码一键登录、订阅直传分配与滚动缓存配置 |
| 🤝 **[贡献与开发指南 (CONTRIBUTING.md)](CONTRIBUTING.md)** | 本地开发环境、跨平台模拟调试、测试门禁与提交规范 |
| 🛡️ **[安全策略 (SECURITY.md)](SECURITY.md)** | 安全隔离边界、部署安全建议与私有漏洞上报流程 |

---

## 第三方开源许可

本项目主体采用 **[MIT License](LICENSE)** 开源。安装包按架构附带以下未经修改的独立第三方可执行文件（完整声明与 SHA-256 见 [fpk/THIRD_PARTY_LICENSES/NOTICE.txt](fpk/THIRD_PARTY_LICENSES/NOTICE.txt)）：

- **[iyear/tdl v0.20.4](https://github.com/iyear/tdl/releases/tag/v0.20.4)** — GNU AGPL v3（[许可文本](fpk/THIRD_PARTY_LICENSES/tdl-LICENSE) · [对应源码](https://github.com/iyear/tdl/tree/v0.20.4)）
- **[SagerNet/sing-box v1.14.11](https://github.com/SagerNet/sing-box/releases/tag/v1.14.11)**（标准包附带）— GNU GPL v3 or later（[上游声明](fpk/THIRD_PARTY_LICENSES/sing-box-LICENSE) · [GPL-3.0](fpk/THIRD_PARTY_LICENSES/GPL-3.0.txt) · [对应源码](https://github.com/SagerNet/sing-box/tree/v1.14.11)）

> 对外分发二进制包时请保留上述许可声明并确保接收者可获取对应源码。本应用与 SagerNet / sing-box 上游无官方关联或背书关系。
