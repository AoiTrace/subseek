import { createFileRoute, redirect } from '@tanstack/react-router'
import { useAuthStore } from '@/stores/auth-store'
import { CanvasEditor } from '@/features/forward/canvas-editor'

interface CanvasSearchParams {
  chainId?: string
}

export const Route = createFileRoute('/forward/canvas/new')({
  validateSearch: (search: Record<string, unknown>): CanvasSearchParams => ({
    chainId: typeof search.chainId === 'string' && search.chainId.trim() ? search.chainId : undefined,
  }),
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: ForwardCanvasNewPage,
})

function ForwardCanvasNewPage() {
  const { chainId } = Route.useSearch()
  return <CanvasEditor chainId={chainId} />
}
