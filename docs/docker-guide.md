# Docker 通用部署指南 · TelePull

本文档适用于在 **Linux 服务器** 及各类 NAS 的 **Docker / Container Manager** 环境中，通过官方双架构镜像部署「TelePull · Telegram 视频下载器」，无需飞牛 `.fpk` 或群晖 `.spk` 原生套件。

> **核心特性**
> - **双架构官方镜像**：`linux/amd64`（x86_64）与 `linux/arm64`（aarch64）均已发布至 GHCR，`docker compose` 自动拉取匹配架构，无需手动区分。
> - **单一静态程序**：Go 后端与 Vue 3 管理台编译为单一二进制，运行时基于 `debian:bookworm-slim`，内置 `tini` + `gosu` 实现 `PUID` / `PGID` / `UMASK` 权限降级，非 root 运行。
> - **两种镜像变体**：标准版内置 `iyear/tdl v0.20.4` + `SagerNet/sing-box v1.14.11` 代理核心 + `ffmpeg` 封面截帧；轻量版（`:lite`）不含 `sing-box`，可通过 `SING_BOX_BIN` 环境变量外挂。
> - **零配置默认目录**：容器内固定使用 `/data`（状态）与 `/downloads`（下载），首启即用。

---

## 目录

1. [适用平台与架构](#1-适用平台与架构)
2. [镜像变体对比与选择](#2-镜像变体对比与选择)
3. [3 分钟快速启动](#3-三分钟快速启动)
4. [环境变量与目录挂载详解](#4-环境变量与目录挂载详解)
5. [网络与代理连接指南](#5-网络与代理连接指南)
6. [升级、备份与健康检查](#6-升级备份与健康检查)

---

## 1. 适用平台与架构

只要设备能运行 Docker（或兼容容器运行时），即可部署。已验证/适配的典型环境：

| 平台 | 容器入口 | 说明 |
| --- | --- | --- |
| **Linux 服务器** (Debian / Ubuntu / CentOS / Alpine 等) | `docker` / `podman` | 标准部署，见 [快速启动](#3-三分钟快速启动) |
| **群晖 Synology** (DSM 7.0+) | **Container Manager**（DSM 7.2+）或 Docker 套件 | 支持「项目」粘贴 `docker-compose.yml` 一键部署 |
| **飞牛 fnOS** | Docker / Compose | 在「Docker → Compose」中新建项目粘贴编排文件 |
| **绿联 UGOS Pro** | Docker 应用 | 支持导入 Compose 编排 |
| **极空间 ZOS** | Docker | 通过「Docker → 镜像/容器」或 Compose 部署 |
| **威联通 QNAP** (QTS 5.x) | **Container Station** | 支持 Compose YAML 创建应用 |
| **Unraid** | Docker Man / Compose Manager | 可用「Docker Templates」或 CA 应用方式导入 |

**架构确认**：SSH 进入宿主机执行 `uname -m`：

| 输出 | 架构 | 支持情况 |
| --- | --- | --- |
| `x86_64` | `linux/amd64` | ✅ 完整支持 |
| `aarch64` | `linux/arm64` | ✅ 完整支持 |
| `armv7l` / `i686` 等 32 位 | — | ❌ 暂不支持 |

---

## 2. 镜像变体对比与选择

所有变体均支持 `linux/amd64` 与 `linux/arm64` 双架构，从 [GitHub Container Registry](https://github.com/Becat144/telepull/pkgs/container/telepull) 拉取：

| 镜像 Tag | 变体 | 内置组件 | 适用场景 |
| --- | --- | --- | --- |
| `ghcr.io/becat144/telepull:latest` | 标准版（推荐） | `tdl` + `sing-box` 代理核心 + `ffmpeg` | 开箱即用：免外部代理直连 Telegram，自动截取视频封面海报 |
| `ghcr.io/becat144/telepull:full` | 标准版（版本锁定 Tag，与 `latest` 内容一致） | 同上 | 需要在 Compose 中固定完整版 Tag 时使用 |
| `ghcr.io/becat144/telepull:lite` | 轻量版 | 仅 `tdl`（+ `ffmpeg`） | 镜像更小；已自备代理（Clash / 旁路由 / 宿主机 `sing-box`），不需要内置代理核心 |

- `latest` 与 `full` 均含内置 `sing-box`（仅本地回环提供 SOCKS5，无需 root / TUN 权限）；`:lite` 不含，启动后可在管理台通过 `SING_BOX_BIN` 环境变量指向容器内其他受信任的 `sing-box` 可执行文件，或直接使用外部代理。
- 未安装 `ffmpeg` 相关能力时，视频下载与 `.nfo` 元数据生成完全不受影响，仅跳过本地截帧封面。

---

## 3. 三分钟快速启动

### 方式一：Docker Compose（推荐）

1. 在宿主机创建工作目录（如 `/opt/telepull`），将仓库根目录的 [`docker-compose.yml`](../docker-compose.yml) 复制进去：

   ```bash
   mkdir -p /opt/telepull/data /opt/telepull/downloads
   cd /opt/telepull
   # 安全建议：/data 内含 Telegram 会话与 secret.key，先收紧状态目录权限
   chmod 700 /opt/telepull/data
   # 将 docker-compose.yml 上传/复制到当前目录
   ```

2. 一键启动：

   ```bash
   docker compose up -d
   ```

3. 浏览器访问 `http://NAS-IP:18880/`，按页面引导完成首次初始化（设置管理员密码）。页面会要求输入一次性初始化令牌（执行 `docker logs telepull` 查看 `setup.token`），详见 [4.4 关于管理员密码](#44-关于管理员密码)。

> NAS 图形界面用户（群晖 Container Manager「项目」、飞牛 Docker「Compose」、QNAP Container Station、Unraid Compose Manager 等）：直接新建项目并粘贴 `docker-compose.yml` 全文即可，无需命令行。

### 方式二：单条 `docker run` 命令

```bash
docker run -d \
  --name telepull \
  --restart unless-stopped \
  --shm-size 256m \
  -p 18880:18880 \
  -v /opt/telepull/data:/data \
  -v /opt/telepull/downloads:/downloads \
  -e PUID=1000 \
  -e PGID=1000 \
  -e UMASK=022 \
  -e TZ=Asia/Shanghai \
  -e TRIM_DATA_SHARE_PATHS=/downloads \
  ghcr.io/becat144/telepull:latest
```

使用轻量版只需将镜像改为 `ghcr.io/becat144/telepull:lite`。

---

## 4. 环境变量与目录挂载详解

### 4.1 目录挂载

| 容器内路径 | 用途 | 是否必须持久化 |
| --- | --- | --- |
| `/data` | **私有状态卷**：SQLite 数据库（`db/app.db`）、加密密钥 `secret.key`、Telegram 会话（`tdl_home/`）、日志（`logs/`） | **必须**。删掉 = 丢失账号会话、订阅源与全部配置，需重新扫码登录 |
| `/downloads` | 默认下载目录，也是默认授权根目录 | 建议持久化到宿主机媒体盘 |
| 其他媒体目录（可选） | 如 Emby / Jellyfin 素材库、纪录片专区等 | 配合 `TRIM_DATA_SHARE_PATHS` 多路径授权使用 |

**多目录下载分流**：将宿主机多个媒体目录挂进容器（如 `-v /vol1/media/emby:/media/emby`），并用英文冒号拼接授权：

```yaml
environment:
  # 挂载多个媒体目录时用英文冒号分隔
  - TRIM_DATA_SHARE_PATHS=/downloads:/media/emby
```

之后即可在管理台的路由规则 / 订阅源中把不同 `#标签` 分流投递到 `/media/emby` 等目录。

### 4.2 环境变量一览

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `PUID` | `1000` | 容器内运行用户 ID（`/data` 与下载文件属主）。改为宿主机上拥有媒体目录读写权限的用户 ID，避免 NAS 权限冲突 |
| `PGID` | `1000` | 容器内运行组 ID，同上 |
| `UMASK` | `022` | 新建文件权限掩码：`022` → 目录 `755` / 文件 `644`（Emby / Jellyfin 等其他用户的媒体服务器可读）；`002` → 组可写；单用户独占环境可收紧为 `077` → 目录 `700` / 文件 `600`（`/data` 内敏感数据仅属主可读） |
| `TZ` | `Asia/Shanghai` | 容器时区，影响日志时间与定时扫描 |
| `TRIM_DATA_SHARE_PATHS` | `/downloads` | 英文冒号分隔的授权写入路径白名单，与管理台「浏览目录」可见范围一致 |
| `ADMIN_PASSWORD`（可选） | 空 | 设置后首启直接使用该密码登录，跳过 Web 首启设置；已有管理员时忽略 |
| `ADMIN_PASSWORD_FILE`（可选） | 空 | 密码文件的容器内路径（更安全，避免明文留在 Compose / `docker inspect` 中） |
| `TLS_AUTO_SELF_SIGNED`（可选） | `false` | `true` 时启用容器内自签 HTTPS（仅建议内网测试；公网请用反向代理 + 可信证书） |
| `LISTEN_ADDR`（可选） | `0.0.0.0` | 容器内监听地址。一般无需修改；仅当配合本机反向代理时才考虑收紧 |
| `SING_BOX_BIN`（可选，`:lite`） | 空 | 指向容器内受信任的 `sing-box` 可执行文件路径，为轻量版外挂代理核心 |

### 4.3 如何查看宿主机 UID / GID（避免 NAS 权限冲突）

容器以 `PUID` / `PGID` 指定的身份读写挂载目录。若设置与宿主机目录属主不一致，会出现「浏览目录无权限」「下载失败」等问题。SSH 进入 NAS 执行：

```bash
# 查看当前用户的 UID / GID
id
# 输出示例：uid=1000(admin) gid=1000(users) ...

# 查看媒体目录属主
ls -ln /opt/telepull/downloads
# 输出示例：drwxr-xr-x 2 1000 1000 ...（第一列数字即 UID，第二列即 GID）
```

将查到的数字填入 `PUID` / `PGID` 即可。常见平台参考：群晖 DSM 创建的共享文件夹属主通常为 `1024`，飞牛 fnOS 普通用户多为 `1000`，Unraid 默认 `99`（`nobody`）/ `100`（`users`）——**以 `ls -ln` 实际输出为准**。

> **权限修复提示**：entrypoint 启动时会对 `/data` 及其直接私有子目录设置属主与 `0700` 权限；对 `/downloads` 等**大媒体库不会递归 `chown -R`**（避免数万文件的库被整库改属主）。更换运行用户时，启动程序会迁移状态卷内数据库、会话、日志、临时目录、子账号与缓存的属主，跳过链接和其他文件系统。只读媒体卷无法改权时只提示警告。请保证 `PUID` / `PGID` 与媒体目录属主匹配，而不是反过来全库改属主。

如需配置 Google Drive 客户端密钥，请在运行容器时提供环境变量 TG_FNOS_GOOGLE_CLIENT_SECRET。镜像构建不再接受该密钥作为构建参数。请限制对容器配置和日志的访问。

### 4.4 关于管理员密码

- **不设置** `ADMIN_PASSWORD` / `ADMIN_PASSWORD_FILE`（推荐）：首次访问 `http://NAS-IP:18880/` 时在网页上设置管理员密码，单向哈希后存入 `/data` 数据库。
  - **所有首次访问**（包括宿主机回环地址和反向代理）：为防止未授权的局域网/公网访客抢注管理员，首启初始化页面会要求输入**一次性初始化令牌**。请在宿主机执行 `docker logs telepull`，在输出中找到 `setup.token` 对应的令牌并填入；设置密码后令牌即失效，日常登录不再需要。
- **设置了** `ADMIN_PASSWORD`：首次启动即生效，跳过网页初始化（任何设备首次访问均无需初始化令牌）；之后修改密码请直接在管理台「系统设置」中操作（改完可从 Compose 中移除该变量）。
- `ADMIN_PASSWORD_FILE` 优先级更高，适合配合 Docker Secrets 或定期轮换密码文件。
- 忘记密码时无需重建容器，一条命令重置即可，见 [6.3 密码重置](#63-忘记管理员密码一键重置)。

> **安全提示**：`18880` 端口请勿直接暴露公网。首启初始化令牌机制只保护「管理员密码尚未设置」的窗口期；管理台运行期安全仍依赖可信局域网 + HTTPS 反向代理（见 [6.6 故障排查速查](#66-常见故障排查速查) 末行）。

### 4.5 关于 `shm_size: "256m"`

启用 **Google Drive「边下载边上传」直传** 时，可选使用 `/dev/shm` tmpfs 作为内存滚动缓存（默认硬盘滚动缓存，可选 16–256 MB 内存缓存）。Compose 中的 `shm_size: "256m"` 为该功能预留了推荐上限的共享内存：

- 未启用 Google Drive 直传时，该配置无副作用，保持默认即可；
- 若内存紧张的 ARM NAS，可酌情下调（如 `64m`）；启用内存缓存模式时请确保不低于所选缓存大小 + 8 MB 余量。

---

## 5. 网络与代理连接指南

Telegram 服务器在部分地区无法直连。以下按你的代理部署位置选择方案：

### 5.1 使用内置 `sing-box` 代理核心（免外部代理，推荐）

标准版镜像（`:latest` / `:full`）内置 `sing-box v1.14.11`，无需任何外部代理组件：

1. 登录管理台，进入 **「账号与连接 → 网络与代理」**，选择 **内置代理** 模式；
2. 导入节点链接（VLESS / VMess / Trojan / SS / Hysteria2 / AnyTLS / SOCKS / HTTP）、Base64 订阅，或 Mihomo / Clash YAML 配置与订阅；
3. 点击 **「测试连通性」** 与 **「代理测速」**，确认 Telegram 数据中心握手正常后保存；
4. 内置核心仅在**容器本地回环**提供认证 SOCKS5，无需开放额外端口或防火墙规则。

> 使用 `:lite` 轻量版时，可通过 `SING_BOX_BIN` 环境变量指向挂载进容器的受信任 `sing-box` 可执行文件，同样启用内置代理模式。

### 5.2 容器内访问宿主机 / 旁路由上的 Clash / sing-box 代理

若代理已运行在宿主机或局域网旁路由上，选择「外部代理」模式，在管理台填入代理地址。关键是**代理地址要写容器视角可达的地址**：

| 场景 | 代理地址写法 |
| --- | --- |
| Docker Desktop（Windows / macOS）或较新 Docker Engine（20.10+） | `socks5://host.docker.internal:1080` 或 `http://host.docker.internal:7890` |
| Linux 原生 Docker（旧版本，`host.docker.internal` 不可用时） | 使用 Docker 网桥的宿主机侧 IP，通常为 `172.17.0.1`，例如 `http://172.17.0.1:7890`（可用 `ip addr show docker0` 确认） |
| 旁路由 / 局域网独立代理机 | 直接写局域网 IP，如 `socks5://192.168.1.10:1080` |

**配套注意**：

- 宿主机上的代理软件需**允许来自 Docker 网桥（`172.17.0.0/16`）的局域网连接**（Clash 勾选「允许局域网 Allow LAN」，sing-box / v2ray 监听地址改为 `0.0.0.0` 而非 `127.0.0.1`），否则容器连不上；
- 带用户名/密码的代理：先在管理台「网络与代理」中加密配置（凭据加密存储，保存后不回显）。

### 5.3 场景 B：`network_mode: host` 直连宿主机代理

容器直接共享宿主机网络栈，代理地址可直接写宿主机回环：

- 将 [`docker-compose.yml`](../docker-compose.yml) 底部注释中的 **场景 B 示例** 取消注释并启用（`network_mode: host`），移除 `ports` 段；
- 代理地址直接填 `socks5://127.0.0.1:1080` 或 `http://127.0.0.1:7890`；
- 适用：旁路由网关模式部署、宿主机代理仅监听 `127.0.0.1` 不便改监听、或需要容器与宿主机端口完全一致。

⚠ host 模式下 `ports` 映射失效（服务直接占用宿主机 `18880`），且容器共享宿主机网络命名空间，请自行评估防火墙放行范围。

### 5.4 扫码登录 Telegram（代理就绪后）

1. 进入 **「账号与连接 → Telegram 账号」**，点击 **「二维码登录」**（也支持手机号验证码，或导入 Telegram Desktop `tdata`）；
2. 打开手机 Telegram：**「设置 → 设备 → 连接桌面设备」** 扫码（开启两步验证的账号按提示输入 2FA 密码）；
3. 登录成功后可按推荐一键套用并发档位（稳健 2×4 / 均衡 2×8 / Premium 高速 4×12）。

---

## 6. 升级、备份与健康检查

### 6.1 升级镜像（不丢数据）

```bash
cd /opt/telepull
docker compose pull          # 拉取新版镜像
docker compose up -d         # 平滑重建容器
```

由于 `/data` 挂载在宿主机目录，升级只是换了程序版本，账号会话、订阅源、路由规则与全部配置**原样保留**。手动 `docker run` 用户：先 `docker pull` 新镜像，再 `docker rm -f telepull` 后用原命令重建。

### 6.2 数据备份（`/data`）

所有敏感与配置数据集中在 `/data`，备份它即可完整迁移：

```bash
# 建议先停止容器，保证 SQLite 数据一致性
docker compose stop
tar -czf telepull-data-$(date +%Y%m%d).tar.gz ./data
docker compose start
```

迁移到新机器：恢复 `/data` 目录 + 用相同版本镜像启动即可，无需重新扫码绑定 Telegram。

> ⚠ `/data` 含 Telegram 会话与加密密钥，等同于账号凭证：宿主机目录建议 `chmod 700` 保护，备份文件权限设为 `chmod 600`，不要上传到公开网盘。

### 6.3 健康检查与探针

镜像内置零外部依赖健康探针，`docker ps` 的 `STATUS` 列会显示 `(healthy)` / `(unhealthy)`。手动核验：

```bash
# 容器内置探针（兼容 HTTP 与自签 HTTPS）
docker exec telepull tg-fnos-dl healthcheck

# 或直接请求健康接口，正常返回 {"engine_mode":"tdl","engine_ready":true,"version":"..."}
curl -fsS http://127.0.0.1:18880/api/health
```

### 6.4 日志查看

```bash
docker logs -f --tail 100 telepull   # 实时跟踪最近 100 行
```

更完整的运行日志在宿主机 `./data/logs/app.log`（容器内 `/data/logs/app.log`）。

### 6.5 忘记管理员密码（一键重置）

```bash
docker exec -it telepull tg-fnos-dl reset-password
```

按提示输入新密码即可（交互式输入不会留在 Shell 历史中），重置后所有旧浏览器会话自动失效。

### 6.6 常见故障排查速查

| 现象 | 排查步骤 |
| --- | --- |
| 容器反复重启 / 起不来 | `docker logs telepull` 看启动报错；检查 `./data` 目录是否存在且可写 |
| 管理台「浏览目录」看不到额外媒体目录 | 确认该目录已 `-v` 挂载进容器，且路径已追加进 `TRIM_DATA_SHARE_PATHS`（英文冒号分隔），随后重启容器 |
| 下载报权限错误 (Permission denied) | 用 `ls -ln` 核对媒体目录属主 UID/GID（见 [4.3](#43-如何查看宿主机-uid--gid-避免-nas-权限冲突)），与 `PUID` / `PGID` 对齐后 `docker compose up -d` 重建 |
| 代理测速失败（外部代理模式） | 代理软件是否「允许局域网」；地址是否用容器视角可达的写法（`host.docker.internal` / `172.17.0.1` / 局域网 IP，见 [5.2](#52-容器内访问宿主机--旁路由上的-clash--sing-box-代理)） |
| 扫码二维码刷不出 / 页面提示连接断开 | 反向代理场景请确认已开启 WebSocket 转发（`Upgrade` / `Connection` 请求头） |
| 健康检查 unhealthy | `docker exec telepull tg-fnos-dl healthcheck` 看具体输出；确认 `18880` 未被容器内其他进程占用、服务已完全启动（首启建库需数秒） |
| 公网暴露风险 | **切勿将 `18880` 端口直接暴露公网**（首启密码设置页同样在此保护范围内）。请在防火墙仅放行可信局域网网段，并通过 HTTPS 反向代理访问；无头服务器可改为 `-p 127.0.0.1:18880:18880` 仅绑定回环 |

---

## 相关文档

- [README 与飞牛 fnOS 快速上手](../README.md)
- [群晖 Synology DSM 7 安装与使用指南](synology-dsm7-guide.md)（原生 `.spk` 免 Docker 方案）
- [发布版本与校验](releases.md)
- 第三方组件许可：`tdl`（GNU AGPL v3）、`sing-box`（GNU GPL v3 or later），对外再分发镜像时请遵守[根目录 README 的第三方开源许可说明](../README.md#第三方开源许可)。
