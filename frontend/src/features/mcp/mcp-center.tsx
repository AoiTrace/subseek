import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Ban, Bot, Copy, KeyRound, Plus, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  createAPIToken,
  deleteAPIToken,
  getMCPConfig,
  getMCPSnippets,
  listAPITokens,
  listMCPScopes,
  revokeAPIToken,
  updateMCPConfig,
} from './api'

function copy(text: string, label: string) {
  navigator.clipboard?.writeText(text).then(
    () => toast.success(`已复制${label}`),
    () => toast.error('复制失败')
  )
}

export function MCPCenter() {
  const qc = useQueryClient()
  const { data: cfg } = useQuery({ queryKey: ['mcp-config'], queryFn: getMCPConfig })
  const { data: scopes = [] } = useQuery({ queryKey: ['mcp-scopes'], queryFn: listMCPScopes })
  const { data: tokens = [] } = useQuery({ queryKey: ['mcp-tokens'], queryFn: listAPITokens })
  const { data: snippets } = useQuery({ queryKey: ['mcp-snippets'], queryFn: getMCPSnippets })

  const [createOpen, setCreateOpen] = useState(false)
  const [issuedToken, setIssuedToken] = useState<string | null>(null)
  const [name, setName] = useState('')
  const [selectedScopes, setSelectedScopes] = useState<string[]>(['mcp:connect', 'servers:read', 'ledger:read'])
  const [allowedIPs, setAllowedIPs] = useState('')
  const [expiryDays, setExpiryDays] = useState('90')

  const toggleMut = useMutation({
    mutationFn: (enabled: boolean) => updateMCPConfig({ enabled }),
    onSuccess: (next) => {
      toast.success(next.enabled ? '已开启 /mcp 服务' : '已关闭 /mcp 并清空活跃会话')
      void qc.invalidateQueries({ queryKey: ['mcp-config'] })
    },
    onError: handleServerError,
  })

  const createMut = useMutation({
    mutationFn: () =>
      createAPIToken({
        name: name.trim(),
        scopes: selectedScopes,
        allowed_ips: allowedIPs.split(',').map((s) => s.trim()).filter(Boolean),
        expiry_days: Math.max(0, Number(expiryDays) || 0),
      }),
    onSuccess: (res) => {
      setCreateOpen(false)
      setName('')
      setIssuedToken(res.raw_token)
      toast.success('已签发 Scoped API Token（仅展示一次）')
      void qc.invalidateQueries({ queryKey: ['mcp-tokens'] })
    },
    onError: handleServerError,
  })

  const revokeMut = useMutation({
    mutationFn: revokeAPIToken,
    onSuccess: () => {
      toast.success('令牌已立即吊销')
      void qc.invalidateQueries({ queryKey: ['mcp-tokens'] })
    },
    onError: handleServerError,
  })

  const delMut = useMutation({
    mutationFn: deleteAPIToken,
    onSuccess: () => {
      toast.success('已删除令牌记录')
      void qc.invalidateQueries({ queryKey: ['mcp-tokens'] })
    },
    onError: handleServerError,
  })

  const toggleScope = (scope: string) => {
    setSelectedScopes((prev) => (prev.includes(scope) ? prev.filter((s) => s !== scope) : [...prev, scope]))
  }

  return (
    <div className='container mx-auto space-y-6 px-4 py-6'>
      <div className='flex flex-wrap items-center justify-between gap-4'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-semibold tracking-tight'>
            <Bot className='text-primary size-6' />
            AI Agent MCP 运维中心
          </h1>
          <p className='text-muted-foreground mt-1 text-sm'>
            Streamable HTTP <code>/mcp</code> 接口，按最小 Scope 授权校验；关闭状态零后台开销。
          </p>
        </div>
        <div className='flex items-center gap-3 rounded-md border px-4 py-2'>
          <span className='text-sm'>MCP 服务开关</span>
          <Switch checked={Boolean(cfg?.enabled)} onCheckedChange={(v) => toggleMut.mutate(v)} />
          <Badge variant={cfg?.enabled ? 'default' : 'secondary'}>
            {cfg?.enabled ? `在线 · ${cfg.active_sessions} 会话` : '已关闭'}
          </Badge>
        </div>
      </div>

      <Tabs defaultValue='tokens' className='space-y-4'>
        <TabsList>
          <TabsTrigger value='tokens'>Scoped API Tokens</TabsTrigger>
          <TabsTrigger value='snippets'>客户端一键配置</TabsTrigger>
        </TabsList>

        <TabsContent value='tokens'>
          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0'>
              <div>
                <CardTitle>令牌管理</CardTitle>
                <CardDescription>仅存储 SHA-256 哈希与前缀（<code>ssk_*</code>），支持 IP 白名单与立即吊销。</CardDescription>
              </div>
              <Button onClick={() => setCreateOpen(true)}>
                <Plus className='mr-2 size-4' />
                签发 Token
              </Button>
            </CardHeader>
            <CardContent>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>名称 / 前缀</TableHead>
                    <TableHead>权限 Scopes</TableHead>
                    <TableHead>IP 白名单</TableHead>
                    <TableHead>状态</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {tokens.length === 0 ? (
                    <TableRow><TableCell colSpan={5} className='text-muted-foreground py-8 text-center'>暂未签发 API Token</TableCell></TableRow>
                  ) : (
                    tokens.map((tok) => (
                      <TableRow key={tok.id}>
                        <TableCell>
                          <div className='font-medium'>{tok.name}</div>
                          <div className='text-muted-foreground font-mono text-xs'>{tok.token_prefix}…</div>
                        </TableCell>
                        <TableCell>
                          <div className='flex max-w-md flex-wrap gap-1'>
                            {tok.scopes.map((sc) => (
                              <Badge key={sc} variant='outline' className='font-mono text-[11px]'>{sc}</Badge>
                            ))}
                          </div>
                        </TableCell>
                        <TableCell className='text-xs'>{tok.allowed_ips.length ? tok.allowed_ips.join(', ') : '不限'}</TableCell>
                        <TableCell>
                          {tok.revoked_at ? <Badge variant='destructive'>已吊销</Badge> : <Badge>有效</Badge>}
                        </TableCell>
                        <TableCell className='space-x-1 text-right'>
                          {!tok.revoked_at && (
                            <Button size='sm' variant='outline' onClick={() => revokeMut.mutate(tok.id)}>
                              <Ban className='mr-1 size-3.5' />吊销
                            </Button>
                          )}
                          <Button size='icon' variant='ghost' onClick={() => delMut.mutate(tok.id)}>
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

        <TabsContent value='snippets' className='grid gap-4 lg:grid-cols-3'>
          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0'>
              <CardTitle className='text-base'>Claude Code JSON</CardTitle>
              <Button size='sm' variant='outline' onClick={() => snippets && copy(JSON.stringify(snippets.claude_code, null, 2), 'Claude Code 配置')}>
                <Copy className='mr-1 size-3.5' />复制
              </Button>
            </CardHeader>
            <CardContent>
              <pre className='bg-muted overflow-x-auto rounded-md border p-3 font-mono text-xs'>
                {snippets ? JSON.stringify(snippets.claude_code, null, 2) : '加载中…'}
              </pre>
            </CardContent>
          </Card>
          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0'>
              <CardTitle className='text-base'>Cursor JSON</CardTitle>
              <Button size='sm' variant='outline' onClick={() => snippets && copy(JSON.stringify(snippets.cursor, null, 2), 'Cursor 配置')}>
                <Copy className='mr-1 size-3.5' />复制
              </Button>
            </CardHeader>
            <CardContent>
              <pre className='bg-muted overflow-x-auto rounded-md border p-3 font-mono text-xs'>
                {snippets ? JSON.stringify(snippets.cursor, null, 2) : '加载中…'}
              </pre>
            </CardContent>
          </Card>
          <Card>
            <CardHeader className='flex flex-row items-center justify-between space-y-0'>
              <CardTitle className='text-base'>Codex TOML</CardTitle>
              <Button size='sm' variant='outline' onClick={() => snippets && copy(snippets.codex_toml, 'Codex 配置')}>
                <Copy className='mr-1 size-3.5' />复制
              </Button>
            </CardHeader>
            <CardContent>
              <pre className='bg-muted overflow-x-auto rounded-md border p-3 font-mono text-xs'>
                {snippets?.codex_toml ?? '加载中…'}
              </pre>
            </CardContent>
          </Card>
        </TabsContent>
      </Tabs>

      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent className='max-w-lg'>
          <DialogHeader>
            <DialogTitle>签发 Scoped API Token</DialogTitle>
            <DialogDescription>按最小权限原则勾选 Scope，连接 `/mcp` 必须包含 `mcp:connect`。</DialogDescription>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='space-y-1'><Label>令牌名称</Label><Input value={name} onChange={(e) => setName(e.target.value)} placeholder='Claude Ops Agent' /></div>
            <div className='grid grid-cols-2 gap-3'>
              <div className='space-y-1'><Label>有效期 (天, 0=永不过期)</Label><Input type='number' value={expiryDays} onChange={(e) => setExpiryDays(e.target.value)} /></div>
              <div className='space-y-1'><Label>IP/CIDR 白名单 (逗号分隔)</Label><Input value={allowedIPs} onChange={(e) => setAllowedIPs(e.target.value)} placeholder='留空不限' /></div>
            </div>
            <div className='space-y-2'>
              <Label>权限范围 ({selectedScopes.length})</Label>
              <div className='grid max-h-60 grid-cols-1 gap-2 overflow-y-auto rounded-md border p-3 sm:grid-cols-2'>
                {scopes.map((s) => (
                  <label key={s.scope} className='flex cursor-pointer items-start gap-2 text-xs'>
                    <Checkbox checked={selectedScopes.includes(s.scope)} onCheckedChange={() => toggleScope(s.scope)} />
                    <span>
                      <div className='font-mono font-medium'>{s.scope}</div>
                      <div className='text-muted-foreground'>{s.description}</div>
                    </span>
                  </label>
                ))}
              </div>
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setCreateOpen(false)}>取消</Button>
            <Button onClick={() => createMut.mutate()} disabled={!name.trim() || selectedScopes.length === 0}>
              <KeyRound className='mr-2 size-4' />签发
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={Boolean(issuedToken)} onOpenChange={(o) => !o && setIssuedToken(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>API Token 已签发（仅展示一次）</DialogTitle>
            <DialogDescription>请妥善保存该 Token，服务端仅留存 SHA-256 哈希。</DialogDescription>
          </DialogHeader>
          <div className='bg-muted rounded-md border p-3 font-mono text-xs break-all'>{issuedToken}</div>
          <DialogFooter>
            <Button onClick={() => issuedToken && copy(issuedToken, 'API Token')}>
              <Copy className='mr-2 size-4' />复制
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
