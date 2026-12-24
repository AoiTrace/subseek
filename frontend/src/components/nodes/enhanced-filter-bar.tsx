import { Button } from '@/components/ui/button'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type { PackageRecord, ServerRecord } from '@/lib/subseek-types'

export type NodeStatusFilter = 'all' | 'blocked' | 'hidden' | 'relayed' | 'routed'

interface EnhancedFilterBarProps {
  packages: PackageRecord[]
  servers: ServerRecord[]
  packageFilter: string
  onPackageFilterChange: (value: string) => void
  serverFilter: string
  onServerFilterChange: (value: string) => void
  statusFilter: NodeStatusFilter
  onStatusFilterChange: (value: NodeStatusFilter) => void
  statusCounts: Record<NodeStatusFilter, number>
}

export function EnhancedFilterBar({
  packages,
  servers,
  packageFilter,
  onPackageFilterChange,
  serverFilter,
  onServerFilterChange,
  statusFilter,
  onStatusFilterChange,
  statusCounts,
}: EnhancedFilterBarProps) {
  const pills: Array<{ id: NodeStatusFilter; label: string }> = [
    { id: 'all', label: `全部 (${statusCounts.all})` },
    { id: 'blocked', label: `被墙 (${statusCounts.blocked})` },
    { id: 'hidden', label: `已隐藏 (${statusCounts.hidden})` },
    { id: 'relayed', label: `有中转 (${statusCounts.relayed})` },
    { id: 'routed', label: `路由出站 (${statusCounts.routed})` },
  ]

  return (
    <div className='bg-muted/20 flex flex-wrap items-center justify-between gap-3 rounded-lg border p-3'>
      <div className='flex flex-wrap items-center gap-2'>
        <span className='text-muted-foreground text-xs font-medium'>高级筛选：</span>
        <Select value={packageFilter} onValueChange={onPackageFilterChange}>
          <SelectTrigger className='h-8 w-44 text-xs'>
            <SelectValue placeholder='按套餐筛选' />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value='all'>全部套餐</SelectItem>
            {packages.map((p) => (
              <SelectItem key={p.id} value={String(p.id)}>
                {p.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select value={serverFilter} onValueChange={onServerFilterChange}>
          <SelectTrigger className='h-8 w-44 text-xs'>
            <SelectValue placeholder='按服务器筛选' />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value='all'>全部服务器</SelectItem>
            {servers.map((s) => (
              <SelectItem key={s.id} value={String(s.id)}>
                {s.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>

      <div className='flex flex-wrap items-center gap-1.5'>
        {pills.map((pill) => (
          <Button
            key={pill.id}
            size='sm'
            variant={statusFilter === pill.id ? 'default' : 'outline'}
            className='h-7 rounded-full px-3 text-xs'
            onClick={() => onStatusFilterChange(pill.id)}
          >
            {pill.label}
          </Button>
        ))}
      </div>
    </div>
  )
}
