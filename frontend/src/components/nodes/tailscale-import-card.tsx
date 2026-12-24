import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ChevronDown, Network, Plus, RefreshCw } from 'lucide-react'
import { toast } from 'sonner'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import { buildTailscaleClashProxy } from '@/lib/phase3-workflows-api'
import { listMeshNodes, type MeshNode } from '@/features/mesh/api'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

interface TailscaleImportCardProps {
  onImported?: () => void
}

export function TailscaleImportCard({ onImported }: TailscaleImportCardProps) {
  const qc = useQueryClient()
  const [open, setOpen] = useState(false)
  const [mode, setMode] = useState<'tailscale' | 'socks5'>('tailscale')
  const [port, setPort] = useState('1080')
  const [tag, setTag] = useState('Tailscale')
  const [selectedIds, setSelectedIds] = useState<Set<number>>(new Set())

  // Manual entry
  const [manualName, setManualName] = useState('')
  const [manualHost, setManualHost] = useState('')
  const [manualPort, setManualPort] = useState('1080')
  const [manualUser, setManualUser] = useState('')
  const [manualPass, setManualPass] = useState('')

  const meshQuery = useQuery({
    queryKey: ['mesh-nodes-for-import'],
    queryFn: listMeshNodes,
    enabled: open,
  })

  const meshNodes: MeshNode[] = meshQuery.data ?? []

  const saveNodesToBackend = async (
    items: Array<{ name: string; host: string; port: number; username?: string; password?: string }>
  ) => {
    const payload = items.map((item) => {
      const built = buildTailscaleClashProxy({
        name: item.name,
        host: item.host,
        port: item.port,
        mode,
        username: item.username,
        password: item.password,
      })
      return {
        raw_url: built.rawUrl,
        node_name: item.name,
        protocol: mode,
        parsed_config: JSON.stringify(built.proxy),
        clash_config: JSON.stringify(built.proxy),
        enabled: true,
        tag: tag.trim() || 'Tailscale',
        tags: [tag.trim() || 'Tailscale'],
        original_server: item.host,
        probe_server: item.host,
      }
    })
    await api.post('/api/admin/nodes', { nodes: payload })
  }

  const importSelectedMut = useMutation({
    mutationFn: async () => {
      const picked = meshNodes.filter((n) => selectedIds.has(n.id))
      if (picked.length === 0) throw new Error('请先勾选组网节点')
      const items = picked.map((n) => ({
        name: `TS-${n.given_name || n.name}`,
        host: n.ipv4 || n.name,
        port: Number(port) || 1080,
      }))
      await saveNodesToBackend(items)
      return items.length
    },
    onSuccess: (count) => {
      toast.success(`已导入 ${count} 个 Tailscale 组网节点`)
      setSelectedIds(new Set())
      void qc.invalidateQueries({ queryKey: ['nodes'] })
      onImported?.()
    },
    onError: handleServerError,
  })

  const importManualMut = useMutation({
    mutationFn: async () => {
      const host = manualHost.trim()
      if (!host) throw new Error('请输入 MagicDNS 或 100.x.x.x 地址')
      const name = manualName.trim() || `TS-${host}`
      await saveNodesToBackend([
        {
          name,
          host,
          port: Number(manualPort) || 1080,
          username: manualUser,
          password: manualPass,
        },
      ])
    },
    onSuccess: () => {
      toast.success('已导入手动 Tailscale 节点')
      setManualName('')
      setManualHost('')
      setManualUser('')
      setManualPass('')
      void qc.invalidateQueries({ queryKey: ['nodes'] })
      onImported?.()
    },
    onError: handleServerError,
  })

  return (
    <Collapsible open={open} onOpenChange={setOpen}>
      <Card>
        <CollapsibleTrigger asChild>
          <CardHeader className='hover:bg-muted/50 cursor-pointer rounded-t-lg py-3 transition-colors'>
            <div className='flex items-center justify-between gap-2'>
              <div className='flex items-center gap-2'>
                <Network className='text-primary size-4' />
                <div>
                  <CardTitle className='text-sm font-medium'>
                    Tailscale 组网节点快捷导入
                  </CardTitle>
                  <CardDescription className='text-xs'>
                    从异地组网一键勾选，或手动填入 MagicDNS / 100.x 地址导入为 Clash tailscale / socks5 代理节点
                  </CardDescription>
                </div>
              </div>
              <ChevronDown
                className={cn(
                  'text-muted-foreground size-4 transition-transform duration-200',
                  open && 'rotate-180'
                )}
              />
            </div>
          </CardHeader>
        </CollapsibleTrigger>
        <CollapsibleContent>
          <CardContent className='space-y-4 pt-2'>
            <div className='flex flex-wrap items-end gap-3 rounded-md border p-3'>
              <div className='space-y-1'>
                <Label className='text-xs'>导入协议类型</Label>
                <Select value={mode} onValueChange={(v) => setMode(v as 'tailscale' | 'socks5')}>
                  <SelectTrigger className='h-8 w-36 text-xs'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='tailscale'>Clash tailscale</SelectItem>
                    <SelectItem value='socks5'>Clash socks5</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>默认代理端口</Label>
                <Input
                  type='number'
                  value={port}
                  onChange={(e) => setPort(e.target.value)}
                  className='h-8 w-28 font-mono text-xs'
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>节点标签</Label>
                <Input
                  value={tag}
                  onChange={(e) => setTag(e.target.value)}
                  className='h-8 w-36 text-xs'
                />
              </div>
              <Button
                size='sm'
                variant='outline'
                className='h-8 text-xs'
                onClick={() => void meshQuery.refetch()}
              >
                <RefreshCw className='mr-1 size-3.5' />
                刷新组网节点
              </Button>
            </div>

            {/* Mesh nodes list */}
            <div className='space-y-2'>
              <div className='flex items-center justify-between'>
                <span className='text-xs font-medium'>
                  已发现组网节点 ({meshNodes.length})
                </span>
                <Button
                  size='sm'
                  className='h-7 text-xs'
                  disabled={selectedIds.size === 0 || importSelectedMut.isPending}
                  onClick={() => importSelectedMut.mutate()}
                >
                  <Plus className='mr-1 size-3.5' />
                  一键导入选中 ({selectedIds.size})
                </Button>
              </div>
              {meshQuery.isError ? (
                <div className='text-muted-foreground rounded-md border border-dashed py-4 text-center text-xs'>
                  异地组网服务未启用或暂无权限，可使用下方手动输入导入。
                </div>
              ) : meshNodes.length === 0 ? (
                <div className='text-muted-foreground rounded-md border border-dashed py-4 text-center text-xs'>
                  暂无已注册的 Headscale / Tailscale 组网节点。
                </div>
              ) : (
                <div className='grid gap-2 sm:grid-cols-2 lg:grid-cols-3'>
                  {meshNodes.map((n) => {
                    const checked = selectedIds.has(n.id)
                    return (
                      <label
                        key={n.id}
                        className='hover:bg-accent/40 flex cursor-pointer items-center gap-2 rounded-md border p-2.5 text-xs'
                      >
                        <Checkbox
                          checked={checked}
                          onCheckedChange={(v) => {
                            setSelectedIds((prev) => {
                              const next = new Set(prev)
                              if (v) next.add(n.id)
                              else next.delete(n.id)
                              return next
                            })
                          }}
                        />
                        <div className='min-w-0 flex-1'>
                          <div className='flex items-center gap-1.5 font-medium'>
                            <span className='truncate'>{n.given_name || n.name}</span>
                            <Badge
                              variant={n.online ? 'default' : 'secondary'}
                              className='px-1 py-0 text-[10px]'
                            >
                              {n.online ? '在线' : '离线'}
                            </Badge>
                          </div>
                          <div className='text-muted-foreground truncate font-mono text-[11px]'>
                            {n.ipv4 || n.name}
                          </div>
                        </div>
                      </label>
                    )
                  })}
                </div>
              )}
            </div>

            {/* Manual entry */}
            <div className='bg-muted/20 grid gap-2 rounded-md border p-3 sm:grid-cols-6'>
              <div className='space-y-1 sm:col-span-2'>
                <Label className='text-xs'>节点名称</Label>
                <Input
                  placeholder='家宽 NAS'
                  value={manualName}
                  onChange={(e) => setManualName(e.target.value)}
                  className='h-8 text-xs'
                />
              </div>
              <div className='space-y-1 sm:col-span-2'>
                <Label className='text-xs'>MagicDNS / 100.x 地址 *</Label>
                <Input
                  placeholder='home-nas.ts.net 或 100.64.0.10'
                  value={manualHost}
                  onChange={(e) => setManualHost(e.target.value)}
                  className='h-8 font-mono text-xs'
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>端口</Label>
                <Input
                  type='number'
                  value={manualPort}
                  onChange={(e) => setManualPort(e.target.value)}
                  className='h-8 font-mono text-xs'
                />
              </div>
              <div className='flex items-end'>
                <Button
                  size='sm'
                  className='h-8 w-full text-xs'
                  disabled={!manualHost.trim() || importManualMut.isPending}
                  onClick={() => importManualMut.mutate()}
                >
                  手动导入
                </Button>
              </div>
              {mode === 'socks5' && (
                <>
                  <div className='space-y-1 sm:col-span-3'>
                    <Label className='text-xs'>SOCKS5 用户名（可选）</Label>
                    <Input
                      value={manualUser}
                      onChange={(e) => setManualUser(e.target.value)}
                      className='h-8 text-xs'
                    />
                  </div>
                  <div className='space-y-1 sm:col-span-3'>
                    <Label className='text-xs'>SOCKS5 密码（可选）</Label>
                    <Input
                      value={manualPass}
                      onChange={(e) => setManualPass(e.target.value)}
                      className='h-8 text-xs'
                    />
                  </div>
                </>
              )}
            </div>
          </CardContent>
        </CollapsibleContent>
      </Card>
    </Collapsible>
  )
}
