// 导航菜单的唯一定义。
//
// 顶栏与「系统设置 → 菜单排序/隐藏」卡片共用这一份清单。
import {
  Activity,
  BarChart3,
  Bot,
  DatabaseZap,
  FileCode,
  Files,
  FileStack,
  GitBranch,
  Globe,
  Link as LinkIcon,
  ListChecks,
  Megaphone,
  Network,
  Package,
  Palette,
  Radar,
  Route,
  ScrollText,
  Server,
  Settings,
  Share2,
  ShieldCheck,
  Ticket,
  Users,
  Waypoints,
  Zap,
} from 'lucide-react'
import { api } from '@/lib/api'

export const baseNavLinks = [
  {
    title: '流量信息',
    to: '/',
    icon: Activity,
  },
  {
    title: '订阅链接',
    to: '/subscription',
    icon: LinkIcon,
  },
  {
    title: '模板管理',
    to: '/templates-v3',
    icon: FileStack,
  },
  {
    title: '套餐拼车',
    to: '/packages',
    icon: Package,
  },
  {
    title: '路由出站',
    to: '/user-exits',
    icon: Route,
  },
  {
    title: '流量账本',
    to: '/traffic-ledger',
    icon: BarChart3,
  },
  {
    title: '自助转发',
    to: '/my-forward',
    icon: GitBranch,
  },
  {
    title: '公告中心',
    to: '/announcements',
    icon: Megaphone,
  },
]

export const adminNavLinks = [
  {
    title: '远程节点',
    to: '/xray-servers',
    icon: Server,
  },
  {
    title: '转发画布',
    to: '/forward',
    icon: Waypoints,
  },
  {
    title: '节点联邦',
    to: '/federation',
    icon: Share2,
  },
  {
    title: '异地组网',
    to: '/mesh',
    icon: Globe,
  },
  {
    title: 'MCP 中心',
    to: '/mcp-center',
    icon: Bot,
  },
  {
    title: '品牌外观',
    to: '/branding',
    icon: Palette,
  },
  {
    title: '生成订阅',
    to: '/generator',
    icon: Zap,
  },
  {
    title: '节点管理',
    to: '/nodes',
    icon: Network,
  },
  {
    title: '订阅管理',
    to: '/subscribe-files',
    icon: Files,
  },
  {
    title: '覆写管理',
    to: '/custom-rules',
    icon: FileCode,
  },
  {
    title: '规则集',
    to: '/rule-providers',
    icon: ListChecks,
  },
  {
    title: '探针管理',
    to: '/probe',
    icon: Radar,
  },
  {
    title: '兑换码',
    to: '/redeem-codes',
    icon: Ticket,
  },
  {
    title: '证书管理',
    to: '/certificates',
    icon: ShieldCheck,
  },
  {
    title: '迁移向导',
    to: '/migrate-legacy',
    icon: DatabaseZap,
  },
  {
    title: '用户管理',
    to: '/users',
    icon: Users,
  },
  {
    title: '系统设置',
    to: '/system-settings',
    icon: Settings,
  },
  {
    title: '日志管理',
    to: '/logs',
    icon: ScrollText,
  },
]

export type NavLink = (typeof baseNavLinks)[number]

/** 管理员配的菜单顺序与隐藏项。 */
export interface NavMenuConfig {
  order: string[]
  hidden: string[]
}

/**
 * 把管理员配置套到算好的菜单上。
 *
 * 两条刻意的规矩:
 *  - 配置里没提到的菜单项排在最后、保持原有相对顺序,而不是消失。
 *  - 隐藏只影响导航,不影响路由 —— 知道地址照样进得去。它是整理界面用的,不是权限。
 */
export function applyNavMenuConfig<T extends { to: string }>(
  links: T[],
  config?: NavMenuConfig | null
): T[] {
  if (!config) return links
  const hidden = new Set(config.hidden ?? [])
  const visible = links.filter((l) => !hidden.has(l.to))
  const order = config.order ?? []
  if (order.length === 0) return visible
  const rank = new Map(order.map((to, i) => [to, i]))
  return visible
    .map((link, i) => ({ link, i }))
    .sort((a, b) => {
      const ra = rank.get(a.link.to)
      const rb = rank.get(b.link.to)
      if (ra === undefined && rb === undefined) return a.i - b.i
      if (ra === undefined) return 1
      if (rb === undefined) return -1
      return ra - rb
    })
    .map((x) => x.link)
}

/** 读管理员配的菜单顺序/隐藏。所有登录用户都要拿(导航是每个人都渲染的)。 */
export const navMenuQueryFn = async (): Promise<NavMenuConfig> => {
  const res = await api.get('/api/user/nav-menu')
  return (res.data?.config ?? { order: [], hidden: [] }) as NavMenuConfig
}

/** 配置界面要列出的全部菜单项。 */
export function allNavLinksForConfig(): NavLink[] {
  return [...baseNavLinks, ...adminNavLinks]
}
