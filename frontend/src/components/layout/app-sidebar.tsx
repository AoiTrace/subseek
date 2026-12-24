import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link, useRouterState } from '@tanstack/react-router'
import {
  ChevronLeft,
  ChevronRight,
  ListTodo,
  Menu,
  PanelTop,
} from 'lucide-react'
import {
  allNavLinksForConfig,
  applyUserMenuPolicy,
  getAdminGroupedNavLinks,
  isNavPathActive,
  navMenuQueryFn,
  userMenuPolicyQueryFn,
  userNavLinks,
  type NavLink,
} from '@/lib/nav-links'
import { profileQueryFn } from '@/lib/profile'
import { useAuthStore } from '@/stores/auth-store'
import { Button } from '@/components/ui/button'
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { NavIcon } from '@/components/layout/nav-icon'
import { ThemeSwitch } from '@/components/theme-switch'
import { useNavLayout } from './nav-layout'
import { useActiveTaskCount } from './task-drawer'
import { UserMenu } from './user-menu'

function SidebarItem({
  item,
  collapsed,
  active,
  onNavigate,
}: {
  item: NavLink
  collapsed: boolean
  active: boolean
  onNavigate?: () => void
}) {
  const Icon = item.icon
  const link = (
    <Link
      to={item.to}
      data-nav-item
      data-status={active ? 'active' : undefined}
      onClick={onNavigate}
      activeOptions={{ exact: item.to === '/' }}
      className={`pixel-button flex h-9 items-center gap-2.5 rounded-md border px-2.5 text-sm font-medium transition-all ${
        collapsed ? 'justify-center px-0' : 'justify-start'
      } ${
        active
          ? 'bg-primary/20 text-primary border-[color:rgba(217,119,87,0.55)] font-semibold'
          : 'bg-background/60 text-foreground hover:bg-accent/35 border-transparent'
      }`}
    >
      <NavIcon icon={Icon} to={item.to} className='size-[18px] shrink-0' />
      {!collapsed && <span className='truncate'>{item.title}</span>}
    </Link>
  )

  if (!collapsed) return link

  return (
    <Tooltip>
      <TooltipTrigger asChild>{link}</TooltipTrigger>
      <TooltipContent side='right'>{item.title}</TooltipContent>
    </Tooltip>
  )
}

export function AppSidebar() {
  const { auth } = useAuthStore()
  const { collapsed, toggleCollapsed, toggleLayout, setTaskDrawerOpen } = useNavLayout()
  const [mobileOpen, setMobileOpen] = useState(false)
  const pathname = useRouterState({ select: (s) => s.location.pathname })

  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
  })

  const isAdmin = Boolean(profile?.is_admin)
  const activeTaskCount = useActiveTaskCount(isAdmin && Boolean(auth.accessToken))

  const { data: navMenu } = useQuery({
    queryKey: ['nav-menu'],
    queryFn: navMenuQueryFn,
    enabled: Boolean(auth.accessToken) && isAdmin,
    staleTime: 5 * 60 * 1000,
  })

  const { data: userMenuPolicy } = useQuery({
    queryKey: ['user-menu-policy'],
    queryFn: userMenuPolicyQueryFn,
    enabled: Boolean(auth.accessToken) && !isAdmin,
    staleTime: 5 * 60 * 1000,
  })

  const adminGroups = getAdminGroupedNavLinks(navMenu)
  const primaryLinks = isAdmin
    ? adminGroups.primary
    : applyUserMenuPolicy(userNavLinks, userMenuPolicy)
  const moreLinks = isAdmin ? adminGroups.more : []

  const currentPageTitle =
    allNavLinksForConfig().find((l) => isNavPathActive(pathname, l.to))?.title ??
    'Subseek'

  const renderNavGroups = (isCollapsed: boolean, onNavigate?: () => void) => (
    <nav data-glass-nav className='flex flex-col gap-4 overflow-y-auto px-2.5 py-3'>
      <div className='space-y-1'>
        {!isCollapsed && (
          <div className='text-muted-foreground px-2 pb-1 text-[11px] font-medium tracking-wider uppercase'>
            {isAdmin ? '核心导航' : '菜单'}
          </div>
        )}
        <div className='flex flex-col gap-1'>
          {primaryLinks.map((item) => (
            <SidebarItem
              key={item.to}
              item={item}
              collapsed={isCollapsed}
              active={isNavPathActive(pathname, item.to)}
              onNavigate={onNavigate}
            />
          ))}
        </div>
      </div>

      {isAdmin && moreLinks.length > 0 && (
        <div className='space-y-1'>
          {!isCollapsed && (
            <div className='text-muted-foreground px-2 pb-1 text-[11px] font-medium tracking-wider uppercase'>
              管理与配置
            </div>
          )}
          <div className='flex flex-col gap-1'>
            {moreLinks.map((item) => (
              <SidebarItem
                key={item.to}
                item={item}
                collapsed={isCollapsed}
                active={isNavPathActive(pathname, item.to)}
                onNavigate={onNavigate}
              />
            ))}
          </div>
        </div>
      )}
    </nav>
  )

  return (
    <TooltipProvider delayDuration={150}>
      {/* 桌面端固定左侧可折叠侧边栏 */}
      <aside
        className={`bg-sidebar/90 supports-[backdrop-filter]:bg-sidebar/75 fixed inset-y-0 left-0 z-40 hidden flex-col border-r border-[color:rgba(241,140,110,0.22)] backdrop-blur transition-[width] duration-200 md:flex ${
          collapsed ? 'w-16' : 'w-60'
        }`}
      >
        <div
          className={`flex h-16 shrink-0 items-center border-b border-[color:rgba(241,140,110,0.18)] ${
            collapsed ? 'justify-center px-2' : 'justify-between px-4'
          }`}
        >
          <Link
            to='/'
            className='hover:text-primary flex min-w-0 items-center gap-2.5 font-semibold transition outline-none'
          >
            <img
              src={`${import.meta.env.BASE_URL}images/logo.svg`}
              alt='Subseek Logo'
              className='size-8 shrink-0 rounded-lg shadow-sm'
            />
            {!collapsed && (
              <span className='pixel-text text-primary truncate text-base'>
                Subseek
              </span>
            )}
          </Link>
        </div>

        <div className='flex-1 overflow-y-auto'>{renderNavGroups(collapsed)}</div>

        <div className='shrink-0 space-y-1.5 border-t border-[color:rgba(241,140,110,0.18)] p-2.5'>
          <Button
            variant='outline'
            size='sm'
            aria-label='切换到顶栏'
            title='切换到顶栏'
            onClick={toggleLayout}
            className={`pixel-button h-8 w-full ${
              collapsed ? 'justify-center px-0' : 'justify-start gap-2 px-2.5 text-xs'
            }`}
          >
            <PanelTop className='size-4 shrink-0' />
            {!collapsed && <span>切换到顶栏</span>}
          </Button>
          <Button
            variant='ghost'
            size='sm'
            aria-label={collapsed ? '展开侧边栏' : '折叠侧边栏'}
            title={collapsed ? '展开侧边栏' : '折叠侧边栏'}
            onClick={toggleCollapsed}
            className={`h-8 w-full ${
              collapsed ? 'justify-center px-0' : 'justify-start gap-2 px-2.5 text-xs'
            }`}
          >
            {collapsed ? (
              <ChevronRight className='size-4' />
            ) : (
              <>
                <ChevronLeft className='size-4' />
                <span>收起侧边栏</span>
              </>
            )}
          </Button>
        </div>
      </aside>

      {/* 顶部精简状态工具栏（桌面端随侧边栏宽自动右移） */}
      <header
        className={`bg-background/85 supports-[backdrop-filter]:bg-background/70 fixed top-0 right-0 left-0 z-30 border-b border-[color:rgba(241,140,110,0.22)] backdrop-blur transition-[left] duration-200 ${
          collapsed ? 'md:left-16' : 'md:left-60'
        }`}
      >
        <div className='flex h-16 items-center justify-between gap-2 px-3 sm:px-5'>
          <div className='flex min-w-0 items-center gap-2.5'>
            <Button
              variant='outline'
              size='icon'
              className='h-9 w-9 md:hidden'
              aria-label='打开侧边菜单'
              onClick={() => setMobileOpen(true)}
            >
              <Menu className='size-5' />
            </Button>
            <Link to='/' className='flex items-center gap-2 md:hidden'>
              <img
                src={`${import.meta.env.BASE_URL}images/logo.svg`}
                alt='Subseek'
                className='size-7 rounded-md'
              />
            </Link>
            <div className='min-w-0'>
              <span className='truncate text-sm font-semibold sm:text-base'>
                {currentPageTitle}
              </span>
            </div>
          </div>

          <div className='flex shrink-0 items-center gap-1.5 sm:gap-2'>
            <Button
              variant='outline'
              size='icon'
              aria-label='切换到顶栏'
              title='切换到顶栏'
              className='hidden h-9 w-9 sm:inline-flex'
              onClick={toggleLayout}
            >
              <PanelTop className='size-[18px]' />
            </Button>
            {isAdmin && (
              <Button
                variant='outline'
                size='sm'
                aria-label='后台任务'
                title='打开后台任务抽屉'
                className='relative h-9 gap-1.5 px-2.5'
                onClick={() => setTaskDrawerOpen(true)}
              >
                <ListTodo className='size-[17px]' />
                <span className='hidden text-xs font-medium lg:inline'>任务</span>
                {activeTaskCount > 0 && (
                  <span className='relative flex size-2'>
                    <span className='bg-primary absolute inline-flex h-full w-full animate-ping rounded-full opacity-75' />
                    <span className='bg-primary relative inline-flex size-2 rounded-full' />
                  </span>
                )}
              </Button>
            )}
            <ThemeSwitch />
            <UserMenu />
          </div>
        </div>
      </header>

      {/* 移动端抽屉菜单 */}
      <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
        <SheetContent side='left' className='flex w-64 flex-col p-0'>
          <SheetHeader className='border-b px-4 py-4'>
            <SheetTitle className='flex items-center gap-2.5'>
              <img
                src={`${import.meta.env.BASE_URL}images/logo.svg`}
                alt='Subseek'
                className='size-8 rounded-lg'
              />
              <span className='pixel-text text-primary text-base'>Subseek</span>
            </SheetTitle>
          </SheetHeader>
          <div className='flex-1 overflow-y-auto'>
            {renderNavGroups(false, () => setMobileOpen(false))}
          </div>
          <div className='border-t p-3'>
            <Button
              variant='outline'
              size='sm'
              className='w-full gap-2 text-xs'
              onClick={() => {
                setMobileOpen(false)
                toggleLayout()
              }}
            >
              <PanelTop className='size-4' />
              切换到顶栏
            </Button>
          </div>
        </SheetContent>
      </Sheet>
    </TooltipProvider>
  )
}
