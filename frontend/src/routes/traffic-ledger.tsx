import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { createFileRoute, Link, redirect } from '@tanstack/react-router'
import { ArrowRight, BarChart3 } from 'lucide-react'
import { profileQueryFn } from '@/lib/profile'
import { getDaysAgoISO, listServers } from '@/lib/subseek-api'
import { useAuthStore } from '@/stores/auth-store'
import { Button } from '@/components/ui/button'
import { LedgerTable } from '@/components/traffic-ledger/ledger-table'

export const Route = createFileRoute('/traffic-ledger')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: TrafficLedgerPage,
})

function TrafficLedgerPage() {
  const { auth } = useAuthStore()
  const [startDate, setStartDate] = useState(() => getDaysAgoISO(14))
  const [endDate, setEndDate] = useState(() => getDaysAgoISO(0))
  const [serverId, setServerId] = useState<number | undefined>(undefined)

  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: isAdmin,
  })

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-7xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div className='flex flex-wrap items-start justify-between gap-3'>
          <div>
            <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
              <BarChart3 className='text-primary size-6' />
              {isAdmin ? '流量明细（8 维独立子账本）' : '个人流量明细'}
            </h1>
            <p className='text-muted-foreground mt-1 text-sm'>
              {isAdmin
                ? '聚焦按服务器、按用户、按节点、连接IP、网速峰值、转发、转发链与未归属 8 维对账与安全 CSV 导出。'
                : '查看您个人的各维度流量消耗明细与安全 CSV 账单导出。'}
            </p>
          </div>
          {isAdmin && (
            <Button asChild variant='outline' size='sm' className='gap-1.5'>
              <Link to='/'>
                前往首页 4 视图大盘
                <ArrowRight className='size-4' />
              </Link>
            </Button>
          )}
        </div>

        <LedgerTable
          isAdmin={isAdmin}
          startDate={startDate}
          endDate={endDate}
          onStartDateChange={setStartDate}
          onEndDateChange={setEndDate}
          servers={servers}
          selectedServerId={serverId}
          onServerIdChange={setServerId}
        />
      </main>
    </div>
  )
}
