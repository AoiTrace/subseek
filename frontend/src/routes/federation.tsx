import { createFileRoute, redirect } from '@tanstack/react-router'
import { useAuthStore } from '@/stores/auth-store'
import { FederationConsole } from '@/features/federation/federation-console'

export const Route = createFileRoute('/federation')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: FederationConsole,
})
