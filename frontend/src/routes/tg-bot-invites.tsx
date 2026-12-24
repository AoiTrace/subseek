import { createFileRoute, redirect } from '@tanstack/react-router'

/**
 * 兼容旧版 /tg-bot-invites 路径，统一跳转至 /redeem-codes。
 */
export const Route = createFileRoute('/tg-bot-invites')({
  beforeLoad: () => {
    throw redirect({ to: '/redeem-codes', replace: true })
  },
  component: () => null,
})
