# 版本更新日志与下载信息（Releases）

> 从 **[GitHub Releases](https://github.com/Becat144/telepull/releases)** 下载正式版。当前最新正式版为 **[v2.5.10](https://github.com/Becat144/telepull/releases/tag/v2.5.10)**，同时提供飞牛 `.fpk` 和群晖 `.spk` 双平台安装包。

## 校验安装包

下载对应平台和架构的安装包及同一 Release 的 `SHA256SUMS.txt`。在下载目录中执行以下命令之一，将结果与清单中**同名文件**的 SHA-256 逐位核对。请将示例文件名换成实际下载的文件名。若不一致，请停止安装并重新下载。

```bash
# Linux
sha256sum tg-fnos-dl-2.5.10-x86.fpk
# macOS
shasum -a 256 tg-fnos-dl-2.5.10-x86.fpk
```

```powershell
# Windows PowerShell
Get-FileHash -Algorithm SHA256 .\tg-fnos-dl-2.5.10-x86.fpk
```

## v2.5.10（GitHub 最新正式版）

发布日期：`2026-12-27`

### 核心新增与体验优化

- **资源浏览高清缩略图按需拉取与缓存**：只读复用 `tdl` 会话，通过内置 MTProto 客户端（自动走当前代理与多 DC 连接池、带 `FLOOD_WAIT` 退避与有界队列限流）异步拉取 Telegram `"m"` 档高清缩略图并落盘缓存；前端先以平滑高斯模糊图占位，补图完成后自动无感切换为高清封面。
- **未下载视频在线流式预览**：点击「资源浏览」卡片封面即可打开视频预览弹窗；未下载视频基于 `upload.getFile`（512 KiB 分片缓存 + HTTP `Range` 请求）按需取流播放与拖拽进度条，无需完整下载视频；支持 `FILE_REFERENCE` 过期时自动重读单条消息刷新引用，并在取流失败时提供明确的诊断提示。
- **顶栏、侧栏与 Toast 交互修复**：右上角顶栏外置深色 / 浅色主题一键切换按钮，精简头像菜单中的重复入口；恢复左下角侧栏底部当前版本号展示；修复浅色主题下底部胶囊 Toast 提示文字对比度不足的问题。

### 安装包与校验信息

| 文件名 | 平台 / 架构 | 大小 | SHA-256 |
| :--- | :--- | :--- | :--- |
| `tg-fnos-dl-2.5.10-x86.fpk` | 飞牛 fnOS · `x86_64` | 46.1 MB (48,289,506 B) | `444c7d10521f38cbfd6da51d0b0793b5e54ec071c54118cd260ed11af0380638` |
| `tg-fnos-dl-2.5.10-arm.fpk` | 飞牛 fnOS · `ARM64` | 42.0 MB (44,068,400 B) | `1e91bff7e94eca3414bf2791ed6338eea52fdffd85da3ff10ee6212262953a2c` |
| `tg-syno-dl-2.5.10-x86_64.spk` | 群晖 DSM 7 · `x86_64` | 46.3 MB (48,527,360 B) | `a199d321cd0eb1f70c7b69e7447c549faf80b1f3e0476d9ee1388d765ab371aa` |
| `tg-syno-dl-2.5.10-arm64.spk` | 群晖 DSM 7 · `ARM64` | 42.2 MB (44,288,000 B) | `750c4c2f1bba956c34b010750edd3edbdc4ede60d4a024703cf577141ca53449` |

> 完整校验文件 `SHA256SUMS.txt` 随 [v2.5.10 Release](https://github.com/Becat144/telepull/releases/tag/v2.5.10) 一并提供。

---

## v2.5.6

发布日期：`2026-12-26`

相较于 v2.5.1，新版工作台（v2.5.5 ~ v2.5.6）有以下更新（旧版用户可查阅 [导航对照表](../README.md#界面预览与功能导览)）：

- **存储管理与配额区分**：区分 NAS 本地卷和挂载存储，单独列出云盘账号配额；挂载点未提供总容量时显示「容量未知」，避免误判为磁盘已满。
- **工作台与全局搜索**：集中提供链接解析、批量导入、添加订阅、历史扫描和任务控制；按 `Ctrl+K` 或 `⌘K` 可全局搜索功能、频道和最近入库的视频。
- **下载任务与独立导航**：整合进行中、已完成、跨账号队列和归档查缺；「媒体库」与「资源浏览」可从侧栏直接进入，原有 `/tasks/library`、`/sources/catalog` 和 `/all-tasks` 路径保持兼容。
- **媒体库筛选与分页修复**：支持按近 1、7、30 或 90 天入库与文件大小（`< 100 MiB`、`100 MiB ~ 1 GiB`、`≥ 1 GiB`）筛选，并修复偏移量翻页查询问题。
- **多级封面预览**：优先复用已归档视频封面，本地任务缺少海报时按需 FFmpeg 截帧并缓存，无法取得本地图像时回退使用已保存的 Telegram 消息缩略图。

### 安装包与校验信息

| 文件名 | 平台 / 架构 | 大小 | SHA-256 |
| :--- | :--- | :--- | :--- |
| `tg-fnos-dl-2.5.6-x86.fpk` | 飞牛 fnOS · `x86_64` | 44.6 MB (46,772,415 B) | `2ff85ce737847706f070cf61dff5730ddd82e0d554e296f02cef511b6fd1f47f` |
| `tg-fnos-dl-2.5.6-arm.fpk` | 飞牛 fnOS · `ARM64` | 40.7 MB (42,651,340 B) | `206de2d6b556b358ae34656fad34ceb52bdfb913943449be88db83a8346e67a0` |
| `tg-syno-dl-2.5.6-x86_64.spk` | 群晖 DSM 7 · `x86_64` | 44.8 MB (46,991,360 B) | `9f82528d07270fc18f02f4ca5d0c82f85689d1a433c7114c830d168b43208fbf` |
| `tg-syno-dl-2.5.6-arm64.spk` | 群晖 DSM 7 · `ARM64` | 40.9 MB (42,864,640 B) | `e73713e88964c173641ef7a8c224fcc23673c16fa7b7e1ec6dc920e7f6ffa12f` |

> 完整校验文件 `SHA256SUMS.txt` 随 [v2.5.6 Release](https://github.com/Becat144/telepull/releases/tag/v2.5.6) 一并提供。

---

## v2.5.5（飞牛本地构建记录）

| 飞牛安装包 | 架构 | 字节数 | SHA-256 |
| --- | --- | ---: | --- |
| `tg-fnos-dl-2.5.5-x86.fpk` | `x86_64` | 46,771,532 | `2f3c131b2922e740366d06a0912ab67ff6fc2b85a4286543d4e98c9d1adfee52` |
| `tg-fnos-dl-2.5.5-arm.fpk` | `ARM64` | 42,650,235 | `6d4667f9bee3abe93e25933deb97f32256bbd8c19a59281bf325740ac8532f66` |

---

## v2.5.1

发布日期：`2026-12-26`

### 问题修复

- **单链接随手下支持多用户名 / 别名 / 收藏用户名频道**：当 Telegram 频道同时绑定多个用户名或 Fragment 收藏用户名，导致 `tdl chat ls -o json` 返回的单个 `username` 字段不包含链接中的用户名（或为空）时，不再直接报错「未在已加入的对话中找到 @...」，而是直接通过 `tdl chat export -c <username>` 向 Telegram 解析真实频道 ID，再自动匹配回本地已缓存的频道记录（保留频道标题、去重 `peer_key` 与已有订阅路由规则）。
- **引擎导出校验兼容性**：`internal/engine/tdl/messages.go` 仅在 `PeerKey` 为空、显式指定 `ChatArg` 与消息 ID 区间时允许按用户名解析对话；其他导出调用路径的严格校验保持不变。
- **单元测试**：新增 `TestQuickLinkAliasUsernameResolution` 回归测试，覆盖别名用户名解析与不可访问用户名失败分支。

### 安装包与校验信息

| 文件名 | 平台 / 架构 | 大小 | SHA-256 |
| :--- | :--- | :--- | :--- |
| `tg-fnos-dl-2.5.1-x86.fpk` | 飞牛 fnOS · `x86_64` | 44.3 MB (46,423,606 B) | `db3cd4e0ae5ad1b7d7c034f00f3b4d4076163a60fbda18d3903e194d7b500264` |
| `tg-fnos-dl-2.5.1-arm.fpk` | 飞牛 fnOS · `ARM64` | 40.3 MB (42,301,467 B) | `d7434e2d560ba0934c64c0ea90dd5537a0afb255b844c9136c719c278059ec9c` |
| `tg-syno-dl-2.5.1-x86_64.spk` | 群晖 DSM 7 · `x86_64` | 44.5 MB (46,643,200 B) | `5ec605e386c02251066bdffd8163efcb8b7df082b7e2dbda524ed889efbbba63` |
| `tg-syno-dl-2.5.1-arm64.spk` | 群晖 DSM 7 · `ARM64` | 40.5 MB (42,506,240 B) | `d7c9a57d836faeb6a0e552b338c41c5af500cb00e90339d6398b0c42376fa151` |

> 完整校验文件 `SHA256SUMS.txt` 随 [v2.5.1 Release](https://github.com/Becat144/telepull/releases/tag/v2.5.1) 一并提供。

---

## v2.5.0

发布日期：`2026-12-26`  
关联提交：[`c03d48c`](https://github.com/Becat144/telepull/commit/c03d48c88b4521de9e74486dcda817f08af5b7a0)

### 核心新增功能

- **媒体库与资产详情**：新增媒体库页面（海报墙 / 紧凑网格 / 列表视图）、资产详情抽屉、视频九宫格预览、完整性检查与自动补档、外部存量视频导入与自动转码策略（Remux / H.264 / HEVC）。
- **资源浏览与已跳过回溯**：支持在不自动下载的情况下为已订阅频道建立本地候选索引，提供联合搜索（文件名 / 文案 / `#标签` / 精确短语）、勾选创建下载计划，以及「已跳过」视频列表回溯。
- **队列调度与带宽限速**：新增限速桶与 SOCKS5 限速代理（`internal/bwlimit`）、分时段下载计划（支持 IANA 时区）、每日下载额度、智能并发调节、队列分组（按订阅源 / 入队批次 / 日期 / 分类）与排序增强。
- **存储池、去重与回收站**：新增多存储池管理、重复文件去重面板、自动清理与回收站机制，并支持 **WebDAV / S3** 云存储协议适配（`internal/cloudproto`）。
- **广告过滤与规则模板**：新增广告过滤与扩展筛选器（`adfilter` / `filters_ext`）、规则模板面板，以及批量订阅导入抽屉。
- **运维监控与备份**：新增 Telegram Bot 远程指令面板、配置备份与恢复、按日 / 周 / 月下载统计与频道入库排行、系统健康监控（`main` / `tdl` / 代理内核 / `FFmpeg` 与资源趋势）及代理故障自愈排行。

### 安装包与校验信息

| 文件名 | 平台 / 架构 | 大小 | SHA-256 |
| :--- | :--- | :--- | :--- |
| `tg-fnos-dl-2.5.0-x86.fpk` | 飞牛 fnOS · `x86_64` | 44.3 MB (46,423,413 B) | `2af4ece4e622d81bff1af9e70c2f11930fa8a18c2bd50bbdead0eaf5184e19db` |
| `tg-fnos-dl-2.5.0-arm.fpk` | 飞牛 fnOS · `ARM64` | 40.3 MB (42,299,844 B) | `cf36508dd97975f70774c9d9ab54e4e09fce3528aa3ea5e948002cbd34e8aa91` |
| `tg-syno-dl-2.5.0-x86_64.spk` | 群晖 DSM 7 · `x86_64` | 44.5 MB (46,643,200 B) | `790966df845a4e5445dce1e1ccdca23dc169861c9370b8c79a000e90c7c8e4e2` |
| `tg-syno-dl-2.5.0-arm64.spk` | 群晖 DSM 7 · `ARM64` | 40.5 MB (42,506,240 B) | `9f468314c5dbbb6e6586e6b1cf8c40a4cb1732db04c907705e03ef8966f1976a` |

> 完整校验文件 `SHA256SUMS.txt` 随 [v2.5.0 Release](https://github.com/Becat144/telepull/releases/tag/v2.5.0) 一并提供。

---

## v2.0.18（稳定版）

关联标签：[`v2.0.18`](https://github.com/Becat144/telepull/releases/tag/v2.0.18)

### 主要变更

- 修复深色模式开关颜色显示问题，并支持在统一队列切换 NAS / 网盘下载目标。
- 支持多 Telegram 账号同时在线、跨账号视频去重与统一队列管理。
- 支持 Google Drive 边下载边上传（硬盘滚动缓存 / `/dev/shm` 内存缓存）。
- 完善飞牛 `.fpk` 与群晖 DSM 7 `.spk` 双架构打包与内置 `sing-box` 代理管理。

### 安装包与校验信息

| 文件名 | 平台 / 架构 | SHA-256 |
| :--- | :--- | :--- |
| `tg-fnos-dl-2.0.18-x86.fpk` | 飞牛 fnOS · `x86_64` | `73de1c6a0b955098b50bf754c60ab639f347b764cf908ec69f3e819a4dd589cb` |
| `tg-fnos-dl-2.0.18-arm.fpk` | 飞牛 fnOS · `ARM64` | `93ac3397a8e2ba38a4457ccef7fc2a9b7a4bcaa103a402788456616cd19d8808` |
| `tg-syno-dl-2.0.18-x86_64.spk` | 群晖 DSM 7 · `x86_64` | `3f967f9ea5088a0a4e30f926fafaf86dca256d7f7565018ffa7493ead0da090b` |
| `tg-syno-dl-2.0.18-arm64.spk` | 群晖 DSM 7 · `ARM64` | `f7e91ae7d9423786110a17fb9f79e8e9d52e5c5d7810b71ec86f39b3e9db73d0` |

---

## 升级提示

1. 升级前建议先停止服务并备份私有数据目录 `TRIM_PKGVAR`（含数据库 `db/app.db`、`secret.key` 与会话目录）。
2. 卸载或覆盖安装套件不会删除已归档到共享文件夹中的视频文件。
3. 如在升级后遇到静态页面缓存问题，请强刷浏览器（`Ctrl+F5` / `Cmd+Shift+R`）。
