import { createRouter, createWebHistory } from 'vue-router'
import { ArrowDownToLine, FileText, History, LayoutDashboard, Radio, Settings2 } from 'lucide-vue-next'
import { appBase } from './api'
import Dashboard from './Dashboard.vue'
import Queue from './Queue.vue'
import Sources from './Sources.vue'
import Scans from './Scans.vue'
import Settings from './Settings.vue'
import Logs from './Logs.vue'

export const navigation = [
  { path:'/dashboard', name:'总览', icon:LayoutDashboard, component:Dashboard },
  { path:'/tasks', name:'下载队列', icon:ArrowDownToLine, component:Queue },
  { path:'/sources', name:'订阅源', icon:Radio, component:Sources },
  { path:'/scans', name:'历史扫描', icon:History, component:Scans },
  { path:'/settings', name:'系统设置', icon:Settings2, component:Settings },
  { path:'/logs', name:'运行日志', icon:FileText, component:Logs },
]
export const router = createRouter({
  history:createWebHistory(appBase),
  routes:[
    ...navigation,
    {path:'/queue',redirect:'/tasks'},
    {path:'/:pathMatch(.*)*',redirect:'/dashboard'},
  ],
  scrollBehavior:(_to,_from,saved) => saved || {top:0},
})
router.afterEach(route => { document.title=String(route.name)+' · Telegram 视频下载器' })
