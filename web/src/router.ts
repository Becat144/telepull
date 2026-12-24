import { createRouter, createWebHistory } from 'vue-router'
import {
  ArrowDownToLine, Bell, FileText, FolderSearch, GitBranch, Globe,
  History, KeyRound, LayoutDashboard, Radio, ShieldCheck, SlidersHorizontal,
} from 'lucide-vue-next'
import { appBase } from './api'
import Dashboard from './Dashboard.vue'
import Queue from './Queue.vue'
import Sources from './Sources.vue'
import Scans from './Scans.vue'
import Settings from './Settings.vue'
import Logs from './Logs.vue'

export interface NavItem {
  path: string
  name: string
  icon: unknown
  group: 'work' | 'archive' | 'system'
}

export const navGroups = [
  { key: 'work' as const, label: '媒体工作台' },
  { key: 'archive' as const, label: '归档与规则' },
  { key: 'system' as const, label: '连接与系统' },
]

export const navigation: NavItem[] = [
  { path: '/dashboard', name: '总览', icon: LayoutDashboard, group: 'work' },
  { path: '/tasks', name: '下载队列', icon: ArrowDownToLine, group: 'work' },
  { path: '/sources', name: '订阅源', icon: Radio, group: 'work' },
  { path: '/scans', name: '历史扫描', icon: History, group: 'work' },

  { path: '/settings/download', name: '下载与归档', icon: SlidersHorizontal, group: 'archive' },
  { path: '/settings/routing', name: '智能路由', icon: GitBranch, group: 'archive' },
  { path: '/settings/index', name: '文件索引', icon: FolderSearch, group: 'archive' },

  { path: '/settings/account', name: 'Telegram 账号', icon: KeyRound, group: 'system' },
  { path: '/settings/proxy', name: '网络与代理', icon: Globe, group: 'system' },
  { path: '/settings/notifications', name: '通知与联动', icon: Bell, group: 'system' },
  { path: '/settings/security', name: '安全与令牌', icon: ShieldCheck, group: 'system' },
  { path: '/logs', name: '运行日志', icon: FileText, group: 'system' },
]

export const router = createRouter({
  history: createWebHistory(appBase),
  routes: [
    { path: '/dashboard', name: '总览', component: Dashboard },
    { path: '/tasks', name: '下载队列', component: Queue },
    { path: '/sources', name: '订阅源', component: Sources },
    { path: '/scans', name: '历史扫描', component: Scans },

    { path: '/settings/download', name: '下载与归档', component: Settings, props: { section: 'download' } },
    { path: '/settings/routing', name: '智能路由', component: Settings, props: { section: 'routing' } },
    { path: '/settings/index', name: '文件索引', component: Settings, props: { section: 'index' } },
    { path: '/settings/account', name: 'Telegram 账号', component: Settings, props: { section: 'account' } },
    { path: '/settings/proxy', name: '网络与代理', component: Settings, props: { section: 'proxy' } },
    { path: '/settings/notifications', name: '通知与联动', component: Settings, props: { section: 'notifications' } },
    { path: '/settings/security', name: '安全与令牌', component: Settings, props: { section: 'security' } },
    { path: '/logs', name: '运行日志', component: Logs },

    { path: '/settings', redirect: to => (to.query.tab === 'proxy' ? '/settings/proxy' : '/settings/download') },
    { path: '/queue', redirect: '/tasks' },
    { path: '/:pathMatch(.*)*', redirect: '/dashboard' },
  ],
  scrollBehavior: (_to, _from, saved) => saved || { top: 0 },
})
router.afterEach(route => { document.title = String(route.name) + ' · Telegram 视频下载器' })
