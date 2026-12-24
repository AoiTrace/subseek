import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Check, Copy, KeyRound, Network, Play, Plus, Square, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import {
  approveMeshNode,
  buildJoinCommand,
  createMeshKey,
  createMeshNode,
  deleteMeshNode,
  expireMeshNode,
  getMeshConfig,
  getMeshStatus,
  listMeshKeys,
  listMeshNodes,
  revokeMeshKey,
  saveMeshACL,
  startMesh,
  stopMesh,
  updateMeshConfig,
  validateMeshACL,
  type MeshConfig,
} from './api'

export function MeshConsole() {
  const qc = useQueryClient()
  const { data: cfg } = useQuery({ queryKey: ['mesh-config'], queryFn: getMeshConfig })
  const { data: status } = useQuery({ queryKey: ['mesh-status'], queryFn: getMeshStatus })
  const { data: keys = [] } = useQuery({ queryKey: ['mesh-keys'], queryFn: listMeshKeys })
  const { data: nodes = [] } = useQuery({ queryKey: ['mesh-nodes'], queryFn: listMeshNodes })

  const [draft, setDraft] = useState<Partial<MeshConfig>>({})
  const [aclText, setAclText] = useState('')
  const [keyLabel, setKeyLabel] = useState('Edge Agents')
  const [keyTags, setKeyTags] = useState('tag:agent')
  const [rawKey, setRawKey] = useState<string | null>(null)
  const [joinHost, setJoinHost] = useState('edge-1')
  const [joinCmd, setJoinCmd] = useState('')
  const [nodeName, setNodeName] = useState('')
  const [nodeIPv4, setNodeIPv4] = useState('100.64.0.10')

  useEffect(() => {
    if (cfg) {
      setDraft(cfg)
      setAclText(cfg.acl_policy_json)
    }
  }, [cfg])

  const saveCfgMut = useMutation({
    mutationFn: (payload: Partial<MeshConfig>) => updateMeshConfig(payload),
    onSuccess: () => {
      toast.success('已保存组网配置')
      void qc.invalidateQueries({ queryKey: ['mesh-config'] })
      void qc.invalidateQueries({ queryKey: ['mesh-status'] })
    },
    onError: handleServerError,
  })

  const startMut = useMutation({
    mutationFn: startMesh,
    onSuccess: () => {
      toast.success('已按需启动 Headscale/DERP 服务')
      void qc.invalidateQueries({ queryKey: ['mesh-status'] })
    },
    onError: handleServerError,
  })

  const stopMut = useMutation({
    mutationFn: stopMesh,
    onSuccess: () => {
      toast.success('已优雅停止组网托管服务（零后台开销）')
      void qc.invalidateQueries({ queryKey: ['mesh-status'] })
    },
    onError: handleServerError,
  })

  const createKeyMut = useMutation({
    mutationFn: () =>
      createMeshKey({
        label: keyLabel.trim(),
        user_name: 'ops',
        reusable: true,
        ephemeral: false,
        tags: keyTags.split(',').map((s) => s.trim()).filter(Boolean),
        expiry_hours: 168,
      }),
    onSuccess: (res) => {
      setRawKey(res.raw_key)
      toast.success('Pre-Auth Key 已签发（仅展示一次）')
      void qc.invalidateQueries({ queryKey: ['mesh-keys'] })
      void qc.invalidateQueries({ queryKey: ['mesh-status'] })
    },
    onError: handleServerError,
  })

  const genJoinMut = useMutation({
    mutationFn: () =>
      buildJoinCommand({
        auth_key: rawKey ?? '',
        hostname: joinHost.trim(),
        advertise_tags: ['tag:agent'],
        accept_routes: true,
        advertise_exit: false,
      }),
    onSuccess: (res) => setJoinCmd(res.command),
    onError: handleServerError,
  })

  const saveACLMut = useMutation({
    mutationFn: () => saveMeshACL(aclText),
    onSuccess: () => toast.success('ACL 策略已校验并生效'),
    onError: handleServerError,
  })

  const valACLMut = useMutation({
    mutationFn: () => validateMeshACL(aclText),
    onSuccess: (res) =>
      res.valid ? toast.success(`ACL 校验通过（${res.rule_count} 条规则）`) : toast.error(res.errors?.join('；') ?? '校验失败'),
    onError: handleServerError,
  })

  return (
    <div className='container mx-auto space-y-6 px-4 py-6'>
      <div className='flex flex-wrap items-center justify-between gap-4'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-semibold tracking-tight'>
            <Network className='text-primary size-6' />
            Headscale + DERP 异地组网中心
          </h1>
          <p className='text-muted-foreground mt-1 text-sm'>
            默认关闭（零进程、零常驻 Goroutine）；支持按需拉起托管或外置 API 模式与 DERP Map 自动生成。
          </p>
        </div>
        <div className='flex items-center gap-2'>
          <Badge variant={status?.enabled ? 'default' : 'secondary'}>
            {status?.mode ?? 'disabled'}
          </Badge>
          <Badge variant='outline'>
            {status?.binary_found ? '检测到 Headscale' : '外置/无二进制'}
          </Badge>
          <Button size='sm' onClick={() => startMut.mutate()} disabled={!draft.enabled}>
            <Play className='mr-1 size-4' />
            启动
          </Button>
          <Button size='sm' variant='outline' onClick={() => stopMut.mutate()}>
            <Square className='mr-1 size-4' />
            停止
          </Button>
        </div>
      </div>

      <Tabs defaultValue='config' className='space-y-4'>
        <TabsList>
          <TabsTrigger value='config'>核心配置与 DERP</TabsTrigger>
          <TabsTrigger value='nodes'>组网节点拓扑</TabsTrigger>
          <TabsTrigger value='keys'>Pre-Auth Key 与入网指令</TabsTrigger>
          <TabsTrigger value='acl'>ACL 策略</TabsTrigger>
        </TabsList>

        <TabsContent value='config'>
          <Card>
            <CardHeader>
              <CardTitle>Headscale 与内置 DERP 参数</CardTitle>
              <CardDescription>DERP Map 公开端点：<code>{status?.derp_map_url ?? '/api/public/mesh/derp.json'}</code></CardDescription>
            </CardHeader>
            <CardContent className='grid gap-4 md:grid-cols-2'>
              <div className='flex items-center justify-between rounded-md border p-3 md:col-span-2'>
                <div>
                  <Label>启用异地组网子系统</Label>
                  <p className='text-muted-foreground text-xs'>关闭时立即停止托管进程并回收所有后台协程。</p>
                </div>
                <Switch checked={Boolean(draft.enabled)} onCheckedChange={(v) => setDraft((d) => ({ ...d, enabled: v }))} />
              </div>
              <div className='flex items-center justify-between rounded-md border p-3'>
                <Label>宿主机托管 Headscale 进程</Label>
                <Switch checked={Boolean(draft.managed_process)} onCheckedChange={(v) => setDraft((d) => ({ ...d, managed_process: v }))} />
              </div>
              <div className='flex items-center justify-between rounded-md border p-3'>
                <Label>启用 DERP Map 服务</Label>
                <Switch checked={Boolean(draft.derp_enabled)} onCheckedChange={(v) => setDraft((d) => ({ ...d, derp_enabled: v }))} />
              </div>
              <div className='space-y-1'><Label>Server URL</Label><Input value={draft.server_url ?? ''} onChange={(e) => setDraft((d) => ({ ...d, server_url: e.target.value }))} placeholder='https://mesh.example.com' /></div>
              <div className='space-y-1'><Label>监听地址</Label><Input value={draft.listen_addr ?? ''} onChange={(e) => setDraft((d) => ({ ...d, listen_addr: e.target.value }))} /></div>
              <div className='space-y-1'><Label>MagicDNS 基础域名</Label><Input value={draft.base_domain ?? ''} onChange={(e) => setDraft((d) => ({ ...d, base_domain: e.target.value }))} /></div>
              <div className='space-y-1'><Label>DERP 主机名</Label><Input value={draft.derp_hostname ?? ''} onChange={(e) => setDraft((d) => ({ ...d, derp_hostname: e.target.value }))} /></div>
              <div className='space-y-1'><Label>IPv4 网段</Label><Input value={draft.ip_prefix_v4 ?? ''} onChange={(e) => setDraft((d) => ({ ...d, ip_prefix_v4: e.target.value }))} /></div>
              <div className='space-y-1'><Label>IPv6 网段</Label><Input value={draft.ip_prefix_v6 ?? ''} onChange={(e) => setDraft((d) => ({ ...d, ip_prefix_v6: e.target.value }))} /></div>
              <div className='md:col-span-2 flex justify-end'>
                <Button onClick={() => saveCfgMut.mutate(draft)} disabled={saveCfgMut.isPending}>保存配置</Button>
              </div>
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value='nodes'>
          <Card>
            <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-2'>
              <div>
                <CardTitle>组网节点列表</CardTitle>
                <CardDescription>审批节点接入、放行子网路由或一键过期剔除。</CardDescription>
              </div>
              <div className='flex items-center gap-2'>
                <Input placeholder='节点名' className='w-36' value={nodeName} onChange={(e) => setNodeName(e.target.value)} />
                <Input placeholder='100.64.0.10' className='w-36' value={nodeIPv4} onChange={(e) => setNodeIPv4(e.target.value)} />
                <Button
                  size='sm'
                  onClick={() => {
                    if (!nodeName.trim()) return
                    createMeshNode({ name: nodeName.trim(), ipv4: nodeIPv4.trim(), online: false, approved: false })
                      .then(() => {
                        setNodeName('')
                        toast.success('已登记节点')
                        void qc.invalidateQueries({ queryKey: ['mesh-nodes'] })
                      })
                      .catch(handleServerError)
                  }}
                >
                  <Plus className='mr-1 size-4' />登记
                </Button>
              </div>
            </CardHeader>
            <CardContent>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>节点</TableHead>
                    <TableHead>内网地址</TableHead>
                    <TableHead>标签 / 路由</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {nodes.length === 0 ? (
                    <TableRow><TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>暂无组网节点</TableCell></TableRow>
                  ) : (
                    nodes.map((n) => (
                      <TableRow key={n.id}>
                        <TableCell className='font-medium'>{n.given_name || n.name}</TableCell>
                        <TableCell className='font-mono text-xs'>{n.ipv4 || '—'}</TableCell>
                        <TableCell className='text-xs'>{n.tags.join(', ') || '—'}</TableCell>
                        <TableCell>
                          {n.expired ? <Badge variant='destructive'>已过期</Badge> : n.approved ? <Badge>已审批</Badge> : <Badge variant='secondary'>待审批</Badge>}
                        </TableCell>
                        <TableCell className='space-x-1 text-right'>
                          {!n.approved && (
                            <Button size='sm' variant='outline' onClick={() => approveMeshNode(n.id).then(() => qc.invalidateQueries({ queryKey: ['mesh-nodes'] })).catch(handleServerError)}>
                              <Check className='mr-1 size-3.5' />审批
                            </Button>
                          )}
                          <Button size='sm' variant='ghost' onClick={() => expireMeshNode(n.id).then(() => qc.invalidateQueries({ queryKey: ['mesh-nodes'] })).catch(handleServerError)}>过期</Button>
                          <Button size='icon' variant='ghost' onClick={() => deleteMeshNode(n.id).then(() => qc.invalidateQueries({ queryKey: ['mesh-nodes'] })).catch(handleServerError)}>
                            <Trash2 className='size-4' />
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))
                  )}
                </TableBody>
              </Table>
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value='keys' className='space-y-4'>
          <Card>
            <CardHeader>
              <CardTitle>Pre-Auth Key 签发与 Agent 一键入网指令</CardTitle>
              <CardDescription>仅保存 SHA-256 哈希；明文 Key 仅在生成时展示。</CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='flex flex-wrap items-end gap-3'>
                <div className='space-y-1'><Label>标签备注</Label><Input value={keyLabel} onChange={(e) => setKeyLabel(e.target.value)} /></div>
                <div className='space-y-1'><Label>节点 Tags</Label><Input value={keyTags} onChange={(e) => setKeyTags(e.target.value)} /></div>
                <Button onClick={() => createKeyMut.mutate()}><KeyRound className='mr-2 size-4' />签发 Key</Button>
                <Input className='w-40' value={joinHost} onChange={(e) => setJoinHost(e.target.value)} placeholder='hostname' />
                <Button variant='outline' onClick={() => genJoinMut.mutate()}>生成入网指令</Button>
              </div>
              {rawKey && (
                <div className='bg-muted rounded-md border p-3 font-mono text-xs break-all'>
                  新签发 Key：{rawKey}
                </div>
              )}
              {joinCmd && (
                <div className='bg-muted flex items-center justify-between gap-2 rounded-md border p-3 font-mono text-xs'>
                  <span className='break-all'>{joinCmd}</span>
                  <Button size='icon' variant='ghost' onClick={() => { navigator.clipboard?.writeText(joinCmd); toast.success('已复制入网指令') }}>
                    <Copy className='size-4' />
                  </Button>
                </div>
              )}
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>备注</TableHead>
                    <TableHead>前缀</TableHead>
                    <TableHead>Tags</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {keys.map((k) => (
                    <TableRow key={k.id}>
                      <TableCell>{k.label}</TableCell>
                      <TableCell className='font-mono text-xs'>{k.key_prefix}…</TableCell>
                      <TableCell className='text-xs'>{k.tags.join(', ')}</TableCell>
                      <TableCell>{k.revoked_at ? <Badge variant='destructive'>已吊销</Badge> : <Badge>有效</Badge>}</TableCell>
                      <TableCell className='text-right'>
                        {!k.revoked_at && (
                          <Button size='sm' variant='ghost' onClick={() => revokeMeshKey(k.id).then(() => qc.invalidateQueries({ queryKey: ['mesh-keys'] })).catch(handleServerError)}>吊销</Button>
                        )}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value='acl'>
          <Card>
            <CardHeader>
              <CardTitle>ACL 访问控制策略 (JSON)</CardTitle>
              <CardDescription>保存前强制校验 action / src / dst 结构。</CardDescription>
            </CardHeader>
            <CardContent className='space-y-3'>
              <Textarea rows={12} className='font-mono text-xs' value={aclText} onChange={(e) => setAclText(e.target.value)} />
              <div className='flex justify-end gap-2'>
                <Button variant='outline' onClick={() => valACLMut.mutate()}>校验 JSON</Button>
                <Button onClick={() => saveACLMut.mutate()}>保存策略</Button>
              </div>
            </CardContent>
          </Card>
        </TabsContent>
      </Tabs>
    </div>
  )
}
