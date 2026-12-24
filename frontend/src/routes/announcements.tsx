import { useQuery } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import { BellRing } from 'lucide-react'
import { profileQueryFn } from '@/lib/profile'
import { useAuthStore } from '@/stores/auth-store'
import { AdminTgBotConsole, UserAnnouncementsView } from '@/features/tgbot'

export const Route = createFileRoute('/announcements')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: AnnouncementsPage,
})

function AnnouncementsPage() {
  const { auth } = useAuthStore()
  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
            <BellRing className='text-primary size-6' />
            {isAdmin ? '公告中心与内置 Telegram Bot' : '公告中心与 TG 账号绑定'}
          </h1>
          <p className='text-muted-foreground text-sm'>
            {isAdmin
              ? '管理按套餐定向公告、被墙/恢复自动通报、内置 TG Bot、7/3/1 天双渠道临期提醒与续费审批，并快速唤起测速工作台与模板 Diff 预览。'
              : '查看全局与所属套餐专属公告、节点状态时间线，绑定 Telegram 接收提醒并快捷打开 Mini App。'}
          </p>
        </div>
        {isAdmin ? <AdminTgBotConsole /> : <UserAnnouncementsView />}
      </main>
    </div>
  )
}
