import { createFileRoute, redirect } from '@tanstack/react-router'
import { useAuthStore } from '@/stores/auth-store'
import '@/styles/blackgold-theme.css'
import { BrandingCenter } from '@/features/branding/branding-center'

export const Route = createFileRoute('/branding')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: BrandingCenter,
})
