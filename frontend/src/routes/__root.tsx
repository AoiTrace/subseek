import { useEffect, useState } from 'react'
import { useQuery, type QueryClient } from '@tanstack/react-query'
import {
  createRootRouteWithContext,
  Outlet,
  useRouterState,
} from '@tanstack/react-router'
import { ReactQueryDevtools } from '@tanstack/react-query-devtools'
import { TanStackRouterDevtools } from '@tanstack/react-router-devtools'
import { profileQueryFn } from '@/lib/profile'
import { useAuthStore } from '@/stores/auth-store'
import { Toaster } from '@/components/ui/sonner'
import { AnimeStarfield } from '@/components/anime-starfield'
import { DebugFloatingViewer } from '@/components/debug-floating-viewer'
import { AppSidebar } from '@/components/layout/app-sidebar'
import { NavLayoutProvider, useNavLayout } from '@/components/layout/nav-layout'
import { TaskDrawer } from '@/components/layout/task-drawer'
import { Topbar } from '@/components/layout/topbar'
import { NavigationProgress } from '@/components/navigation-progress'

function ShellFrame({
  showShell,
  isMobile,
}: {
  showShell: boolean
  isMobile: boolean
}) {
  const { auth } = useAuthStore()
  const { layout, collapsed, taskDrawerOpen, setTaskDrawerOpen } = useNavLayout()

  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: showShell && Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
  })
  const isAdmin = Boolean(profile?.is_admin)

  const contentOffsetClass =
    showShell && layout === 'sidebar'
      ? collapsed
        ? 'md:pl-16'
        : 'md:pl-60'
      : ''

  return (
    <>
      <NavigationProgress />
      {auth.accessToken && <AnimeStarfield />}
      {showShell && (layout === 'sidebar' ? <AppSidebar /> : <Topbar />)}
      <div className={`min-w-0 transition-[padding] duration-200 ${contentOffsetClass}`}>
        <Outlet />
      </div>
      {showShell && isAdmin && (
        <TaskDrawer
          open={taskDrawerOpen}
          onOpenChange={setTaskDrawerOpen}
          enabled={showShell && isAdmin && Boolean(auth.accessToken)}
        />
      )}
      <DebugFloatingViewer />
      <Toaster
        duration={5000}
        visibleToasts={5}
        position={isMobile ? 'top-center' : 'bottom-right'}
      />
      {import.meta.env.MODE === 'development' && (
        <>
          <ReactQueryDevtools buttonPosition='bottom-left' />
          <TanStackRouterDevtools position='bottom-right' />
        </>
      )}
    </>
  )
}

function RootComponent() {
  const [isMobile, setIsMobile] = useState(false)
  const { auth } = useAuthStore()
  const pathname = useRouterState({ select: (s) => s.location.pathname })

  const showShell =
    Boolean(auth.accessToken) &&
    pathname !== '/login' &&
    pathname !== '/404' &&
    pathname !== '/tg-app' &&
    !(pathname === '/probe' && !auth.accessToken)

  useEffect(() => {
    const checkMobile = () => {
      setIsMobile(window.innerWidth < 768)
    }

    checkMobile()
    window.addEventListener('resize', checkMobile)

    return () => window.removeEventListener('resize', checkMobile)
  }, [])

  return (
    <NavLayoutProvider>
      <ShellFrame showShell={showShell} isMobile={isMobile} />
    </NavLayoutProvider>
  )
}

export const Route = createRootRouteWithContext<{
  queryClient: QueryClient
}>()({
  component: RootComponent,
  notFoundComponent: () => (
    <div className='flex min-h-svh flex-col items-center justify-center gap-4 px-4 text-center'>
      <h1 className='text-3xl font-semibold tracking-tight'>页面不存在</h1>
      <p className='text-muted-foreground'>请检查链接或返回首页。</p>
    </div>
  ),
  errorComponent: ({ error }) => (
    <div className='flex min-h-svh flex-col items-center justify-center gap-4 px-4 text-center'>
      <h1 className='text-3xl font-semibold tracking-tight'>发生错误</h1>
      <p className='text-muted-foreground'>
        {error?.message ?? '请稍后重试。'}
      </p>
    </div>
  ),
})
