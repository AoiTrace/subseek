import { createFileRoute, Outlet, redirect, useRouterState } from '@tanstack/react-router'
import { useAuthStore } from '@/stores/auth-store'
import { ForwardListView } from '@/features/forward/forward-list-view'

export const Route = createFileRoute('/forward')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: ForwardRoutePage,
})

function ForwardRoutePage() {
  const pathname = useRouterState({ select: (s) => s.location.pathname })
  if (pathname !== '/forward' && pathname.startsWith('/forward/')) {
    return <Outlet />
  }
  return (
    <div className='bg-background min-h-svh'>
      <ForwardListView />
    </div>
  )
}
