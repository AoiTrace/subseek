// 导航菜单的唯一定义。
//
// Topbar、Sidebar 与「系统设置 → 菜单排序/隐藏」卡片共用这一份清单。
import type { LucideIcon } from 'lucide-react'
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

export interface NavLink {
  title: string
  to: string
  icon: LucideIcon
}

/**
 * 管理员主导航 8 项（对齐 mmw.111.re 分组，避免 25 个按钮挤压顶栏）。
 */
export const adminPrimaryNavLinks: NavLink[] = [
  { title: '流量信息', to: '/', icon: Activity },
  { title: '流量明细', to: '/traffic-ledger', icon: BarChart3 },
  { title: '订阅链接', to: '/subscription', icon: LinkIcon },
  { title: '节点管理', to: '/nodes', icon: Network },
  { title: '服务管理', to: '/xray-servers', icon: Server },
  { title: '用户管理', to: '/users', icon: Users },
  { title: '兑换码', to: '/redeem-codes', icon: Ticket },
  { title: '用户出口', to: '/user-exits', icon: Route },
]

/**
 * 管理员「更多菜单」下拉 8 项。
 */
export const adminMoreNavLinks: NavLink[] = [
  { title: '套餐管理', to: '/packages', icon: Package },
  { title: '证书管理', to: '/certificates', icon: ShieldCheck },
  { title: '转发管理', to: '/forward', icon: Waypoints },
  { title: '规则集', to: '/rule-providers', icon: ListChecks },
  { title: '模板管理', to: '/templates-v3', icon: FileStack },
  { title: '覆写管理', to: '/custom-rules', icon: FileCode },
  { title: '日志管理', to: '/logs', icon: ScrollText },
  { title: '系统设置', to: '/system-settings', icon: Settings },
]

/**
 * 管理员可选的扩展入口（仍保留在「系统设置 → 菜单排序/隐藏」中，兼容既有配置与直达路由）。
 */
export const adminExtendedNavLinks: NavLink[] = [
  { title: '节点联邦', to: '/federation', icon: Share2 },
  { title: '异地组网', to: '/mesh', icon: Globe },
  { title: 'MCP 中心', to: '/mcp-center', icon: Bot },
  { title: '品牌外观', to: '/branding', icon: Palette },
  { title: '生成订阅', to: '/generator', icon: Zap },
  { title: '订阅管理', to: '/subscribe-files', icon: Files },
  { title: '探针管理', to: '/probe', icon: Radar },
  { title: '迁移向导', to: '/migrate-legacy', icon: DatabaseZap },
  { title: '公告中心', to: '/announcements', icon: Megaphone },
]

/**
 * 普通用户默认可见菜单（严格隔离，绝不包含任何管理员入口）。
 */
export const userNavLinks: NavLink[] = [
  { title: '流量信息', to: '/', icon: Activity },
  { title: '订阅链接', to: '/subscription', icon: LinkIcon },
  { title: '我的套餐', to: '/packages', icon: Package },
  { title: '我的转发', to: '/my-forward', icon: GitBranch },
  { title: '模板管理', to: '/templates-v3', icon: FileStack },
  { title: '覆写管理', to: '/custom-rules', icon: FileCode },
  { title: '公告中心', to: '/announcements', icon: Megaphone },
]

/** 兼容旧版导出：基础菜单（严格等同普通用户菜单）。 */
export const baseNavLinks: NavLink[] = userNavLinks

/** 兼容旧版导出：全部管理菜单（主导航中的管理项 + 更多菜单 + 扩展入口，去重）。 */
const _userPathSet = new Set(userNavLinks.map((l) => l.to))
export const adminNavLinks: NavLink[] = [
  ...adminPrimaryNavLinks,
  ...adminMoreNavLinks,
  ...adminExtendedNavLinks,
].filter((item, idx, arr) => {
  if (_userPathSet.has(item.to)) return false
  return arr.findIndex((other) => other.to === item.to) === idx
})

/** 管理员配的菜单顺序与隐藏项。 */
export interface NavMenuConfig {
  order: string[]
  hidden: string[]
}

/** 管理员勾选的普通用户默认可见菜单策略（来自 /api/user/menu-policy）。 */
export interface UserMenuPolicy {
  visible_paths?: string[]
  hidden_paths?: string[]
  allowed_menus?: string[]
  disabled_menus?: string[]
}

/**
 * 判断某个路径是否匹配当前路由 pathname。
 */
export function isNavPathActive(pathname: string, target: string): boolean {
  if (target === '/') return pathname === '/'
  return pathname === target || pathname.startsWith(`${target}/`)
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

/**
 * 按管理员配置的普通用户菜单策略过滤（严格保持白名单，绝不越权引入管理入口）。
 */
export function applyUserMenuPolicy(
  links: NavLink[],
  policy?: UserMenuPolicy | null
): NavLink[] {
  if (!policy) return links
  const allowList = policy.visible_paths ?? policy.allowed_menus
  const denyList = policy.hidden_paths ?? policy.disabled_menus
  let result = links
  if (Array.isArray(allowList) && allowList.length > 0) {
    const allowed = new Set(allowList.map((p) => (p.startsWith('/') ? p : `/${p}`)))
    // 始终保留首页入口，避免用户登录后导航栏完全为空
    allowed.add('/')
    result = result.filter((l) => allowed.has(l.to))
  }
  if (Array.isArray(denyList) && denyList.length > 0) {
    const denied = new Set(denyList.map((p) => (p.startsWith('/') ? p : `/${p}`)))
    result = result.filter((l) => l.to === '/' || !denied.has(l.to))
  }
  return result
}

/**
 * 计算管理员的双层分组导航（主导航 8 项 + 更多菜单 8 项）。
 * 兼容管理员自定义排序与隐藏；未在「主导航/更多」中指定隐藏的项保持原分组归属。
 */
export function getAdminGroupedNavLinks(config?: NavMenuConfig | null): {
  primary: NavLink[]
  more: NavLink[]
} {
  if (!config || ((config.order?.length ?? 0) === 0 && (config.hidden?.length ?? 0) === 0)) {
    return {
      primary: adminPrimaryNavLinks,
      more: adminMoreNavLinks,
    }
  }
  const hidden = new Set(config.hidden ?? [])
  const order = config.order ?? []
  const rank = new Map(order.map((to, i) => [to, i]))

  const sortBucket = (items: NavLink[]) =>
    items
      .filter((l) => !hidden.has(l.to))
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

  const primary = sortBucket(adminPrimaryNavLinks)
  const more = sortBucket(adminMoreNavLinks)
  return { primary, more }
}

/** 读管理员配的菜单顺序/隐藏。所有登录用户都要拿(导航是每个人都渲染的)。 */
export const navMenuQueryFn = async (): Promise<NavMenuConfig> => {
  try {
    const res = await api.get<{ config?: NavMenuConfig }>('/api/user/nav-menu')
    return res.data?.config ?? { order: [], hidden: [] }
  } catch {
    return { order: [], hidden: [] }
  }
}

/** 读管理员勾选的普通用户可见菜单策略；端点未就绪或 404 时平滑回退默认用户菜单。 */
export const userMenuPolicyQueryFn = async (): Promise<UserMenuPolicy | null> => {
  try {
    const res = await api.get<{ policy?: UserMenuPolicy } & UserMenuPolicy>('/api/user/menu-policy')
    if (res.data?.policy) return res.data.policy
    return res.data ?? null
  } catch {
    return null
  }
}

/** 配置界面要列出的全部菜单项（去重）。 */
export function allNavLinksForConfig(): NavLink[] {
  const seen = new Set<string>()
  const merged = [...adminPrimaryNavLinks, ...adminMoreNavLinks, ...adminExtendedNavLinks, ...userNavLinks]
  return merged.filter((item) => {
    if (seen.has(item.to)) return false
    seen.add(item.to)
    return true
  })
}
