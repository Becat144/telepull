import { createRouter, createWebHistory } from 'vue-router'
import {
  House, Download, SquarePlay, Compass, Radio, Tags, HardDrive, Cable, Settings2,
} from 'lucide-vue-next'
import { appBase } from './api'
import Dashboard from './Dashboard.vue'
const TasksHub = () => import('./TasksHub.vue')
const SourcesHub = () => import('./SourcesHub.vue')
const RoutingPage = () => import('./RoutingPage.vue')
const ConnectHub = () => import('./ConnectHub.vue')
const Settings = () => import('./Settings.vue')

export interface NavItem {
  path: string
  prefix: string
  name: string
  icon: unknown
  group: 'work' | 'system'
}

export const navGroups = [
  { key: 'work' as const, label: '日常使用' },
  { key: 'system' as const, label: '管理与设置' },
]

export const navigation: NavItem[] = [
  { path: '/dashboard', prefix: '/dashboard', name: '工作台', icon: House, group: 'work' },
  { path: '/tasks', prefix: '/tasks', name: '下载任务', icon: Download, group: 'work' },
  { path: '/tasks/library', prefix: '/tasks/library', name: '媒体库', icon: SquarePlay, group: 'work' },
  { path: '/sources/catalog', prefix: '/sources/catalog', name: '资源浏览', icon: Compass, group: 'work' },
  { path: '/sources', prefix: '/sources', name: '频道订阅', icon: Radio, group: 'work' },

  { path: '/routing', prefix: '/routing', name: '分类规则', icon: Tags, group: 'system' },
  { path: '/storage', prefix: '/storage', name: '存储管理', icon: HardDrive, group: 'system' },
  { path: '/connect/account', prefix: '/connect', name: '账号与连接', icon: Cable, group: 'system' },
  { path: '/settings/download', prefix: '/settings', name: '系统设置', icon: Settings2, group: 'system' },
]

// 侧栏高亮规则：媒体库与资源浏览独立高亮，避免与「下载任务」「频道订阅」双重选中。
export function isNavActive(item: NavItem, path: string): boolean {
  if (path === '/tasks/library' || path === '/library') return item.path === '/tasks/library'
  if (path === '/sources/catalog' || path === '/catalog') return item.path === '/sources/catalog'
  if (item.path === '/tasks') {
    return ['/tasks', '/tasks/history', '/tasks/index', '/all-tasks'].includes(path)
  }
  return path === item.prefix || path.startsWith(item.prefix + '/')
}

export function activeNavItem(path: string): NavItem | undefined {
  return navigation.find(item => isNavActive(item, path))
}

export const router = createRouter({
  history: createWebHistory(appBase),
  routes: [
    {
      path: '/all-tasks',
      name: '统一队列',
      component: TasksHub,
      props: { tab: 'all' },
      meta: { hub: 'tasks', groupTitle: '下载任务' },
    },
    { path: '/storage', name: '存储管理', component: () => import('./StorageHub.vue'), meta: { hub: 'storage', groupTitle: '存储管理' } },
    {
      path: '/dashboard',
      name: '工作台',
      component: Dashboard,
      meta: { hub: 'dashboard', groupTitle: '工作台' },
    },

    // 下载与文件（进行中 / 已完成 / 归档查缺 / 媒体库）
    {
      path: '/tasks',
      name: '下载任务',
      component: TasksHub,
      props: { tab: 'active' },
      meta: { hub: 'tasks', groupTitle: '下载任务' },
    },
    {
      path: '/tasks/history',
      name: '已完成',
      component: TasksHub,
      props: { tab: 'history' },
      meta: { hub: 'tasks', groupTitle: '下载任务' },
    },
    {
      path: '/tasks/index',
      name: '归档查缺',
      component: TasksHub,
      props: { tab: 'index' },
      meta: { hub: 'tasks', groupTitle: '下载任务' },
    },
    {
      path: '/tasks/library',
      name: '媒体库',
      component: TasksHub,
      props: { tab: 'library' },
      meta: { hub: 'tasks', groupTitle: '媒体库' },
    },

    // 订阅与扫描（订阅源 / 历史扫描 / 资源浏览 / 已跳过）
    {
      path: '/sources',
      name: '频道订阅',
      component: SourcesHub,
      props: { tab: 'sources' },
      meta: { hub: 'sources', groupTitle: '频道订阅' },
    },
    {
      path: '/sources/scans',
      name: '历史扫描',
      component: SourcesHub,
      props: { tab: 'scans' },
      meta: { hub: 'sources', groupTitle: '频道订阅' },
    },
    {
      path: '/sources/catalog',
      name: '资源浏览',
      component: SourcesHub,
      props: { tab: 'catalog' },
      meta: { hub: 'sources', groupTitle: '资源浏览' },
    },
    {
      path: '/sources/skips',
      name: '已跳过',
      component: SourcesHub,
      props: { tab: 'skips' },
      meta: { hub: 'sources', groupTitle: '频道订阅' },
    },

    // 分类与路由
    {
      path: '/routing',
      name: '分类规则',
      component: RoutingPage,
      meta: { hub: 'routing', groupTitle: '分类规则' },
    },

    // 账号与连接（Telegram 账号 / 网络与代理 / 网盘直传）
    {
      path: '/connect/account',
      name: 'Telegram 账号',
      component: ConnectHub,
      props: { tab: 'account' },
      meta: { hub: 'connect', groupTitle: '账号与连接' },
    },
    {
      path: '/connect/proxy',
      name: '网络与代理',
      component: ConnectHub,
      props: { tab: 'proxy' },
      meta: { hub: 'connect', groupTitle: '账号与连接' },
    },
    {
      path: '/connect/drive',
      name: '网盘直传',
      component: ConnectHub,
      props: { tab: 'drive' },
      meta: { hub: 'connect', groupTitle: '账号与连接' },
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

    // 快捷别名与 100% 旧路径兼容重定向
    { path: '/library', redirect: to => ({ path: '/tasks/library', query: to.query }) },
    { path: '/catalog', redirect: to => ({ path: '/sources/catalog', query: to.query }) },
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
  document.title = (label ? label + ' · ' : '') + 'TelePull · Telegram 视频下载器'
})
