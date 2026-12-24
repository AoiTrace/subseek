import { createFileRoute, redirect } from '@tanstack/react-router'
import { useAuthStore } from '@/stores/auth-store'
import { MyForwardView } from '@/features/forward/my-forward-view'

export const Route = createFileRoute('/my-forward')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: MyForwardRoutePage,
})

function MyForwardRoutePage() {
  return (
    <div className='bg-background min-h-svh'>
      <MyForwardView />
    </div>
  )
}
