# Windows / macOS 桌面版安装、使用与构建指南 · TelePull

本文档适用于在 **Windows 10/11** 与 **macOS 12+** 上通过 **Wails v2 独立桌面窗口** 安装和使用「TelePull · Telegram 视频下载器」，无需 NAS、Docker 或手动配置 Web 服务。

> **核心特性**
> - **独立原生窗口与托盘常驻**：基于 Wails v2 桌面壳，后端与 Vue 3 管理台打包为单一桌面应用；双击 `TelePull.exe`（Windows）或打开 `TelePull.app`（macOS）即自动打开独立窗口，并通过一次性引导票据免密进入管理台，无需手动输入密码或访问浏览器端口。
> - **两种发行变体**：标准版（`full`）内置 `iyear/tdl v0.20.4` + `SagerNet/sing-box v1.14.11` 代理核心，开箱即用；轻量版（`lite`）不含 `sing-box`，体积更小，适合已自备系统代理 / 旁路由的用户。
> - **Powerbox 式安全目录授权**：默认仅允许读写内置下载目录；下载或分流到其他盘符、外置移动硬盘或任意媒体目录时，通过「选择本地文件夹」原生系统对话框显式授权，授权结果自动记忆。
> - **系统托盘与隐私密码锁**：Windows 支持关闭窗口最小化到系统托盘继续后台下载（macOS 当前版本关闭主窗口时优雅退出）；设置自定义管理员密码后自动启用启动密码保护。
> - **免申请 `api_id` / `api_hash`**：直接使用个人 Telegram 手机端扫码授权，支持多账号在线、`#标签` 智能分流、`.nfo` 与封面海报归档，无缝对接 Jellyfin / Emby / Plex / 本地媒体库。

---

## 目录

1. [版本与系统要求](#1-版本与系统要求)
2. [安装与首次启动](#2-安装与首次启动)
3. [默认数据与下载目录说明](#3-默认数据与下载目录说明)
4. [桌面原生特性使用指南](#4-桌面原生特性使用指南)
5. [代理配置与扫码登录 Telegram](#5-代理配置与扫码登录-telegram)
6. [日常维护、备份与常见问题](#6-日常维护备份与常见问题)
7. [从源码构建桌面版](#7-从源码构建桌面版)

---

## 1. 版本与系统要求

### 1.1 支持的操作系统与 CPU 架构

| 操作系统 | 系统版本要求 | CPU 架构 | 安装包文件名格式 | 图形运行依赖 |
| --- | --- | --- | --- | --- |
| **Windows** | **Windows 10 1809 及以上** / Windows 11 | `x86_64`（Go `amd64`） | `TelePull-<version>-windows-amd64.zip`（轻量版带 `-lite`） | 自动兼容 WebView2（未安装时自动下载补齐运行库） |
| **Windows** | **Windows 10 1809 及以上** / Windows 11 | `ARM64`（Go `arm64`） | `TelePull-<version>-windows-arm64.zip`（轻量版带 `-lite`） | 同上 |
| **macOS** | macOS 12 Monterey 及以上 | Apple Silicon `arm64`（M1/M2/M3/M4 系列） | `TelePull-<version>-macos-arm64.dmg`（轻量版带 `-lite`） | 原生 AppKit / WebKit，无额外依赖 |
| **macOS** | macOS 12 Monterey 及以上 | Intel `x86_64`（Go `amd64`） | `TelePull-<version>-macos-amd64.dmg`（轻量版带 `-lite`） | 原生 AppKit / WebKit，无额外依赖 |

- **为什么 Windows 最低要求 1809？** Telegram 交互式扫码 / 手机号验证码登录依赖终端伪控制台能力，该能力基于 Windows 10 **1809（2018 年 10 月更新）** 才引入的原生 **Win32 ConPTY** 伪控制台 API；更早的 Windows 10 版本（1803 及以下）无法完成交互式登录流程，因此不在支持范围内。
- **确认 Windows 架构**：按 `Win + I` 打开「设置 → 系统 → 关于」，查看「系统类型」：`基于 x64 的处理器` 选 `windows-amd64`，`基于 ARM 的处理器` 选 `windows-arm64`。
- **确认 macOS 芯片**：点击左上角苹果菜单 ** → 关于本机**，芯片显示 `Apple M…` 选 `macos-arm64.dmg`，处理器显示 `Intel` 选 `macos-amd64.dmg`（也可在终端执行 `uname -m`，输出 `arm64` 或 `x86_64`）。

### 1.2 `full` 标准版与 `lite` 轻量版对比

| 变体 | 内置组件 | 适用场景 |
| --- | --- | --- |
| **标准版（`full`，推荐）** | `TelePull` 主程序 + `tdl` + `sing-box` 代理核心 | 开箱即用：在「账号与连接 → 网络与代理」直接导入节点或订阅启用内置代理（仅本机回环提供 SOCKS5，无需 TUN / root 权限） |
| **轻量版（`lite`）** | `TelePull` 主程序 + `tdl`（**不含 `sing-box`**） | 体积更小；电脑已有 Clash / V2Ray / 系统全局代理或局域网旁路由透明代理，只需在「网络与代理」选「外部代理」填写 `http://127.0.0.1:7890` 等地址 |

- 两种变体的下载、订阅、`#标签` 分流、媒体库、多账号与 WebDAV/S3 等核心功能完全一致，区别仅在是否内置 `sing-box` 可执行文件。
- 若使用轻量版但之后需要内置代理核心，也可通过环境变量 `SING_BOX_BIN` 指向受信任的 `sing-box` 可执行文件路径。

---

## 2. 安装与首次启动

请从 **[GitHub Releases](https://github.com/Becat144/telepull/releases)** 下载对应平台与架构的发行包，并按需核对 `SHA256SUMS` / `SHA256SUMS-desktop.txt` 校验值（方法见 [releases.md](releases.md#校验安装包)）。

### 2.1 Windows 便携版（`.zip` 解压即用）

1. 将下载的 `TelePull-<version>-windows-amd64.zip`（或 `arm64`）解压到一个非系统受保护目录，例如 `D:\Apps\TelePull\` 或桌面文件夹。
   > **提示**：请**整个文件夹完整解压**后再运行，不要只在压缩包预览窗口里双击 exe，也不要单独把 `TelePull.exe` 拷走（同级 `bin\` 目录内包含 `tdl.exe` 与 `sing-box.exe`）。
2. 双击文件夹内的 **`TelePull.exe`** 启动。
3. 首次启动会自动完成初始化：程序在 `127.0.0.1` 随机可用端口启动内嵌服务，签发一次性引导票据并打开独立窗口**免密直接进入管理台**。
4. 程序启动后会在 **Windows 右下角系统托盘** 常驻图标：
   - **双击托盘图标** 或右键选择 **「显示主窗口」**：重新唤醒管理台窗口；
   - 右键菜单还提供 **「打开默认下载目录」** 与 **「退出 TelePull」** 快捷入口。
5. 若 Windows SmartScreen 对未签名应用弹出蓝色提示，点击「更多信息 → 仍要运行」即可（或核对 SHA-256 确认文件完整性后再运行）。

### 2.2 macOS 安装版（`.dmg` 拖拽安装）

1. 双击下载的 `.dmg` 文件挂载磁盘映像。
2. 将 **`TelePull.app`** 拖拽到窗口中的 **`Applications`（应用程序）** 快捷方式上完成安装。
3. 打开「应用程序」文件夹，双击 **`TelePull.app`** 启动，程序自动打开独立窗口并免密进入管理台；菜单栏会出现常驻图标方便唤醒窗口或退出。

#### 首次打开遇到 Gatekeeper「无法验证开发者 / 已损坏」提示怎么办？

当前发行构建默认未做 Apple 公证（Notarization），首次打开可能触发 macOS Gatekeeper 拦截。请任选以下一种官方处理方式：

- **方法一（终端清除隔离属性，推荐）**：打开「终端」执行：
  ```bash
  xattr -cr /Applications/TelePull.app
  ```
  执行完成后再次双击 `TelePull.app` 即可正常打开。
- **方法二（系统设置手动放行）**：先双击一次 `TelePull.app` 让其弹出拦截提示，然后打开 ** → 系统设置 → 隐私与安全性**，向下滚动到「安全性」区域，点击 `TelePull.app` 对应的 **「仍要打开」** 并确认即可。

> 若你将 `TelePull.app` 放在了其他目录（未放入 `/Applications`），请将上面命令中的路径替换为实际路径。

---

## 3. 默认数据与下载目录说明

桌面版开箱即配置了独立于 NAS 的默认目录，**无需手动设置环境变量**：

| 用途 | Windows 路径 | macOS 路径 | 内容与备份说明 |
| --- | --- | --- | --- |
| **状态与数据库目录**（私有数据根目录） | `%APPDATA%\TelePull`<br/>（通常为 `C:\Users\<用户名>\AppData\Roaming\TelePull`） | `~/Library/Application Support/TelePull` | 存放 SQLite 数据库（`db/app.db`）、加密密钥 `secret.key`、Telegram 会话（`tdl_home/`、`accounts/`）与运行日志（`logs/app.log`）。**备份或迁移时请先退出程序并完整复制此目录**；内含账号凭证，请勿公开分享 |
| **默认下载目录**（默认授权根目录） | `%USERPROFILE%\Downloads\TelePull`<br/>（通常为 `C:\Users\<用户名>\Downloads\TelePull`） | `~/Downloads/TelePull` | 未指定其他分流目录时的默认视频落盘位置，也是初始唯一默认授权的下载根目录 |
| **内置第三方二进制** | Windows：`<解压目录>\bin\`（`tdl.exe`、`sing-box.exe`） | macOS：`TelePull.app/Contents/Resources/bin/` | 随包附带并已完成官方 SHA-256 与 PE / Mach-O 架构头校验，请勿随意替换来源不明的二进制 |

> **安全提醒**：`%APPDATA%\TelePull`（或 `~/Library/Application Support/TelePull`）里的会话与密钥等同于你的 Telegram 登录凭证。卸载或删除桌面应用前，若已下载视频请放心——**删除程序与状态目录绝不会删除已下载到下载目录或外置硬盘中的视频文件**。

---

## 4. 桌面原生特性使用指南

### 4.1 通过「选择本地文件夹」安全授权其他盘符 / 外置移动硬盘

与 NAS 版预先配置共享文件夹白名单不同，桌面版默认只能写入「默认下载目录」。若想下载到 `D:\Videos`、移动硬盘（如 `E:\Movies`）或 macOS 外置卷 `/Volumes/MyDisk/Movies`，请使用原生授权：

1. 进入 **「存储目录」（目录浏览）** 页面，或在订阅源 / 路由规则编辑弹窗的目录选择框旁点击 **「选择本地文件夹…」**。
2. 系统会弹出 **Windows 资源管理器「浏览文件夹」对话框** 或 **macOS 原生打开面板（Finder / Powerbox）**。
3. 在系统对话框中选中目标文件夹并确认。该路径会立即加入桌面版的动态授权根目录（`AllowedRoots`），并持久化保存（重启时核对目录身份后自动恢复。旧版只保存路径的授权、被替换的目录或身份发生变化的外置盘，需要重新选择）。
4. 授权成功后即可在「浏览目录」中进入该目录、点击「测试写入」确认可写，并在「分类规则 / 路由规则」中把不同 `#标签` 分流投递到这些目录。
5. 在已授权目录列表中，若某个根目录不再使用，可点击 **「移除」** 收回授权（若正被下载任务或路由规则引用，系统会提示先解除引用）。

> **为什么不能在输入框里随便敲一个 `D:\` 或 `/Users/...` 路径就直接写？（Powerbox 沙箱安全模型）**
> 桌面版借鉴了 macOS **Powerbox** 的用户意图授权模型：网页表单本身没有权力扩大文件系统写权限，只有**用户亲手在操作系统原生对话框中选定目录**这一动作，才代表真实授权意图。后端会校验路径合法性并拒绝系统敏感目录，从而防止恶意网页或脚本伪造 API 请求把文件写入任意磁盘位置。此外，「在资源管理器 / Finder 中打开」等文件定位操作也仅对已授权沙箱内的路径开放，越界请求会被直接拦截（403）。

### 4.2 「在资源管理器 / Finder 中打开」一键定位视频

- 在 **「存储目录」** 页面浏览到目标文件夹后，点击 **「在文件管理器中打开」** 按钮（Windows 下调用资源管理器 `explorer` 定位，macOS 下调用 Finder 打开），即可直接跳到本地文件夹查看、整理视频，无需手动翻找多层目录。
- 在 Windows 系统托盘右键菜单中也可直接点击 **「打开默认下载目录」**。

### 4.3 窗口关闭策略与隐私密码锁

#### 窗口关闭策略（最小化到托盘 vs 直接退出）

进入 **「系统设置」** 页面，桌面版会显示专属区块 **「桌面窗口与托盘」**，按平台提供不同能力：

**Windows**（系统托盘可用）提供两个选项：

| 选项 | 行为 | 适用场景 |
| --- | --- | --- |
| **最小化到系统托盘继续后台下载（推荐，默认）** | 点击窗口右上角 `×` 只是隐藏窗口，后台 `tdl` 下载、订阅轮询与定时扫描照常运行；双击托盘图标即可恢复窗口 | 挂机下载大合集、外置硬盘长期归档、希望合上笔记本盖前保持任务下载（请确保系统未进入睡眠） |
| **直接退出 TelePull** | 关闭窗口即完整停止内嵌服务并退出进程，未完成的下载任务暂停（已下载分片保留，下次启动可断点续传） | 临时下载、退出后不希望后台占用网络/CPU 或外置硬盘保持挂载 |

**macOS**：当前版本暂未启用系统托盘（设置页中不显示托盘切换选项），关闭主窗口时将**优雅退出**——安全停止后台任务并退出 TelePull；已下载分片保留，下次启动可断点续传。

#### 隐私密码锁（自定义密码自动启用启动保护）

- **初始状态（全自动免密）**：桌面版首次启动时会自动生成一个随机高熵密码并完成初始化，同时开启桌面免密登录（通过一次性票据签发会话），方便个人电脑即开即用。注意该随机密码并不展示给你，**你日常无需输入它**。
- **启用启动密码锁**：如果与他人共用电脑、或希望防止他人趁你不在时打开窗口查看 Telegram 频道与下载记录，请进入 **「系统设置 → 安全 → 管理员密码与登录会话」**：
  1. 免密自动登录模式下**无需输入旧密码**：页面会提示「当前处于桌面免密自动登录模式」，直接填写并确认你的**自定义新密码**，点击「设置密码并启用启动密码锁」提交即可。
  2. 设置成功后，系统会自动关闭 `desktop_auto_login` 免密开关并让所有旧会话失效（需重新登录一次）。
  3. 此后每次启动 TelePull 或唤醒登录页时，都会进入**密码锁界面**，必须输入你设置的自定义密码才能进入管理台。
  4. 设置自定义密码后，修改密码需照常输入「当前密码 + 新密码」。
- **忘记自定义密码**：先完全退出 TelePull（含托盘退出），然后使用随程序状态/CLI 提供的重置方式（或参考 `tg-fnos-dl reset-password` 命令，传入桌面状态目录作为数据目录执行）重置密码。重置前请备份状态目录。

### 4.4 FFmpeg 可选增强（封面预览、完整性检查与转码）

TelePull 的视频下载、`.nfo` 生成与 `tdl` 引擎本身**不依赖 FFmpeg**；安装 FFmpeg 后可解锁以下增强体验：

- **视频封面预览**：为本地视频自动截取封面帧并缓存，用于队列封面、媒体库海报与九宫格预览；
- **完整性检查**：检测已下载视频文件编码与容器是否完整、可解码；
- **视频转码**：支持 Remux 封装转换、H.264 / HEVC 转码以兼容电视、手机或媒体服务器播放。

**桌面版自动识别方式（任选其一，安装/放置后重启一次 TelePull 生效）：**

1. **放入程序同级 `bin/` 目录（便携免安装，推荐）**：
   - **Windows**：在 `TelePull.exe` 所在目录的 `bin\` 子文件夹中放入 `ffmpeg.exe`（即与 `tdl.exe` 放在同一 `bin` 目录），完整路径类似 `D:\Apps\TelePull\bin\ffmpeg.exe`。
   - **macOS**：放入 `TelePull.app/Contents/Resources/bin/ffmpeg`（也可放在应用同级 `bin/` 目录并确保有可执行权限 `chmod +x ffmpeg`）。
2. **通过系统包管理器全局安装（自动进入 `PATH` 被识别）**：
   - **Windows（PowerShell）**：
     ```powershell
     winget install Gyan.FFmpeg
     ```
     安装完成后**重新启动 TelePull**（让进程继承新的 `PATH` 环境变量），也可将 FFmpeg `bin` 目录加入系统环境变量 Path。
   - **macOS（终端，需已安装 Homebrew）**：
     ```bash
     brew install ffmpeg
     ```
     无论 Homebrew 安装在 `/opt/homebrew/bin`（Apple Silicon）还是 `/usr/local/bin`（Intel），桌面版均会自动探测识别。

> 验证方式：重启 TelePull 后进入「系统设置」或「媒体库」触发一次完整性检查 / 截帧操作，若封面成功生成即代表 FFmpeg 已被识别；未安装时仅跳过截帧封面，下载功能不受影响。

---

## 5. 代理配置与扫码登录 Telegram

1. **配置代理**：进入 **「账号与连接 → 网络与代理」**：
   - 标准版（`full`）选择 **内置代理**，粘贴节点链接（VLESS / VMess / Trojan / SS / Hysteria2 / AnyTLS 等）、Base64 订阅或 Mihomo / Clash YAML 订阅，点击「测试连通性」与「代理测速」后保存；
   - 轻量版（`lite`）或已开系统代理的用户选择 **外部代理**，填写如 `http://127.0.0.1:7890` 或 `socks5://127.0.0.1:1080`（端口以你本机代理软件为准）。
2. **扫码登录 Telegram**：进入 **「账号与连接 → Telegram 账号」** 点击「二维码登录」，用手机 Telegram「设置 → 设备 → 连接桌面设备」扫码（开启两步验证需输入 2FA 密码），也可使用手机号验证码或导入 Telegram Desktop `tdata`。
   - `tdata` 常见位置参考：
     - Windows：`%APPDATA%\Telegram Desktop\tdata`（便携版通常在解压目录的 `tdata`）
     - macOS：`~/Library/Application Support/Telegram Desktop/tdata`
3. 登录成功后即可添加订阅源、设置 `#标签` 分类路由规则，或将网盘 / Emby / Jellyfin 的扫描刷新联动配上。

---

## 6. 日常维护、备份与常见问题

### 6.1 升级与备份

- **升级桌面版**：先通过托盘菜单 **「退出 TelePull」** 完全退出旧版本，然后用新版 zip 解压覆盖原程序文件夹（或重新解压到新目录），或将新版 `TelePull.app` 拖入 `Applications` 覆盖。
  - Windows 覆盖时若 `bin\` 内有 `sing-box.exe` 残留而新版为 `lite` 版，建议直接全新解压文件夹，避免新旧二进制混用。
- **数据目录不受影响**：程序本体与状态目录分离，升级只替换程序文件，`%APPDATA%\TelePull`（Windows）或 `~/Library/Application Support/TelePull`（macOS）中的数据库、会话和配置原样保留。
- **迁移电脑**：完全退出 TelePull 后，将上述状态目录完整复制到新电脑对应路径，再启动新版桌面程序即可恢复 Telegram 登录会话与全部配置。

### 6.2 常见问题速查

| 现象 | 排查与解决办法 |
| --- | --- |
| 双击 `TelePull.exe` 没反应或一闪而过 | 确认是否**完整解压了整个 zip**；检查 `bin\tdl.exe` 是否被杀毒软件隔离（请从官方 Release 下载并核对 SHA-256）；查看 `%APPDATA%\TelePull\logs\app.log` |
| Windows 提示缺少 WebView2 或首次运行下载运行库失败 | 打包时使用了 `-webview2 download` 引导模式，若网络受限无法自动下载，可手动从微软官网安装「WebView2 Runtime 常青版」后重试 |
| 想保存视频到移动硬盘提示无权限 / 路径不可选 | 未授权该目录。点击 **「选择本地文件夹…」** 在系统对话框中重新选中移动硬盘里的目标目录完成授权（拔插硬盘后盘符变化也需重新授权） |
| 关闭窗口后找不到界面了 | Windows 托盘可用时，点击通知区域的 TelePull 图标恢复窗口。macOS 或选择「直接退出」后，请重新启动应用。 |
| 下载速度变慢或 Telegram 连不上 | 检查「网络与代理」是否配置正确并测速通过；笔记本休眠会中断网络连接，合盖挂机前请在系统电源设置中关闭睡眠 |
| macOS 提示「TelePull.app 已损坏，无法打开」 | 在终端执行 `xattr -cr /Applications/TelePull.app` 清除下载隔离属性后重试 |

---

## 7. 从源码构建桌面版

仓库内置一键构建脚本 [`scripts/build_desktop.py`](../scripts/build_desktop.py)，仅依赖 **Python 3.9+ 标准库**。流程为：安装并构建前端（`npm ci` + `typecheck` + `build`）→ 调用 `wails build` → 下载并强校验目标平台 `tdl` 与 `sing-box` 官方发行包的 SHA-256 和 PE / Mach-O 架构头 → 组装发行包并输出 SHA-256。

### 7.1 构建环境准备

| 依赖 | 版本 / 安装说明 |
| --- | --- |
| **Python** | `3.9+`（仅标准库） |
| **Go** | `1.22+`（需设置好 GOPATH） |
| **Node.js + npm** | `20+` |
| **Wails CLI** | `v2.12.0`：`go install github.com/wailsapp/wails/v2/cmd/wails@v2.12.0`（脚本会自动在 PATH、`GOPATH/bin`、`~/go/bin` 查找） |
| **系统原生编译依赖** | Windows：自带 MSVC / WebView2 支持环境；macOS：需安装 Xcode Command Line Tools（`xcode-select --install`），生成 `.dmg` 依赖系统自带 `hdiutil` |

> 桌面端 `cmd/desktop` 使用 CGO 链接系统原生窗口库，**应在目标操作系统本机编译对应桌面包**（Wails 不支持像纯 Go 后端那样无限制跨 OS 交叉编译 GUI）。在 Linux 上若指定 `--platform` 且加 `--skip-wails` 只能组装已有产物；macOS 产物在非 macOS 宿主无 `hdiutil` 时会退化为 `.app.zip`。

### 7.2 一键构建命令

在本仓库根目录执行：

```bash
# 自动识别当前宿主系统与 CPU 架构，同时构建 full 与 lite 两个变体
python scripts/build_desktop.py --platform auto --variant all
```

常用变体与进阶示例：

```bash
# 指定构建某个平台（可选：windows-amd64 / windows-arm64 / darwin-arm64 / darwin-amd64）
python scripts/build_desktop.py --platform windows-amd64 --variant full

# 指定版本号；仅构建轻量版（不含 sing-box）
python scripts/build_desktop.py --platform darwin-arm64 --variant lite --version 2.6.0

# Windows 额外产出 NSIS 安装器（TelePull-<version>-windows-amd64-setup.exe）
python scripts/build_desktop.py --platform windows-amd64 --variant full --nsis

# 跳过前端重建 / 跳过 wails build 仅重新打包（调试用）
python scripts/build_desktop.py --platform auto --variant all --skip-frontend
python scripts/build_desktop.py --platform auto --variant all --skip-wails

# 离线构建（复用默认缓存 dist/tdl-cache/ 与 dist/proxy-cache/，不联网下载）
python scripts/build_desktop.py --platform auto --variant full --offline
```

其他可选参数：`--tdl-cache-dir`、`--cache-dir`（别名 `--proxy-cache-dir`）自定义第三方二进制缓存位置；`--version` 支持 `2.6.0` 或 `2.6.0-beta.1` 格式。

### 7.3 构建产物与输出位置

所有产物输出在仓库根目录的 **`dist/`** 下（默认版本号如 `2.6.0`，完整版无后缀，轻量版带 `-lite`）：

- **Windows**：
  - `TelePull-<version>-windows-amd64.zip` / `TelePull-<version>-windows-arm64.zip`（便携包，内含 `TelePull.exe`、`bin/` 运行时二进制、`THIRD_PARTY_LICENSES/`）
  - 轻量版：`TelePull-<version>-windows-amd64-lite.zip` 等
  - 可选 NSIS 安装器：`TelePull-<version>-windows-amd64-setup.exe`（需加 `--nsis`）
- **macOS**：
  - `TelePull-<version>-macos-arm64.dmg` / `TelePull-<version>-macos-amd64.dmg`（`UDZO` 压缩映像，内置 `Applications` 拖拽快捷方式，内置 `Contents/Resources/bin/` 运行时二进制）
  - 轻量版：`TelePull-<version>-macos-arm64-lite.dmg` 等
- **校验清单**：`dist/SHA256SUMS-desktop.txt`（自动合并更新各产物的 SHA-256）。

#### 签名与公证（可选）

- Windows 本地未签名构建仅供个人使用与测试。
- macOS 若已配置开发者证书，可在运行打包脚本前设置环境变量 `APPLE_CODESIGN_IDENTITY`（证书名称或哈希），脚本会自动对组装好 `bin/` 的 `TelePull.app` 执行 `codesign --force --deep --options runtime --sign <identity>` 深度签名，然后再打包 `.dmg`；如需公开免提示分发，还请自行使用 Apple `notarytool` 完成公证并 `stapler` 装订票据。

---

## 相关文档

- [README 与全平台快速上手](../README.md)
- [Docker 通用部署指南](docker-guide.md)（`ghcr.io` 双架构容器部署）
- [群晖 Synology DSM 7 安装与使用指南](synology-dsm7-guide.md)
- [发布版本与校验](releases.md)
- 第三方组件许可：桌面标准包附带未经修改的 `iyear/tdl v0.20.4`（GNU AGPL v3）与 `SagerNet/sing-box v1.14.11`（GNU GPL v3 or later），包内已包含 `THIRD_PARTY_LICENSES` 完整声明，对外再分发时请一并保留并遵守[根目录 README 的第三方开源许可说明](../README.md#第三方开源许可)。
