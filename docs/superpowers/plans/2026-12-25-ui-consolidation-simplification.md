# 全站信息架构整合与设置简化实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 将 Web 管理台从 12 项碎导航整合为 2 组 6 项导航 + 场景化页内分段，并全面落位「常用极简 + 高级折叠」与重复入口去重，零功能丢失且 100% 兼容旧路由与后端 API。

**Architecture:** 保留 Go 后端接口不变，按领域拆出 `PageTabs.vue`（统一 Apple 分段标签栏）与 `TasksHub.vue`、`SourcesHub.vue`、`RoutingPage.vue`、`ConnectHub.vue` 四个容器壳，瘦身 `Settings.vue`、`Sources.vue`、`RoutingRules.vue`、`Account.vue`、`ProxyExternal.vue`、`GoogleDrive.vue`、`Notifications.vue`、`Logs.vue`，删除未使用的 `Categories.vue`。

**Tech Stack:** Vue 3 (`<script setup lang="ts">`), Vue Router 4, TypeScript, Vite 5, Lucide Icons, Apple Fluid CSS Design System (`web/src/style.css`), Go embedded SPA (`internal/server/embed.go`).

---

## 文件职责映射

- **Create**:
  - `web/src/PageTabs.vue` — 可复用 Apple 分段式路由标签栏（支持图标、数量角标、在线状态圆点）
  - `web/src/TasksHub.vue` — 「下载与文件」容器（`进行中` / `已完成` / `归档查缺`）
  - `web/src/SourcesHub.vue` — 「订阅与扫描」容器（`订阅源` / `历史扫描`）
  - `web/src/RoutingPage.vue` — 「分类与路由」独立页面（承接全局 `#标签` 路由保存与整理）
  - `web/src/ConnectHub.vue` — 「连接配置」容器（`Telegram 账号` / `网络与代理` / `网盘直传`）
- **Modify**:
  - `web/src/router.ts` — 6 项导航元数据、子分段路由、全部旧路由兼容重定向
  - `web/src/App.vue` — 侧边栏前缀高亮、状态圆点、顶栏与双通道提示深链更新
  - `web/src/Dashboard.vue` — KPI 卡片与健康胶囊更新至新路由
  - `web/src/Layout.vue` — 支持 `hideTemplate` / `collapseTemplate` 以便将文件名模板按需折叠
  - `web/src/Queue.vue` — 支持 `embedded` + `mode` (`active` / `history`)，按分段收敛页头按钮与状态映射
  - `web/src/FileIndex.vue` — 支持 `embedded` 模式，对齐 `TasksHub` 外框与操作栏
  - `web/src/Sources.vue` — 支持 `embedded` 模式，订阅编辑抽屉按 3 层瘦身
  - `web/src/Scans.vue` — 支持 `embedded` 模式，兼容 `?source=` 自动打开新建扫描抽屉
  - `web/src/RoutingRules.vue` — 接收策略卡片化、规则卡片 7→3 瘦身、兜底/多命中摘要折叠
  - `web/src/Account.vue` — 去重并发档位，保留画像与双通道，修正代理跳转路径
  - `web/src/ProxyExternal.vue` — 认证字段默认折叠（已有认证时自动展开）
  - `web/src/GoogleDrive.vue` — 调整为账号分配优先、缓存参数折叠并显示摘要
  - `web/src/Settings.vue` — 精简为 4 分段系统设置（下载与归档 / 通知与联动 / 安全与快捷指令 / 运行日志），下载页实现三档预设卡片 + 双高级折叠区
  - `web/src/Notifications.vue` — 开关驱动精简，汇总窗口与密钥保留折叠
  - `web/src/Logs.vue` — 支持 `embedded` 模式融入系统设置
  - `web/src/QuickDownload.vue` — 增加跳转快捷指令令牌配置入口
  - `web/src/OnboardingWizard.vue` — 第 3 步默认折叠文件名模板
  - `web/src/style.css` — 补充 `.tabs a` 分段链接样式、`aside nav a.nav-active`、预设卡片与高级折叠摘要胶囊样式
- **Delete**:
  - `web/src/Categories.vue` — 已废弃且无引用组件

---

### Task 1: 新增 `PageTabs.vue`、更新样式与 6 项侧边栏路由基础设施

**Files:**
- Create: `web/src/PageTabs.vue`
- Modify: `web/src/router.ts`
- Modify: `web/src/App.vue`
- Modify: `web/src/Dashboard.vue`
- Modify: `web/src/style.css`

- [ ] **Step 1**: 创建 `web/src/PageTabs.vue`，渲染 `<nav class="tabs page-tabs">` 与 `<RouterLink>` 项（支持 `icon`、`count`、`dot`、`exact` 匹配）。
- [ ] **Step 2**: 在 `web/src/style.css` 中扩展：
  - `aside nav a.nav-active` 与 `aside nav a[aria-current]` 共享高亮样式；
  - `.tabs a` / `.tabs a.chosen` 与 `.tabs button` 保持一致的 Apple 分段控件质感；
  - 新增 `.disclosure-panel`、`.disclosure-summary`、`.preset-grid`、`.preset-card`、`.hub-head` 等紧凑样式并覆盖暗色主题与 `@media (max-width: 735px)`。
- [ ] **Step 3**: 更新 `web/src/router.ts`：定义 2 组 6 项 `navGroups` / `navigation`（含 `prefix` 字段），注册全部子路由与旧路径兼容重定向。
- [ ] **Step 4**: 更新 `web/src/App.vue` 与 `web/src/Dashboard.vue` 中的导航激活判断、在线圆点、管理员菜单、双通道提示与健康胶囊链接。

### Task 2: 整合媒体工作台（下载与文件 / 订阅与扫描 / 分类与路由）

**Files:**
- Create: `web/src/TasksHub.vue`, `web/src/SourcesHub.vue`, `web/src/RoutingPage.vue`
- Modify: `web/src/Queue.vue`, `web/src/FileIndex.vue`, `web/src/Sources.vue`, `web/src/Scans.vue`, `web/src/RoutingRules.vue`, `web/src/Layout.vue`
- Delete: `web/src/Categories.vue`

- [ ] **Step 1**: 增强 `Layout.vue` 支持 `hideTemplate` 与 `collapseTemplate` 两个可选布尔属性。
- [ ] **Step 2**: 改造 `Queue.vue` 与 `FileIndex.vue` 支持 `embedded` 模式，并创建 `TasksHub.vue` 统一承接 `进行中` / `已完成` / `归档查缺` 三个路由分段及页头上下文操作。
- [ ] **Step 3**: 改造 `Sources.vue`（抽屉 3 层瘦身 + `embedded`）与 `Scans.vue`（`embedded`），并创建 `SourcesHub.vue` 统一承接 `订阅源` / `历史扫描`。
- [ ] **Step 4**: 重构 `RoutingRules.vue`（双选接收策略卡片、3 字段规则卡片 + 高级摘要折叠、兜底与多命中摘要折叠），创建 `RoutingPage.vue`，删除未使用的 `Categories.vue`。

### Task 3: 整合连接配置与系统设置分层

**Files:**
- Create: `web/src/ConnectHub.vue`
- Modify: `web/src/Account.vue`, `web/src/ProxyExternal.vue`, `web/src/GoogleDrive.vue`, `web/src/Settings.vue`, `web/src/Notifications.vue`, `web/src/Logs.vue`, `web/src/QuickDownload.vue`, `web/src/OnboardingWizard.vue`

- [ ] **Step 1**: 精简 `Account.vue`（去重并发档位改快捷链接、代理跳转 `/connect/proxy`）、`ProxyExternal.vue`（折叠可选认证信息）、`GoogleDrive.vue`（账号分配前置、缓存上限折叠带摘要），并创建 `ConnectHub.vue`。
- [ ] **Step 2**: 重构 `Settings.vue` 为 4 分段系统设置中心：
  - `下载与归档`：三档可视化速度卡片 + 目录 + 归档布局在主卡片；「高级下载与自愈参数」和「全局基础过滤规则」作为带实时摘要胶囊的两个折叠区；展示未保存变更提醒。
  - `通知与联动`：精简 `Notifications.vue` 为总开关主导 + 高级选项折叠。
  - `安全与快捷指令`：快捷下载令牌 + 管理员密码置顶；飞牛内嵌可信来源折叠带计数摘要。
  - `运行日志`：`Logs.vue` 支持 `embedded` 无缝嵌入。
- [ ] **Step 3**: 更新 `QuickDownload.vue`（直达快捷指令令牌配置链接）与 `OnboardingWizard.vue`（第 3 步折叠文件名模板）。

### Task 4: 编译、测试与真实浏览器逐页验收

- [ ] **Step 1**: 运行 `npm --prefix web run typecheck` 与 `npm --prefix web run build`，确认 0 TypeScript 错误且 Vite 打包通过。
- [ ] **Step 2**: 运行 `go test -count=1 ./...` 与 `go vet ./...`，确认全部 Go 单测与静态检查通过。
- [ ] **Step 3**: 在本地 Mock 模式下启动服务（`ENGINE_MODE=mock`），使用浏览器检查 6 项主导航、全部子分段、旧路由重定向、折叠区展开、明暗主题与窄屏布局，确认无控制台错误与视觉错位。
- [ ] **Step 4**: 清理任何临时测试数据，核查 `git status` 与 `git diff --stat`，给出简洁完整的变更汇总。
