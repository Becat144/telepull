# 群晖 DSM 7 原生安装包 (.spk) 与使用文档设计说明

- **日期**：2026-12-24
- **版本**：v2.0.0-0001
- **目标系统**：Synology DSM 7.0 / 7.1 / 7.2 及以上（`os_min_ver="7.0-40000"`）
- **目标架构**：`x86_64`（Intel/AMD 64 位全系平台）与 `arm64`（ARMv8/AArch64 全系平台）

---

## 1. 背景与目标

现有仓库已实现基于 Go 单二进制（内嵌 Vue 3 管理台）+ 固定版本 `iyear/tdl v0.20.4` 的飞牛 NAS 原生安装包（`.fpk`）。用户希望在不依赖 Docker / Container Manager 的前提下，生成可直接通过群晖 DSM **「套件中心 → 手动安装」** 向导式部署的原生 `.spk` 安装包，并提供完整的群晖使用与运维文档。

核心约束：
1. **保持飞牛 100% 兼容**：不破坏任何现有 `fpk/` 构建脚本、Go 安全约束或单元测试。
2. **遵循 DSM 7 非 `root` 安全规范**：采用 `run-as: package` 与专属系统内部账号 `sc-tg-syno-dl`，无需 SSH 提权即可完成安装、共享文件夹创建/授权、启停与卸载。
3. **跨平台离线可复现构建**：仅使用 Python 3.9+ 标准库、Go 与 Node/npm，在 Windows 与 Linux 构建机上无需 `pkgscripts-ng` 或 Docker 即可直接生成符合群晖规范的双架构 `.spk`。

---

## 2. 架构与目录设计

在仓库根目录新增与 `fpk/` 并列的 `spk/` 目录及对应构建脚本、测试与群晖文档：

```text
spk/
├── INFO                         # 群晖套件元数据（INI key="value"，打包时写入目标 arch 与 version）
├── PACKAGE_ICON.PNG             # 套件中心 64×64 图标（8-bit RGBA PNG）
├── PACKAGE_ICON_256.PNG         # 套件中心 256×256 高清图标（8-bit RGBA PNG）
├── LICENSE                      # 安装许可摘要与 AGPL v3 第三方说明（向导展示）
├── conf/
│   ├── privilege                # DSM 7 权限声明：run-as=package, username=sc-tg-syno-dl
│   ├── resource                 # 声明式资源：data-share 默认共享目录授权 + port-config 防火墙端口
│   └── tg-syno-dl.sc            # 防火墙与端口转发协议定义（TCP 18880，随 package.tgz 部署至 target/conf/）
├── WIZARD_UIFILES/
│   └── install_uifile           # DSM 7 安装向导 JSON（管理员初始密码、默认共享文件夹名、可选无鉴权代理）
├── scripts/
│   ├── preinst                  # 安装前参数校验（密码长度与非空、共享目录名合法性、代理格式）
│   ├── postinst                 # 写入一次性 0600 init.json 与 share.conf 到 $SYNOPKG_PKGVAR/state
│   ├── preuninst                # 卸载前确保服务平滑停止
│   ├── postuninst               # 卸载回调（共享文件夹内已归档视频永不自动删除）
│   ├── preupgrade               # 升级前平滑停服并校验状态目录保留
│   ├── postupgrade              # 升级后恢复配置
│   └── start-stop-status        # 启停、状态探测、可写共享目录动态发现与进程组守护
└── app/                         # 打入内层 package.tgz（安装至 /var/packages/tg-syno-dl/target/）
    ├── bin/                     # 构建时注入 tg-fnos-dl 与 tdl 二进制（0755）
    ├── conf/
    │   └── tg-syno-dl.sc        # 供 conf/resource port-config 引用
    ├── THIRD_PARTY_LICENSES/    # 随包安装的 tdl-LICENSE 与 NOTICE.txt
    └── ui/
        ├── config               # DSM 主菜单/桌面快捷方式定义（打开 TCP 18880 Web 管理台）
        └── images/              # icon_16/24/32/48/64/72/256.png 多分辨率桌面图标
```

配套构建与文档文件：
- `scripts/build_spk.py`、`scripts/build-spk.ps1`、`scripts/build-spk.sh`：双架构 `.spk` 构建器。
- `cmd/server/spk_test.go`：对 `spk/` 清单、JSON、Bash 脚本语法/LF、向导参数注入转义、`ConsumeInit` 联动进行自动化测试。
- `docs/synology-dsm7-guide.md`：群晖 DSM 7 完整安装、共享目录授权、反向代理 HTTPS、媒体库联动与运维手册。

---

## 3. 核心机制详细设计

### 3.1 `.spk` 归档格式与硬件平台映射

1. **双层归档规范**：
   - 内层 `package.tgz`：gzip 压缩 tar（`tar.gz`），包含 `bin/tg-fnos-dl`、`bin/tdl`、`conf/tg-syno-dl.sc`、`ui/`、`THIRD_PARTY_LICENSES/`，强制规范化 UID/GID 为 `0` 且 `bin/*` 权限为 `0755`。
   - 外层 `.spk`：**未压缩 POSIX tar（USTAR/PAX 兼容，不套 gzip）**，且 **`INFO` 必须作为第一个归档条目**，随后依次写入 `PACKAGE_ICON.PNG`、`PACKAGE_ICON_256.PNG`、`LICENSE`、`WIZARD_UIFILES/`、`conf/`、`scripts/`、`package.tgz`，其中 `scripts/*` 强制 `0755`。
   - `INFO` 中自动写入内层 `package.tgz` 的 MD5 `checksum="<md5>"`。
2. **平台代号全覆盖**：
   - `x86_64` 包（`tg-syno-dl-2.0.0-x86_64.spk`）：`arch="x86_64 apollolake avoton braswell broadwell broadwellnk broadwellnkv2 broadwellntbap bromolow cedarview coffeelake denverton epyc7002 geminilake geminilakenk grantley icelaked kvmx64 purley r1000 r1000nk skylaked v1000 v1000nk"`
   - `arm64` 包（`tg-syno-dl-2.0.0-arm64.spk`）：`arch="aarch64 armv8 armada37xx rtd1296 rtd1619 rtd1619b"`

### 3.2 安装向导与初始化凭据流

`WIZARD_UIFILES/install_uifile` 提供 1 页简洁向导：
1. `wizard_admin_password`（`password`，必填，UTF-8 1~72 字节，非纯空白）：首次安装时生成 `$SYNOPKG_PKGVAR/state/init.json`（权限 `0600`），服务首次启动通过 `ConsumeInit` 哈希入库后立即删除明文；升级或已有管理员时不会覆盖原密码。
2. `wizard_download_share`（`textfield`，必填，默认 `tg-downloads`，仅限合法共享目录名 `^[A-Za-z0-9._-]{1,32}$` 且禁止 `homes`、`web`、`docker` 等敏感系统名或路径分隔符）：
   - 通过 `conf/resource` 的 `data-share`：
     ```json
     {
       "data-share": {
         "shares": [
           {
             "name": "{{wizard_download_share}}",
             "permission": { "rw": ["sc-tg-syno-dl"] }
           }
         ]
       },
       "port-config": {
         "protocol-file": "conf/tg-syno-dl.sc"
       }
     }
     ```
     DSM 7 在安装/首次启动时自动创建该共享文件夹（若已存在则不破坏原有内容，仅补充 `sc-tg-syno-dl` 读写 ACL），并将名称记录至 `$SYNOPKG_PKGVAR/state/default_share`。
3. `wizard_proxy_url`（`textfield`，选填）：支持 `socks5://host:port` 或 `http(s)://host:port` 无凭据代理；带账号密码的代理引导用户在启动后进入 Web 管理台加密保存。

### 3.3 多共享文件夹动态发现（`start-stop-status`）

群晖不会向第三方套件注入 `TRIM_DATA_SHARE_PATHS`。`start-stop-status` 在 `start` 阶段按以下顺序构建 `TRIM_DATA_SHARE_PATHS`：
1. **首位默认共享目录**：读取 `default_share`（默认 `tg-downloads`），在 `/volume*`（如 `/volume1/tg-downloads`、`/volume2/tg-downloads`）中定位实际挂载路径且确认可读写，置于首位作为 `DefaultTarget`。
2. **自动发现管理员额外授权的共享目录**：遍历 `/volume[0-9]*/*`、`/volumeUSB[0-9]*/*`、`/volumeSATA[0-9]*/*` 下的一级子目录：
   - 排除 `@*`（如 `@appstore`、`@appdata`、`@eaDir`、`@tmp`）、`#recycle`、`#snapshot`、`lost+found`、`aquota.*`、`homes`、`home`；
   - 仅保留常规目录（非软链越界）且当前 `sc-tg-syno-dl` 套件用户同时具备 **读、写、执行（`-r -w -x`）** 权限的目录，去重后追加到 `TRIM_DATA_SHARE_PATHS`。
3. **高级自定义覆盖**：若 `$SYNOPKG_PKGVAR/state/service.env` 中定义了 `EXTRA_SHARE_PATHS` 或 `SERVICE_PORT`，支持安全读取扩展。

这样管理员在群晖 **「控制面板 → 共享文件夹 → 选中 `video` → 编辑 → 权限 → 系统内部帐号 → 勾选 `sc-tg-syno-dl` 可读写」** 并重启套件后，管理台的目录浏览器即可直接看到并写入 `/volume1/video`。

### 3.4 Go 后端群晖兼容增强

1. **群晖 FFmpeg 自动发现（`internal/config/path.go`）**：
   在 `DiscoverFFmpeg` 候选列表补充群晖 DSM 7 官方套件与 SynoCommunity FFmpeg 常见安装位置：
   - `/var/packages/ffmpeg7/target/bin/ffmpeg`
   - `/var/packages/ffmpeg6/target/bin/ffmpeg`
   - `/var/packages/ffmpeg/target/bin/ffmpeg`
   - `/var/packages/VideoStation/target/bin/ffmpeg`
   - `/var/packages/CodecPack/target/pack/bin/ffmpeg`
2. **DSM 7 SynoACL 私有目录兼容（`internal/config/config.go`、`internal/engine/tdl/adapter.go`）**：
   - 群晖套件运行在 `$SYNOPKG_PKGVAR/state`（经 `realpath -e` 解析真实路径）。
   - 新增环境变量开关 `SYNO_ACL_TOLERANT=1`（默认关闭，飞牛与所有现有单测保持严格 `0700`/`0600` 校验不变）：
     - 当开启 `SYNO_ACL_TOLERANT=1` 时，若群晖存储卷启用了强制 Windows/SynoACL 继承，导致 `os.Chmod` 返回 `EPERM` 或 `stat()` 返回受 ACL 掩码影响的权限位，只要校验文件/目录为常规节点（非软链）且 **属主 UID 严格等于当前进程有效 UID（`os.Geteuid()`，即 `sc-tg-syno-dl` 专用账号）**，即视为安全私有节点放行；
     - `tdl` 适配器对 `.tdl/log` 临时设为 `0500` / 恢复 `0700` 时，在 `SYNO_ACL_TOLERANT=1` 下若遇到 `EPERM` 则降级跳过 `chmod` 而不中断 `tdl` 调用。

---

## 4. 错误处理与安全边界

- **向导错误反馈**：`preinst` / `postinst` / `start-stop-status` 检测到非法输入或启动超时时，向群晖 `$SYNOPKG_TEMP_LOGFILE` 写入清晰中文提示（绝不打印密码或代理凭据），使套件中心弹窗直接告知用户原因。
- **进程组隔离与平滑停服**：复用 `setsid` + `flock` + `/proc/<pid>/cmdline` 身份核验，停止服务时先发 `SIGTERM` 等待最多 15 秒完成 SQLite WAL checkpoint，超时后清理整个进程组，防止孤儿 `tdl` 残留。
- **卸载数据保护**：卸载套件时仅清理套件自身进程与状态（按 DSM 卸载机制处理 `@appdata`），绝不触碰任何共享文件夹中已下载归档的视频、封面与 `.nfo`。

---

## 5. 测试与验收标准

1. **单元测试与集成测试**：
   - `go test -v -count=1 ./...` 与 `go vet ./...` 全部通过；
   - 新增 `cmd/server/spk_test.go` 验证：`INFO` 字段与版本一致性、`conf/privilege` / `conf/resource` / `ui/config` / `WIZARD_UIFILES/install_uifile` JSON 结构、全部 `spk/scripts/*` LF 换行符与 Bash 语法、Git Bash 实测 `preinst` + `postinst` 特殊字符密码转义与 `ConsumeInit` 一次性消费。
2. **安装包产物校验**：
   - 运行 `scripts/build_spk.py --arch all` 成功生成：
     - `dist/tg-syno-dl-2.0.0-x86_64.spk`
     - `dist/tg-syno-dl-2.0.0-arm64.spk`
   - 校验外层为非压缩 tar、`INFO` 位于首个 tar 条目、`checksum` 与 `package.tgz` MD5 一致、`scripts/*` 与内层 `bin/tg-fnos-dl`、`bin/tdl` 权限均为 `0755`，且第三方 AGPL v3 许可证齐全。
3. **文档交付**：
   - `docs/synology-dsm7-guide.md` 提供从机型选包、手动安装、共享目录赋权、群晖反向代理 HTTPS（含 WebSocket）、Telegram 扫码与规则配置到 SSH 排障的完整闭环指南，并在 `README.md` 增加导航入口。
