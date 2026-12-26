import { createRouter, createWebHistory } from 'vue-router'
import {
  ListVideo, HardDrive, ArrowDownToLine, GitBranch, LayoutDashboard, Plug, Radio, SlidersHorizontal,
} from 'lucide-vue-next'
import { appBase } from './api'
import Dashboard from './Dashboard.vue'
import TasksHub from './TasksHub.vue'
import SourcesHub from './SourcesHub.vue'
import RoutingPage from './RoutingPage.vue'
import ConnectHub from './ConnectHub.vue'
import Settings from './Settings.vue'

export interface NavItem {
  path: string
  prefix: string
  name: string
  icon: unknown
  group: 'work' | 'system'
}

export const navGroups = [
  { key: 'work' as const, label: '媒体工作台' },
  { key: 'system' as const, label: '连接与设置' },
]

export const navigation: NavItem[] = [
  { path: '/dashboard', prefix: '/dashboard', name: '总览', icon: LayoutDashboard, group: 'work' },
  { path: '/all-tasks', prefix: '/all-tasks', name: '统一队列', icon: ListVideo, group: 'work' },
  { path: '/tasks', prefix: '/tasks', name: '下载与文件', icon: ArrowDownToLine, group: 'work' },
  { path: '/sources', prefix: '/sources', name: '订阅与扫描', icon: Radio, group: 'work' },
  { path: '/routing', prefix: '/routing', name: '分类与路由', icon: GitBranch, group: 'work' },

  { path: '/storage', prefix: '/storage', name: '存储管理', icon: HardDrive, group: 'system' },
  { path: '/connect/account', prefix: '/connect', name: '连接配置', icon: Plug, group: 'system' },
  { path: '/settings/download', prefix: '/settings', name: '系统设置', icon: SlidersHorizontal, group: 'system' },
]

export const router = createRouter({
  history: createWebHistory(appBase),
  routes: [
    { path: '/all-tasks', name: '统一队列', component: () => import('./AllTasks.vue'), meta: { hub: 'all-tasks', groupTitle: '统一队列' } },
    { path: '/storage', name: '存储管理', component: () => import('./StorageHub.vue'), meta: { hub: 'storage', groupTitle: '存储管理' } },
    {
      path: '/dashboard',
      name: '总览',
      component: Dashboard,
      meta: { hub: 'dashboard', groupTitle: '总览' },
    },

    // 下载与文件（进行中 / 已完成 / 归档查缺）
    {
      path: '/tasks',
      name: '进行中',
      component: TasksHub,
      props: { tab: 'active' },
      meta: { hub: 'tasks', groupTitle: '下载与文件' },
    },
    {
      path: '/tasks/history',
      name: '已完成',
      component: TasksHub,
      props: { tab: 'history' },
      meta: { hub: 'tasks', groupTitle: '下载与文件' },
    },
    {
      path: '/tasks/index',
      name: '归档查缺',
      component: TasksHub,
      props: { tab: 'index' },
      meta: { hub: 'tasks', groupTitle: '下载与文件' },
    },
    {
      path: '/tasks/library',
      name: '媒体库',
      component: TasksHub,
      props: { tab: 'library' },
      meta: { hub: 'tasks', groupTitle: '下载与文件' },
    },

    // 订阅与扫描（订阅源 / 历史扫描）
    {
      path: '/sources',
      name: '订阅源',
      component: SourcesHub,
      props: { tab: 'sources' },
      meta: { hub: 'sources', groupTitle: '订阅与扫描' },
    },
    {
      path: '/sources/scans',
      name: '历史扫描',
      component: SourcesHub,
      props: { tab: 'scans' },
      meta: { hub: 'sources', groupTitle: '订阅与扫描' },
    },
    {
      path: '/sources/catalog',
      name: '资源浏览',
      component: SourcesHub,
      props: { tab: 'catalog' },
      meta: { hub: 'sources', groupTitle: '订阅与扫描' },
    },
    {
      path: '/sources/skips',
      name: '已跳过',
      component: SourcesHub,
      props: { tab: 'skips' },
      meta: { hub: 'sources', groupTitle: '订阅与扫描' },
    },

    // 分类与路由
    {
      path: '/routing',
      name: '分类与路由',
      component: RoutingPage,
      meta: { hub: 'routing', groupTitle: '分类与路由' },
    },

    // 连接配置（Telegram 账号 / 网络与代理 / 网盘直传）
    {
      path: '/connect/account',
      name: 'Telegram 账号',
      component: ConnectHub,
      props: { tab: 'account' },
      meta: { hub: 'connect', groupTitle: '连接配置' },
    },
    {
      path: '/connect/proxy',
      name: '网络与代理',
      component: ConnectHub,
      props: { tab: 'proxy' },
      meta: { hub: 'connect', groupTitle: '连接配置' },
    },
    {
      path: '/connect/drive',
      name: '网盘直传',
      component: ConnectHub,
      props: { tab: 'drive' },
      meta: { hub: 'connect', groupTitle: '连接配置' },
    },

    // 系统设置（下载与归档 / 通知与联动 / 安全与快捷指令 / 运行日志）
    {
      path: '/settings/download',
      name: '下载与归档',
      component: Settings,
      props: { section: 'download' },
      meta: { hub: 'settings', groupTitle: '系统设置' },
    },
    {
      path: '/settings/notifications',
      name: '通知与联动',
      component: Settings,
      props: { section: 'notifications' },
      meta: { hub: 'settings', groupTitle: '系统设置' },
    },
    {
      path: '/settings/security',
      name: '安全与快捷指令',
      component: Settings,
      props: { section: 'security' },
      meta: { hub: 'settings', groupTitle: '系统设置' },
    },
    {
      path: '/settings/logs',
      name: '运行日志',
      component: Settings,
      props: { section: 'logs' },
      meta: { hub: 'settings', groupTitle: '系统设置' },
    },

    // 100% 旧路径兼容重定向
    { path: '/queue', redirect: to => ({ path: '/tasks', query: to.query }) },
    { path: '/scans', redirect: to => ({ path: '/sources/scans', query: to.query }) },
    { path: '/logs', redirect: '/settings/logs' },
    { path: '/connect', redirect: '/connect/account' },
    { path: '/settings/routing', redirect: '/routing' },
    { path: '/settings/index', redirect: '/tasks/index' },
    { path: '/settings/account', redirect: '/connect/account' },
    { path: '/settings/proxy', redirect: '/connect/proxy' },
    { path: '/settings/drive', redirect: '/connect/drive' },
    {
      path: '/settings',
      redirect: to => (to.query.tab === 'proxy' ? '/connect/proxy' : '/settings/download'),
    },
    { path: '/:pathMatch(.*)*', redirect: '/dashboard' },
  ],
  scrollBehavior: (_to, _from, saved) => saved || { top: 0 },
})

router.afterEach(route => {
  const page = String(route.name || '')
  const group = String(route.meta?.groupTitle || '')
  const label = group && group !== page ? `${page} · ${group}` : page
  document.title = (label ? label + ' · ' : '') + 'Telegram 视频下载器'
})
