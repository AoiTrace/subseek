import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import { BarChart3 } from 'lucide-react'
import { profileQueryFn } from '@/lib/profile'
import { getDaysAgoISO, listServers } from '@/lib/subseek-api'
import { useAuthStore } from '@/stores/auth-store'
import { DashboardViews } from '@/components/traffic-ledger/dashboard-views'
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
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
            <BarChart3 className='text-primary size-6' />
            {isAdmin ? '流量大盘 4 视图与 8 维日账本' : '个人流量日账本'}
          </h1>
          <p className='text-muted-foreground text-sm'>
            {isAdmin
              ? '覆盖全局趋势、服务器配额耗尽预测散点图、60 天续费重置日历、节点流量 Treemap 与 8 维安全 CSV 对账导出。'
              : '查看您个人的日流量消耗、连接记录与安全 CSV 账单导出。'}
          </p>
        </div>

        {isAdmin && (
          <DashboardViews
            startDate={startDate}
            endDate={endDate}
            serverId={serverId}
          />
        )}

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
