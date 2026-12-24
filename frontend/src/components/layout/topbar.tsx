import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link, useRouterState } from '@tanstack/react-router'
import { ChevronDown, ListTodo, Menu, MoreHorizontal, PanelLeft } from 'lucide-react'
import {
  applyUserMenuPolicy,
  getAdminGroupedNavLinks,
  isNavPathActive,
  navMenuQueryFn,
  userMenuPolicyQueryFn,
  userNavLinks,
} from '@/lib/nav-links'
import { profileQueryFn } from '@/lib/profile'
import { useAuthStore } from '@/stores/auth-store'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { NavIcon } from '@/components/layout/nav-icon'
import { ThemeSwitch } from '@/components/theme-switch'
import { useNavLayout } from './nav-layout'
import { useActiveTaskCount } from './task-drawer'
import { UserMenu } from './user-menu'

export function Topbar() {
  const { auth } = useAuthStore()
  const { toggleLayout, setTaskDrawerOpen } = useNavLayout()
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false)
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
  const activeMoreLink = moreLinks.find((l) => isNavPathActive(pathname, l.to))

  return (
    <header className='bg-background/85 supports-[backdrop-filter]:bg-background/70 fixed top-0 right-0 left-0 z-50 border-b border-[color:rgba(241,140,110,0.22)] backdrop-blur'>
      <div className='flex h-16 items-center justify-between gap-2 px-3 sm:px-5'>
        <div className='flex min-w-0 flex-1 items-center gap-2 sm:gap-4'>
          <Link
            to='/'
            className='hover:text-primary flex shrink-0 items-center gap-2.5 text-lg font-semibold tracking-tight transition outline-none'
          >
            <img
              src={`${import.meta.env.BASE_URL}images/logo.svg`}
              alt='Subseek Logo'
              className='h-8 w-8 shrink-0 rounded-lg shadow-sm sm:h-9 sm:w-9'
            />
            <span className='pixel-text text-primary hidden text-sm whitespace-nowrap xl:inline'>
              Subseek
            </span>
          </Link>

          {/* 桌面端主导航（管理员 8 项 + 更多菜单 8 项；普通用户严格仅显示授权项） */}
          <nav
            data-glass-nav
            className='hidden min-w-0 items-center gap-1.5 overflow-x-auto md:flex lg:gap-2'
          >
            {primaryLinks.map(({ title, to, icon: Icon }) => (
              <Link
                key={to}
                to={to}
                data-nav-item
                aria-label={title}
                title={title}
                className='pixel-button bg-background/75 text-foreground hover:bg-accent/35 hover:text-accent-foreground dark:bg-input/30 dark:hover:bg-accent/45 inline-flex h-9 shrink-0 items-center gap-1.5 border-[color:rgba(137,110,96,0.45)] px-2.5 py-1.5 text-xs font-semibold tracking-wide whitespace-nowrap transition-all lg:px-3 lg:text-[13px] dark:border-[color:rgba(255,255,255,0.18)]'
                activeOptions={{ exact: to === '/' }}
                activeProps={{
                  className:
                    'bg-primary/20 text-primary border-[color:rgba(217,119,87,0.55)] dark:bg-primary/20 dark:border-[color:rgba(217,119,87,0.55)]',
                }}
              >
                <NavIcon icon={Icon} to={to} className='size-4 shrink-0' />
                <span className='hidden lg:inline'>{title}</span>
              </Link>
            ))}

            {isAdmin && moreLinks.length > 0 && (
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <button
                    type='button'
                    data-nav-item
                    data-status={activeMoreLink ? 'active' : undefined}
                    className={`pixel-button inline-flex h-9 shrink-0 items-center gap-1.5 border px-2.5 py-1.5 text-xs font-semibold tracking-wide whitespace-nowrap transition-all lg:px-3 lg:text-[13px] ${
                      activeMoreLink
                        ? 'bg-primary/20 text-primary border-[color:rgba(217,119,87,0.55)]'
                        : 'bg-background/75 text-foreground hover:bg-accent/35 dark:bg-input/30 dark:hover:bg-accent/45 border-[color:rgba(137,110,96,0.45)] dark:border-[color:rgba(255,255,255,0.18)]'
                    }`}
                  >
                    {activeMoreLink ? (
                      <NavIcon icon={activeMoreLink.icon} to={activeMoreLink.to} className='size-4 shrink-0' />
                    ) : (
                      <MoreHorizontal className='size-4 shrink-0' />
                    )}
                    <span>{activeMoreLink ? activeMoreLink.title : '更多菜单'}</span>
                    <ChevronDown className='size-3.5 opacity-75' />
                  </button>
                </DropdownMenuTrigger>
                <DropdownMenuContent
                  align='start'
                  className='nav-overflow-menu pixel-border w-48 p-1.5'
                >
                  <DropdownMenuLabel className='text-muted-foreground px-2 py-1 text-[11px] font-normal'>
                    管理与配置
                  </DropdownMenuLabel>
                  <DropdownMenuSeparator />
                  {moreLinks.map(({ title, to, icon: Icon }) => {
                    const active = isNavPathActive(pathname, to)
                    return (
                      <DropdownMenuItem key={to} asChild>
                        <Link
                          to={to}
                          data-status={active ? 'active' : undefined}
                          className={`pixel-button flex cursor-pointer items-center gap-2.5 px-2.5 py-2 text-sm ${
                            active ? 'bg-primary/15 text-primary font-semibold' : ''
                          }`}
                        >
                          <NavIcon icon={Icon} to={to} className='size-4 shrink-0' />
                          <span>{title}</span>
                        </Link>
                      </DropdownMenuItem>
                    )
                  })}
                </DropdownMenuContent>
              </DropdownMenu>
            )}
          </nav>

          {/* 移动端精简导航 + 抽屉下拉 */}
          <nav className='flex items-center gap-1.5 md:hidden'>
            {primaryLinks.slice(0, 3).map(({ title, to, icon: Icon }) => (
              <Link
                key={to}
                to={to}
                aria-label={title}
                title={title}
                activeOptions={{ exact: to === '/' }}
                className='pixel-button bg-background/75 text-foreground hover:bg-accent/35 dark:bg-input/30 inline-flex h-9 w-9 items-center justify-center border-[color:rgba(137,110,96,0.45)] transition-all dark:border-[color:rgba(255,255,255,0.18)]'
                activeProps={{
                  className: 'bg-primary/20 text-primary border-[color:rgba(217,119,87,0.55)]',
                }}
              >
                <NavIcon icon={Icon} to={to} className='size-[18px]' />
              </Link>
            ))}

            <DropdownMenu open={mobileMenuOpen} onOpenChange={setMobileMenuOpen}>
              <DropdownMenuTrigger asChild>
                <Button
                  variant='outline'
                  size='icon'
                  className='pixel-button h-9 w-9 border-[color:rgba(137,110,96,0.45)] dark:border-[color:rgba(255,255,255,0.18)]'
                >
                  <Menu className='h-5 w-5' />
                  <span className='sr-only'>打开导航菜单</span>
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent
                align='start'
                className='nav-overflow-menu pixel-border max-h-[75svh] w-52 overflow-y-auto p-1.5'
              >
                <DropdownMenuLabel className='text-muted-foreground px-2 py-1 text-[11px] font-normal'>
                  {isAdmin ? '核心导航' : '菜单'}
                </DropdownMenuLabel>
                {primaryLinks.map(({ title, to, icon: Icon }) => (
                  <DropdownMenuItem key={to} asChild>
                    <Link
                      to={to}
                      onClick={() => setMobileMenuOpen(false)}
                      className={`flex cursor-pointer items-center gap-2.5 px-2.5 py-2 text-sm ${
                        isNavPathActive(pathname, to) ? 'text-primary font-semibold' : ''
                      }`}
                    >
                      <NavIcon icon={Icon} to={to} className='size-4 shrink-0' />
                      <span>{title}</span>
                    </Link>
                  </DropdownMenuItem>
                ))}
                {isAdmin && moreLinks.length > 0 && (
                  <>
                    <DropdownMenuSeparator />
                    <DropdownMenuLabel className='text-muted-foreground px-2 py-1 text-[11px] font-normal'>
                      更多菜单
                    </DropdownMenuLabel>
                    {moreLinks.map(({ title, to, icon: Icon }) => (
                      <DropdownMenuItem key={to} asChild>
                        <Link
                          to={to}
                          onClick={() => setMobileMenuOpen(false)}
                          className={`flex cursor-pointer items-center gap-2.5 px-2.5 py-2 text-sm ${
                            isNavPathActive(pathname, to) ? 'text-primary font-semibold' : ''
                          }`}
                        >
                          <NavIcon icon={Icon} to={to} className='size-4 shrink-0' />
                          <span>{title}</span>
                        </Link>
                      </DropdownMenuItem>
                    ))}
                  </>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          </nav>
        </div>

        {/* 右侧工具区：布局切换 / 管理员任务抽屉 / 明暗切换 / 用户菜单 */}
        <div className='flex shrink-0 items-center gap-1.5 sm:gap-2'>
          <Button
            variant='outline'
            size='icon'
            aria-label='切换到侧边栏'
            title='切换到侧边栏'
            className='hidden h-9 w-9 sm:inline-flex'
            onClick={toggleLayout}
          >
            <PanelLeft className='size-[18px]' />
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
              <span className='hidden text-xs font-medium xl:inline'>任务</span>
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
  )
}
