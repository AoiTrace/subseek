import { createFileRoute, redirect } from '@tanstack/react-router'
import { useAuthStore } from '@/stores/auth-store'
import { MCPCenter } from '@/features/mcp/mcp-center'

export const Route = createFileRoute('/mcp-center')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: MCPCenter,
})
