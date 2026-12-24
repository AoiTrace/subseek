// @ts-nocheck
import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Plus, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

type ServerForm = {
  key: string
  id?: number
  server_id: string
  name: string
  traffic_method: string
  monthly_traffic_gb: number | string | null
}

type ProbeConfigResponse = {
  probe_type: string
  address: string
  servers: Array<{
    id: number
    server_id: string
    name: string
    traffic_method: string
    monthly_traffic_gb: number
    position: number
    monthly_traffic_bytes: number
  }>
  created_at?: string
  updated_at?: string
}

const PROBE_TYPES = [
  { value: 'nezha', label: '哪吒面板' },
  { value: 'nezhav0', label: '哪吒 V0' },
  { value: 'dstatus', label: 'DStatus' },
  { value: 'komari', label: 'Komari' },
]

const TRAFFIC_METHODS = [
  { value: 'both', label: '上下行总和' },
  { value: 'up', label: '仅上行' },
  { value: 'down', label: '仅下行' },
]

/**
 * Losslessly preserved legacy external probe data-source tab
 * (Nezha / Nezha V0 / DStatus / Komari -> /api/admin/probe-config & /api/admin/probe-sync).
 */
export function ExternalProbeTab({ enabled }: { enabled: boolean }) {
  const queryClient = useQueryClient()
  const [formState, setFormState] = useState({
    probeType: 'nezha',
    address: '',
    servers: [] as ServerForm[],
  })
  const [syncLoading, setSyncLoading] = useState(false)

  const generateKey = () =>
    typeof crypto !== 'undefined' && crypto?.randomUUID
      ? crypto.randomUUID()
      : Math.random().toString(36).slice(2, 10)

  const { data: configData, isLoading: configLoading } = useQuery({
    queryKey: ['probe-config'],
    queryFn: async () => {
      const response = await api.get('/api/admin/probe-config')
      return response.data as { config: ProbeConfigResponse }
    },
    enabled,
    staleTime: 5 * 60 * 1000,
  })

  useEffect(() => {
    const config = configData?.config
    if (!config) return
    const normalizedType = (config.probe_type ?? '').toLowerCase().trim()
    const fallbackType = PROBE_TYPES[0]?.value ?? 'nezha'
    const matchedType = PROBE_TYPES.some((item) => item.value === normalizedType)
      ? normalizedType
      : fallbackType

    setFormState({
      probeType: matchedType,
      address: config.address?.trim() ?? '',
      servers: (config.servers ?? []).map((server) => ({
        key: `${server.id ?? server.server_id}-${server.position}`,
        id: server.id,
        server_id: server.server_id,
        name: server.name,
        traffic_method: server.traffic_method,
        monthly_traffic_gb: Number.isFinite(server.monthly_traffic_gb)
          ? Number(server.monthly_traffic_gb)
          : 0,
      })),
    })
  }, [configData])

  const dateFormatter = useMemo(
    () =>
      new Intl.DateTimeFormat('zh-CN', {
        dateStyle: 'medium',
        timeStyle: 'short',
        hour12: false,
      }),
    []
  )

  const lastUpdated = useMemo(() => {
    const updatedAt = configData?.config?.updated_at
    if (!updatedAt || updatedAt.startsWith('0001-01-01')) return null
    const date = new Date(updatedAt)
    return Number.isNaN(date.getTime()) ? null : dateFormatter.format(date)
  }, [configData, dateFormatter])

  const mutation = useMutation({
    mutationFn: async () => {
      const payload = {
        probe_type: formState.probeType,
        address: formState.address.trim(),
        servers: formState.servers.map((server) => ({
          server_id: server.server_id.trim(),
          name: server.name.trim(),
          traffic_method: server.traffic_method,
          monthly_traffic_gb:
            typeof server.monthly_traffic_gb === 'number'
              ? server.monthly_traffic_gb
              : typeof server.monthly_traffic_gb === 'string' && server.monthly_traffic_gb.trim()
                ? Number(server.monthly_traffic_gb.trim())
                : 0,
        })),
      }
      const response = await api.put('/api/admin/probe-config', payload)
      return response.data as { config: ProbeConfigResponse }
    },
    onSuccess: (data) => {
      toast.success('探针配置已保存')
      queryClient.setQueryData(['probe-config'], { config: data.config })
      queryClient.invalidateQueries({ queryKey: ['traffic-summary'] })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: async () => (await api.delete('/api/admin/probe-config')).data,
    onSuccess: () => {
      toast.success('探针配置已删除')
      setFormState({ probeType: 'nezha', address: '', servers: [] })
      queryClient.invalidateQueries({ queryKey: ['probe-config'] })
      queryClient.invalidateQueries({ queryKey: ['traffic-summary'] })
      queryClient.invalidateQueries({ queryKey: ['nodes'] })
    },
    onError: handleServerError,
  })

  const handleServerChange = (index: number, field: keyof ServerForm, value: string | number | null) => {
    setFormState((prev) => {
      const servers = [...prev.servers]
      let nextValue: string | number | null = value
      if (field === 'monthly_traffic_gb' && typeof value === 'string') {
        nextValue = value.trim() === '' ? null : value.trim()
      }
      servers.splice(index, 1, { ...servers[index], [field]: nextValue as any })
      return { ...prev, servers }
    })
  }

  const handleSyncServers = async () => {
    if (!formState.address.trim()) {
      toast.error('请先填写探针面板地址')
      return
    }
    setSyncLoading(true)
    try {
      const baseURL = formState.address.trim().replace(/\/$/, '')
      const response = await api.post('/api/admin/probe-sync', {
        probe_type: formState.probeType,
        address: baseURL,
      })
      const servers: Array<any> = response.data?.servers ?? []
      if (servers.length === 0) {
        toast.error('未从面板获取到服务器列表')
        return
      }
      const mapped = servers.map((server, index) => ({
        key: `${server.server_id || 'server'}-${index}-${generateKey()}`,
        server_id: server.server_id ?? '',
        name: server.name ?? `服务器 ${index + 1}`,
        traffic_method: server.traffic_method ?? 'both',
        monthly_traffic_gb:
          formState.probeType === 'nezhav0' ? 0 : server.monthly_traffic_gb ?? (formState.probeType === 'dstatus' ? 0 : null),
      }))
      setFormState((prev) => ({ ...prev, servers: mapped }))
      toast.success('已从面板同步服务器列表')
    } catch (error) {
      toast.error(error instanceof Error ? error.message : '同步服务器失败，请检查面板地址或网络')
    } finally {
      setSyncLoading(false)
    }
  }

  const handleSubmit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!formState.address.trim()) return toast.error('请输入探针地址')
    if (!formState.probeType) return toast.error('请选择探针类型')
    if (formState.servers.length === 0) return toast.error('请至少添加一个服务器节点')
    for (const server of formState.servers) {
      if (!server.server_id.trim()) return toast.error('服务器 ID 不能为空')
      if (!server.name.trim()) return toast.error('服务器名称不能为空')
      const monthlyValue =
        typeof server.monthly_traffic_gb === 'number'
          ? server.monthly_traffic_gb
          : typeof server.monthly_traffic_gb === 'string' && server.monthly_traffic_gb.trim()
            ? Number(server.monthly_traffic_gb.trim())
            : NaN
      if (!Number.isFinite(monthlyValue) || monthlyValue <= 0) {
        return toast.error('请填写服务器月流量（GB）')
      }
    }
    mutation.mutate()
  }

  if (configLoading) {
    return (
      <Card className='border-dashed shadow-none'>
        <CardContent className='text-muted-foreground py-12 text-center text-sm'>
          正在读取外部探针配置…
        </CardContent>
      </Card>
    )
  }

  return (
    <form className='space-y-6' onSubmit={handleSubmit}>
      <div className='flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between'>
        <div>
          <h2 className='text-xl font-semibold tracking-tight'>外部探针数据源（哪吒 / DStatus / Komari）</h2>
          <p className='text-muted-foreground text-sm'>
            保留既有外部面板流量同步配置，兼容 traffic 汇总接口。
            {lastUpdated ? <span className='ml-2'>最近保存：{lastUpdated}</span> : null}
          </p>
        </div>
        <div className='flex gap-2'>
          <AlertDialog>
            <AlertDialogTrigger asChild>
              <Button
                type='button'
                variant='destructive'
                disabled={deleteMutation.isPending || !configData?.config?.address}
              >
                {deleteMutation.isPending ? '删除中…' : '删除配置'}
              </Button>
            </AlertDialogTrigger>
            <AlertDialogContent>
              <AlertDialogHeader>
                <AlertDialogTitle>确认删除探针配置</AlertDialogTitle>
                <AlertDialogDescription>
                  此操作将删除探针配置、所有服务器数据，并解除所有节点与探针的绑定关系。此操作不可撤销。
                </AlertDialogDescription>
              </AlertDialogHeader>
              <AlertDialogFooter>
                <AlertDialogCancel>取消</AlertDialogCancel>
                <AlertDialogAction
                  onClick={() => deleteMutation.mutate()}
                  className='bg-destructive text-destructive-foreground hover:bg-destructive/90'
                >
                  确认删除
                </AlertDialogAction>
              </AlertDialogFooter>
            </AlertDialogContent>
          </AlertDialog>
          <Button type='submit' disabled={mutation.isPending}>
            {mutation.isPending ? '保存中…' : '保存配置'}
          </Button>
        </div>
      </div>

      <Card>
        <CardHeader>
          <CardTitle>探针信息</CardTitle>
          <CardDescription>支持哪吒、哪吒 V0、DStatus、Komari 四种外部探针类型。</CardDescription>
        </CardHeader>
        <CardContent className='grid gap-6 sm:grid-cols-2'>
          <div className='space-y-2'>
            <Label htmlFor='ext-probe-type'>探针类型</Label>
            <Select
              key={formState.probeType}
              value={formState.probeType}
              onValueChange={(value) => setFormState((prev) => ({ ...prev, probeType: value }))}
            >
              <SelectTrigger id='ext-probe-type'>
                <SelectValue placeholder='选择探针类型' />
              </SelectTrigger>
              <SelectContent>
                {PROBE_TYPES.map((item) => (
                  <SelectItem key={item.value} value={item.value}>
                    {item.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-2'>
            <Label htmlFor='ext-probe-address'>面板地址</Label>
            <Input
              id='ext-probe-address'
              value={formState.address}
              onChange={(event) => setFormState((prev) => ({ ...prev, address: event.target.value }))}
              placeholder='例如：https://panel.example.com'
            />
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader className='flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between'>
          <div>
            <CardTitle>服务器列表</CardTitle>
            <CardDescription>为每个服务器填写月流量（GB），该字段为必填项。</CardDescription>
          </div>
          <div className='flex flex-wrap gap-2'>
            <Button
              type='button'
              variant='secondary'
              size='sm'
              onClick={handleSyncServers}
              disabled={syncLoading}
            >
              {syncLoading ? '同步中…' : '从面板同步'}
            </Button>
            <Button
              type='button'
              variant='outline'
              size='sm'
              onClick={() =>
                setFormState((prev) => ({
                  ...prev,
                  servers: [
                    ...prev.servers,
                    { key: generateKey(), server_id: '', name: '', traffic_method: 'both', monthly_traffic_gb: null },
                  ],
                }))
              }
            >
              <Plus className='mr-2 size-4' />新增服务器
            </Button>
          </div>
        </CardHeader>
        <CardContent className='overflow-x-auto'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className='min-w-[140px]'>服务器 ID</TableHead>
                <TableHead className='min-w-[140px]'>显示名称</TableHead>
                <TableHead className='min-w-[120px]'>流量统计</TableHead>
                <TableHead className='min-w-[140px]'>月流量 (GB)</TableHead>
                <TableHead className='w-[60px]' />
              </TableRow>
            </TableHeader>
            <TableBody>
              {formState.servers.map((server, index) => (
                <TableRow key={server.key}>
                  <TableCell>
                    <Input
                      value={server.server_id}
                      onChange={(e) => handleServerChange(index, 'server_id', e.target.value)}
                      placeholder='服务器唯一 ID'
                    />
                  </TableCell>
                  <TableCell>
                    <Input
                      value={server.name}
                      onChange={(e) => handleServerChange(index, 'name', e.target.value)}
                      placeholder='用于展示的名称'
                    />
                  </TableCell>
                  <TableCell>
                    <Select
                      value={server.traffic_method}
                      onValueChange={(value) => handleServerChange(index, 'traffic_method', value)}
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {TRAFFIC_METHODS.map((item) => (
                          <SelectItem key={item.value} value={item.value}>
                            {item.label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </TableCell>
                  <TableCell>
                    <Input
                      type='number'
                      inputMode='decimal'
                      min={0}
                      step='0.01'
                      value={server.monthly_traffic_gb ?? ''}
                      onChange={(e) => handleServerChange(index, 'monthly_traffic_gb', e.target.value)}
                      placeholder='必填'
                    />
                  </TableCell>
                  <TableCell className='text-right'>
                    <Button
                      type='button'
                      variant='outline'
                      size='icon'
                      className='text-destructive hover:bg-destructive/10'
                      onClick={() =>
                        setFormState((prev) => ({
                          ...prev,
                          servers: prev.servers.filter((_, idx) => idx !== index),
                        }))
                      }
                    >
                      <Trash2 className='size-4' />
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
              {formState.servers.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>
                    尚未配置服务器，请点击右上角「从面板同步」或「新增服务器」。
                  </TableCell>
                </TableRow>
              ) : null}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
    </form>
  )
}
