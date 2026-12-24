import { createFileRoute } from '@tanstack/react-router'
import { TgMiniApp } from '@/features/tgbot'

export const Route = createFileRoute('/tg-app')({
  component: TgMiniApp,
})
