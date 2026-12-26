# 群晖 Synology DSM 7 安装与使用指南 · tg-syno-dl

本文档适用于在 **群晖 Synology DSM 7.0 / 7.1 / 7.2 及以上系统** 上通过 **套件中心原生安装包（`.spk`）** 部署和使用「TG 视频下载器」。

> **核心特性**
> - **免 Docker、零运行时依赖**：Go 后端与 Vue 3 管理台编译为单一静态程序，内置 `iyear/tdl v0.20.4`；标准包另附带独立代理核心 `SagerNet/sing-box v1.14.11`（仅在本地回环提供 SOCKS5，无需 root / TUN 权限），低配 ARM 群晖（如 J 系列 / Value 系列）与 x86 Plus 系列均可原生流畅运行。
> - **免申请 `api_id` / `api_hash`**：直接使用个人 Telegram 手机端扫码授权。
> - **符合 DSM 7 非 `root` 安全规范**：套件全程以群晖专属低权限系统内部账号 `sc-tg-syno-dl` 运行，仅能访问你明确授权的共享文件夹。
> - **智能分流与媒体库刮削**：支持订阅级 `#标签` 白名单过滤、跨共享目录投递、收藏夹 `#标签` 遥控器、单链接随手下，自动输出本地 `.nfo` 与封面海报，无缝对接 Jellyfin / Emby / Plex / Kodi / Video Station。

---

## 目录

1. [第一步：确认群晖架构并选择安装包](#1-第一步确认群晖架构并选择安装包)
2. [第二步：在套件中心手动安装 `.spk`](#2-第二步在套件中心手动安装-spk)
3. [第三步：授权已有影视共享文件夹（如 `video`）](#3-第三步授权已有影视共享文件夹如-video)
4. [第四步：配置群晖内置 HTTPS 反向代理（必看：开启 WebSocket）](#4-第四步配置群晖内置-https-反向代理必看开启-websocket)
5. [第五步：登录管理台、配置代理与扫码绑定 Telegram](#5-第五步登录管理台配置代理与扫码绑定-telegram)
6. [第六步：核心下载玩法（订阅 `#标签` 分流、遥控器、随手下）](#6-第六步核心下载玩法订阅-标签-分流遥控器随手下)
7. [第七步：FFmpeg 封面截帧与影视媒体库联动](#7-第七步ffmpeg-封面截帧与影视媒体库联动)
8. [日常运维、密码重置与常见问题排查](#8-日常运维密码重置与常见问题排查)
9. [自行从源码构建 `.spk` 安装包](#9-自行从源码构建-spk-安装包)

---

## 1. 第一步：确认群晖架构并选择安装包

请从 [v2.5.1 正式版](https://github.com/Becat144/telepull/releases/tag/v2.5.1) 下载对应架构的 `.spk`，并[核对 SHA-256](releases.md#校验安装包)。要求 **DSM 7.0-40000 及以上**。v2.5.5、v2.5.6 的本地 `.fpk` 仅适用于飞牛 fnOS。

以下步骤使用 v2.5.1 的菜单名称。自行构建新版管理台时，请参照 [README 导航对照表](../README.md#界面预览与功能导览)。

| 安装包文件名 | 适用 CPU 架构 | 常见群晖代表机型 |
| --- | --- | --- |
| `tg-syno-dl-2.5.1-x86_64.spk` | Intel / AMD 64 位 (`x86_64`) | **Plus / xs+ / SA 系列及主流 x86 设备**：DS220+、DS224+、DS420+、DS423+、DS720+、DS723+、DS918+、DS920+、DS923+、DS1520+、DS1522+、DS1621+、DS1821+、SA6400 等 |
| `tg-syno-dl-2.5.1-arm64.spk` | ARMv8 64 位 (`aarch64`) | **Value / J 系列 64 位 ARM 机型**：DS120j、DS124、DS218、DS218play、DS220j、DS223、DS223j、DS418、DS420j、DS423 等 |

- 如不确定机型架构，可在群晖开启 SSH 后执行 `uname -m`：输出 `x86_64` 选 `x86_64.spk`，输出 `aarch64` 选 `arm64.spk`。
- 暂不支持 32 位老旧机型（`armv7l` / `i686`）或 DSM 6.2 系统。

---

## 2. 第二步：在套件中心手动安装 `.spk`

1. 使用管理员账号登录群晖 DSM 桌面，打开 **「套件中心」**。
2. 点击右上角的 **「手动安装」** 按钮，浏览并选择与你机型匹配的 `.spk` 文件。
3. 当弹出 *「此套件不包含数字签名」* 提示时，点击 **「同意 / 继续」**（本地自构建第三方套件的正常提示）。
4. 阅读许可声明后进入 **「初始化 TG 视频下载器」安装向导**，按提示填写：
   - **初始管理员密码（必填）**：用于登录下载器独立 Web 管理台（1~72 字节强密码）。该密码仅在首次启动时单向哈希写入数据库，明文初始化文件会在启动瞬间自动销毁。
   - **默认共享文件夹（必填，默认 `tg-downloads`）**：若群晖上尚不存在该共享文件夹，DSM 7 会在安装时自动创建它，并自动为套件系统账号 `sc-tg-syno-dl` 赋予读写权限。*（请勿填写 `homes`、`docker`、`web` 等系统保留目录名。）*
   - **代理地址（可选）**：
     - 若局域网旁路由透明翻墙可直连 Telegram，**留空即可**；
     - 若使用无账号密码的局域网代理（如本机/旁路由 Clash、v2ray、sing-box），可填 `socks5://192.168.1.10:1080` 或 `http://192.168.1.10:7890`；
     - **若代理带有用户名和密码**：此处请先留空，安装完成后通过 HTTPS 登录管理台，在「连接配置 → 网络与代理」中安全加密配置。
5. 核对摘要信息并勾选 **「安装完成后立即运行」**，点击 **「完成」**。
6. 安装成功后：
   - DSM 左上角 **「主菜单」** 中会出现 **「TG 视频下载器」** 图标；
   - 套件中心详情页也会显示 **「打开」** 按钮（默认监听 `TCP 18880` 端口）。

---

## 3. 第三步：授权已有影视共享文件夹（如 `video`）

默认情况下，下载器仅能访问安装向导创建的默认共享文件夹（如 `/volume1/tg-downloads`）。如果你希望将视频直接下载或按 `#标签` 分流归档到群晖原有的影视共享目录（例如 `video`、`media`、`Movies`），请按以下 DSM 7 标准流程授权：

1. 打开群晖 **「控制面板 → 共享文件夹」**。
2. 选中目标文件夹（例如 `video`），点击上方 **「编辑」**。
3. 切换到 **「权限」** 选项卡。
4. **【关键操作】** 点击左上角下拉框（默认显示为 *「本地用户」*），将其切换为 **「系统内部帐号」**（System internal user）。
5. 在列表中找到 **`sc-tg-syno-dl`**，勾选 **「可读写」**，点击右下角 **「保存」**。
6. 回到 **「套件中心 → 已安装 → TG 视频下载器」**，在状态下拉菜单中依次点击 **「停用」**，等待停止后再点击 **「启用」**。
   - *原理说明*：套件每次启动时会自动扫描所有存储空间（`/volume1`、`/volume2` 等）下已向 `sc-tg-syno-dl` 开放读写权限的共享文件夹，自动将其加入白名单。
7. 打开 TG 视频下载器 Web 管理台，进入 **「系统设置 → 下载与归档」**（或编辑任意订阅源 / `#标签` 路由规则），点击 **「浏览」** 即可看到并选择 `/volume1/video` 及其子目录。

---

## 4. 第四步：配置群晖内置 HTTPS 反向代理（必看：开启 WebSocket）

为了防止局域网/远程访问时明文传输管理员密码、代理凭据和 Telegram 登录信息，**强烈建议使用群晖内置反向代理配置 HTTPS 访问**，切勿直接将 `18880` 端口裸露映射到公网。

### 群晖图形化反向代理配置步骤

1. 打开群晖 **「控制面板 → 登录门户 → 高级」**，点击 **「反向代理服务器」** → **「新增」**。
2. 在 **「常规」** 选项卡中填写：
   - **反向代理服务器名称**：`TG 视频下载器`
   - **来源（外部访问入口）**：
     - 协议：**`HTTPS`**
     - 主机名：填写你的群晖域名（例如 `tg.example.com`）
     - 端口：填写外部 HTTPS 端口（例如 `443` 或 `8443`）
   - **目的地（本机下载器服务）**：
     - 协议：**`HTTP`**
     - 主机名：**`127.0.0.1`**
     - 端口：**`18880`**
3. **【必配项：开启 WebSocket 实时推送】** 切换到弹窗顶部的 **「自定义标题」** 选项卡：
   - 点击 **「新增」** 右侧的小箭头，直接选择 **「WebSocket」**；
   - 系统会自动填入两行规则：
     - `Upgrade` = `$http_upgrade`
     - `Connection` = `$connection_upgrade`
   - 点击 **「保存」**。*（若漏配此项，管理台的扫码状态与下载实时网速推送将无法建立 `/ws` 连接。）*
4. 如需为该域名指定 SSL 证书，前往 **「控制面板 → 安全性 → 证书 → 设置」**，将对应反向代理条目关联到你的可信证书。
5. 若启用了群晖防火墙（`控制面板 → 安全性 → 防火墙`），请确保仅对局域网 / Tailscale / WireGuard 等可信网段放行访问，限制公网直连 `18880` 端口。

---

## 5. 第五步：登录管理台、配置代理与扫码绑定 Telegram

1. 通过浏览器打开反向代理 HTTPS 地址（或局域网 `http://群晖IP:18880/`；若使用纯 HTTP，登录页会提示风险并需勾选「我处于可信局域网，已知晓明文传输风险并确认继续登录」后才能提交），输入安装向导设置的 **管理员密码** 登录。
2. **检查网络与代理**：
   - 进入 **「连接配置 → 网络与代理」**，可在 **外部代理** 与 **内置代理** 两种模式间切换：
     - 外部代理：填入 SOCKS5 / HTTP(S) 代理（支持用户名与密码加密存储，密码保存后不会回显）。
     - 内置代理（标准包自带 `bin/sing-box`）：支持导入 **VLESS / VMess / Trojan / Shadowsocks (SS) / Hysteria2 / AnyTLS / SOCKS / HTTP** 节点链接、**Base64 订阅**及 **Mihomo / Clash YAML 配置与订阅**，由主服务通过独立子进程启动并在本地回环提供认证 SOCKS5，无需额外开放群晖防火墙端口。若使用不含 `bin/sing-box` 的 Lite 轻量包，可通过 `SING_BOX_BIN` 环境变量指向受信任的 `sing-box` 可执行文件。
   - 点击 **「测试连通性」** 与 **「代理测速」**，确认 Telegram 数据中心握手与延迟正常后点击 **「保存」**。
3. **扫码登录 Telegram（默认仅需 1 次）**：
   - 进入 **「连接配置 → Telegram 账号」**，点击 **「二维码登录」**（也支持手机号验证码登录，或上传未设本地锁屏密码的 Telegram Desktop `tdata` 目录）。
   - 打开手机 Telegram：**「设置 (Settings) → 设备 (Devices) → 连接桌面设备 (Link Desktop Device)」** 扫描屏幕二维码（开启了两步验证的账号按提示输入 2FA 密码）。
4. **查看账号画像与并发档位**：
   - 登录成功后可查看账号信息、DC 节点建议与入库统计，一键套用推荐并发：
     - **稳健档（普通账号推荐）**：2 并发 × 4 线程
     - **均衡档**：2 并发 × 8 线程
     - **会员高速档（Telegram Premium 推荐）**：4 并发 × 12 线程
   - **可选进阶 · 并发加速通道**：仅当长期满速下载数 GB 超大文件、且希望同时零阻塞扫描新消息时，可展开页面底部「并发加速通道」，用**同一个 Telegram 账号**再扫一次码开启双会话并行。

---

## 6. 第六步：核心下载玩法（订阅 `#标签` 分流、遥控器、随手下）

### 6.1 添加频道 / 群组 / 收藏夹订阅与历史扫描
- 在 **「订阅与扫描 → 订阅源」** 页面点击添加，可直接从已加入的频道、群组和「收藏夹 (Saved Messages)」列表中勾选。
- 支持开启自动轮询新消息，也可在 **「历史扫描」** 中按消息条数或消息 ID 区间回溯拉取历史视频。

### 6.2 订阅级 `#标签` 白名单过滤与跨共享目录分流
- 在「订阅源 → 编辑与标签」（或全局路由规则）中：
  - 可将接收策略设为 **「白名单模式：仅下载命中 `#标签` 规则的视频」**，或设置黑名单标签（如 `#广告`、`#预告`）自动跳过；
  - 支持点击 **「嗅探频道 `#标签`」** 自动提取频道近期高频标签一键建规则；
  - 每条规则可配置 `OR / AND / NOT` 标签组合、关键词、分类子目录、**跨共享文件夹投递**（例如 `#纪录片` 直投 `/volume1/video/纪录片`，`#教程` 直投 `/volume1/tg-downloads/教程`）、独立覆盖影视布局，以及同存储空间 **硬链接多分类归档**（一份磁盘空间同时出现在多个分类目录）。
  - 修改规则后支持点击 **「试跑预览」** 核对落盘路径，也支持对已下载存量文件先预览清单再一键整理搬迁。

### 6.3 收藏夹 `#标签` 遥控器（解决手机无引用转发无法带文字）
- 订阅个人「收藏夹 Saved Messages」并开启遥控器后：
  - 在手机 Telegram 收藏夹先发一条纯标签消息（例如 `#电影`）；
  - 接下来在设定时间窗（默认 10 分钟）内连续转发到收藏夹的无配文视频，会自动继承 `#电影` 标签并按对应路由规则归档（发送 `#结束` 可立即退出当前标签状态）。

### 6.4 单链接「随手下」与手机快捷指令推送
- 点击管理台顶部栏常驻的 **「链接下载」** 按钮，粘贴一条或多条 `https://t.me/频道名/123` 或 `https://t.me/c/频道ID/456` 链接，点击「解析预览」，核对视频或合集后点击「立即加入下载队列」。
- 在 **「系统设置 → 安全与快捷指令」** 中可生成仅限入队权限的 **快捷下载 API 令牌**，配合 iOS 快捷指令或 Android HTTP Shortcuts 调用：
  - 接口：`POST https://你的域名/api/quick-download/webhook`
  - 请求头：`Authorization: Bearer <你的快捷令牌>`，`Content-Type: application/json`
  - 请求体：`{"text": "https://t.me/xxx/123"}`

### 6.5 人性化队列控制与消息通知
- **队列双视图**：在「下载与文件」中切换「进行中」与「已完成」；全局暂停支持 **「安全暂停」**（等当前正在传输的视频下完再停，不浪费已下载流量）、**「立即停止」** 以及 **「定时自动恢复」**；已完成任务支持 **「覆盖原文件重下」** 或分级删除。
- **通知与联动**：在「系统设置 → 通知与联动」支持配置 Telegram Bot、飞书、企业微信、Bark 或通用 JSON Webhook 推送入库汇总与空间不足/限流/掉线告警，并可在入库后自动调用 Jellyfin / Emby 刷新 Webhook。

---

## 7. 第七步：FFmpeg 封面截帧与影视媒体库联动

### 7.1 安装或启用 FFmpeg（用于自动截取视频本地海报）
下载器会自动按顺序探测群晖系统中的 FFmpeg：
1. SynoCommunity 套件：`/var/packages/ffmpeg7/target/bin/ffmpeg`、`ffmpeg6`、`ffmpeg`
2. 群晖官方套件：`Video Station`、`Advanced Media Extensions (CodecPack)` 及 `/usr/bin/ffmpeg`

> **推荐做法（编码兼容性最佳）**：
> 在群晖 **「套件中心 → 设置 → 套件来源 → 新增」** 添加 SynoCommunity 社区源 `https://packages.synocommunity.com/`，然后在「社群」分类中安装 **`ffmpeg7`**（或 `ffmpeg6`），重启一次 TG 视频下载器即可在管理台看到已就绪的 FFmpeg 版本号。未安装 FFmpeg 时，视频下载与 `.nfo` 生成完全不受影响，仅跳过本地截帧封面。

### 7.2 Jellyfin / Emby / Plex / Kodi / Video Station 建库建议

下载器会自动在视频旁生成标准 XML `.nfo` 元数据（含标题、简介、发布日期、命中分类 `<genre>` 与 `#标签` `<tag>`）及海报图片：

| 归档布局模式 | 落盘路径结构示例 | 推荐媒体库类型 |
| --- | --- | --- |
| 频道剧集 `tvshow` | `频道名/Season 2026/频道名 S2026E0001 - 标题.mp4` | **节目 / 电视剧库**（频道作为剧集、年份作为季，自动生成 `tvshow.nfo`、分集 `.nfo` 与缩略图） |
| 独立影片 `movie` | `频道名/2026-12-24_标题_108/2026-12-24_标题_108.mp4` | **电影库**（每部影片独立文件夹，含同名 `.nfo`、`poster.jpg`、`fanart.jpg`） |
| 平铺视频 `flat` | `频道名/标题_108.mp4` | **家庭视频 / 按文件夹浏览**（适合短视频合集，含同名 `.nfo` 与 `-poster.jpg`） |

在 Jellyfin / Emby 中建库时，开启 **「Nfo 元数据读取器」** 并关闭可能覆盖自定义标题的在线刮削器，即可获得最干净的标签筛选与剧集展示效果；同时记得在群晖「控制面板 → 共享文件夹」中给你的媒体服务器账号授予对应共享文件夹的 **只读**（或读写）权限。

---

## 8. 日常运维、密码重置与常见问题排查

### 8.1 套件目录结构说明
| 用途 | 群晖路径 | 说明 |
| --- | --- | --- |
| 程序安装目录 | `/var/packages/tg-syno-dl/target` | 存放 `bin/tg-fnos-dl`、`bin/tdl`、`bin/sing-box`（标准包）、`ui/` 与开源许可证（只读） |
| 私有数据根目录 | `/var/packages/tg-syno-dl/var/state` | 存放 `db/app.db`、`secret.key`、`tdl_home/`（Telegram 会话）、`logs/app.log` |
| 运行账号 | `sc-tg-syno-dl` | DSM 7 自动创建的低权限系统内部账号 |

> **安全提醒**：请勿将 `/var/packages/tg-syno-dl/var` 软链或暴露到共享目录中；备份迁移时请先在套件中心 **停用** 本套件，再完整打包备份 `var/state` 目录。

### 8.2 本机健康检查（SSH）
通过 SSH 登录群晖后执行：
```bash
curl -fsS http://127.0.0.1:18880/api/health
```
正常应返回 `{"engine_mode":"tdl","engine_ready":true,"version":"2.0.0"}`。

### 8.3 忘记 Web 管理台管理员密码（SSH 一键重置）
1. 先在群晖 **「套件中心」** 将「TG 视频下载器」点击 **「停用」**。
2. 使用管理员 SSH 登录群晖，执行以下命令（以套件用户身份安全重置密码，密码不会留在 Shell 历史中）：
```bash
sudo -u sc-tg-syno-dl bash -c '
  export SYNO_ACL_TOLERANT=1
  export TRIM_PKGVAR="$(realpath -e /var/packages/tg-syno-dl/var/state)"
  read -rsp "请输入新的管理员密码: " newpw && echo
  printf "%s\n" "$newpw" | /var/packages/tg-syno-dl/target/bin/tg-fnos-dl reset-password --stdin
  unset newpw
'
```
3. 回到套件中心重新 **「启用」** 套件，使用新密码登录（所有旧浏览器会话将自动失效）。

### 8.4 高级可选：修改监听端口或手工追加路径
默认端口 `18880` 与 DSM 桌面图标、防火墙规则配套。如确有端口冲突需改用其他端口，可在停用套件后创建 `/var/packages/tg-syno-dl/var/state/service.env`（属主设为 `sc-tg-syno-dl`）：
```ini
SERVICE_PORT=18881
# 可选：收紧监听地址（如已配置本机 HTTPS 反向代理，可设为 127.0.0.1 仅允许本机访问）
# LISTEN_ADDR=127.0.0.1
# 可选：启用内置临时自签 HTTPS（true/false，仅建议内网测试）
# TLS_AUTO_SELF_SIGNED=false
# 可选：冒号分隔的额外已授权绝对路径
# EXTRA_SHARE_PATHS=/volume2/archive:/volumeUSB1/usbshare
```
保存后重新启用套件，并通过 `http://群晖IP:新端口/`（或更新反向代理目的地端口）访问。

### 8.5 常见问题速查
- **管理台「浏览目录」里看不到我新建或已有的共享文件夹？**
  - 请确认已在 **「控制面板 → 共享文件夹 → 编辑 → 权限 → 左上角切换为『系统内部帐号』」** 中给 `sc-tg-syno-dl` 勾选了 **「可读写」**，并且授权后在套件中心 **重启（停用再启用）** 了一次本套件。
- **通过域名 HTTPS 打开后提示连接断开或扫码二维码刷不出？**
  - 99% 是群晖反向代理漏配了 WebSocket 请求头：进入「控制面板 → 登录门户 → 高级 → 反向代理服务器 → 编辑规则 → 自定义标题 → 新增 → WebSocket」，保存后刷新网页即可。
- **卸载套件会删掉我已经下载好的视频吗？**
  - **绝不会**。卸载套件绝不会删除任何共享文件夹（如 `tg-downloads`、`video`）中的视频、海报或 `.nfo` 文件。

---

## 9. 自行从源码构建 `.spk` 安装包

在任意安装了 **Python 3.9+、Go 1.22+、Node.js 20+（含 npm）与 `curl`** 的 Windows 或 Linux 机器上（无需安装 Docker 或群晖工具链），首次执行 `npm --prefix web ci` 与 `go mod download` 后，即可一键构建双架构群晖安装包：

### Windows PowerShell
```powershell
# 同时构建 x86_64 与 arm64 群晖安装包
powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch all

# 离线构建或指定缓存目录 / 本地 sing-box 二进制 / Lite 轻量包
powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch x86_64 -Version 2.0.0 -Build 0001 -CacheDir D:\proxy-cache -Offline
powershell -ExecutionPolicy Bypass -File scripts/build-spk.ps1 -Arch arm64 -Lite
```

### Linux / macOS Bash
```bash
bash scripts/build-spk.sh --arch all
bash scripts/build-spk.sh --arch arm64 --version 2.0.0 --build 0001 --cache-dir /opt/proxy-cache --offline
bash scripts/build-spk.sh --arch x86_64 --sing-box-bin /opt/bin/sing-box
bash scripts/build-spk.sh --arch all --without-sing-box
```

- 构建脚本会自动执行前端 TypeScript 类型检查与 Vite 打包、静态交叉编译 Linux `amd64` / `arm64` 二进制、通过公共模块 `scripts/binary_assets.py` 与清单 `scripts/third_party_assets.json` 校验 `iyear/tdl v0.20.4`（`dist/tdl-cache/v0.20.4/`）与 `SagerNet/sing-box v1.14.11`（`dist/proxy-cache/sing-box/1.14.11/`）官方发行包 SHA-256 及 ELF 架构头、生成多分辨率 DSM 图标，并自检外层非压缩 tar 结构、MD5 `checksum` 与 Linux `0755` 执行权限位。
- 新增可选参数：`--sing-box-bin`（本地二进制覆盖，需配合单一 `--arch`）、`--without-sing-box` / `--lite`（生成不含 `bin/sing-box` 的 `-lite.spk` 轻量包）、`--cache-dir` / `--proxy-cache-dir`（`sing-box` 缓存目录）、`--offline`（禁止联网）。
- 启动脚本 `scripts/start-stop-status` 会在 `bin/sing-box` 存在且可执行时自动导出 `SING_BOX_BIN`，并兼容 Lite 包与外部自定义 `SING_BOX_BIN`。
- 默认输出文件（可通过 `-Version` 或 `--version` 更改版本号）
  - `dist/tg-syno-dl-2.0.0-x86_64.spk`
  - `dist/tg-syno-dl-2.0.0-arm64.spk`（轻量包为 `-lite.spk`）
- 安装包附带未经修改的 `iyear/tdl v0.20.4`（GNU AGPL v3）与标准包附带的 `SagerNet/sing-box v1.14.11`（GNU GPL v3 or later，附名称与关联使用限制声明），对外再分发 `.spk` 时请遵守[根目录 README 中的第三方开源许可说明](../README.md#第三方开源许可)与 `spk/LICENSE`。
