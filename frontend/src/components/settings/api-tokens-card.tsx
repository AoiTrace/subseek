import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Bot, Copy, KeyRound, Plus, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { copyToClipboard, formatDateTime } from '@/lib/subseek-api'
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
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { ConfirmDialog } from '@/components/confirm-dialog'
import {
  buildAgentMCPPrompt,
  createUserAPIToken,
  deleteUserAPIToken,
  getMCPEndpointURL,
  listUserAPITokens,
  SCOPE_LABELS,
  type UserAPIToken,
  type UserAPITokenCreateResult,
} from './phase3-profile-api'

interface APITokensCardProps {
  enabled: boolean
}

export function APITokensCard({ enabled }: APITokensCardProps) {
  const queryClient = useQueryClient()
  const [createOpen, setCreateOpen] = useState(false)
  const [issued, setIssued] = useState<UserAPITokenCreateResult | null>(null)
  const [removing, setRemoving] = useState<UserAPIToken | null>(null)

  const [name, setName] = useState('')
  const [expiryDays, setExpiryDays] = useState('90')
  const [selectedScopes, setSelectedScopes] = useState<string[]>([])

  const tokensQuery = useQuery({
    queryKey: ['user-api-tokens'],
    queryFn: listUserAPITokens,
    enabled,
  })

  const allowedScopes = tokensQuery.data?.allowed_scopes ?? []

  useEffect(() => {
    if (createOpen && selectedScopes.length === 0 && allowedScopes.length > 0) {
      setSelectedScopes(
        allowedScopes.filter(
          (sc) =>
            sc === 'mcp:connect' ||
            sc.endsWith(':read')
        ).slice(0, 4)
      )
    }
  }, [createOpen, allowedScopes, selectedScopes.length])

  const createMutation = useMutation({
    mutationFn: () =>
      createUserAPIToken({
        name: name.trim(),
        scopes: selectedScopes,
        expiry_days: Math.max(0, Number(expiryDays) || 0),
      }),
    onSuccess: (res) => {
      setCreateOpen(false)
      setName('')
      setIssued(res)
      toast.success('API 令牌已创建（明文仅展示这一次）')
      void queryClient.invalidateQueries({ queryKey: ['user-api-tokens'] })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => deleteUserAPIToken(id),
    onSuccess: () => {
      setRemoving(null)
      toast.success('API 令牌已删除')
      void queryClient.invalidateQueries({ queryKey: ['user-api-tokens'] })
    },
    onError: handleServerError,
  })

  const toggleScope = (scope: string) => {
    setSelectedScopes((prev) =>
      prev.includes(scope) ? prev.filter((s) => s !== scope) : [...prev, scope]
    )
  }

  const tokens = tokensQuery.data?.tokens ?? []
  const mcpEndpoint = tokensQuery.data?.mcp_endpoint || getMCPEndpointURL()

  return (
    <Card>
      <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3'>
        <div>
          <CardTitle className='flex items-center gap-2'>
            <Bot className='text-primary size-5' />
            API 令牌与 AI Agent MCP 接入
          </CardTitle>
          <CardDescription className='mt-1'>
            创建带 Scope 最小权限的 Scoped Token（
            <code className='font-mono text-xs'>ssk_...</code>
            ），创建时仅展示一次明文，支持一键复制给 AI Agent 自动接入{' '}
            <code className='font-mono text-xs'>{mcpEndpoint}</code>。
          </CardDescription>
        </div>
        <Button size='sm' onClick={() => setCreateOpen(true)}>
          <Plus className='mr-1.5 size-4' />
          创建 API 令牌
        </Button>
      </CardHeader>
      <CardContent className='overflow-x-auto'>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>名称 / 前缀</TableHead>
              <TableHead>权限 Scopes</TableHead>
              <TableHead>有效期</TableHead>
              <TableHead className='text-right'>操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {tokens.length === 0 ? (
              <TableRow>
                <TableCell
                  colSpan={4}
                  className='text-muted-foreground py-6 text-center text-xs'
                >
                  暂无 API 令牌，点击右上角创建并接入 AI Agent。
                </TableCell>
              </TableRow>
            ) : (
              tokens.map((tok) => (
                <TableRow key={tok.id}>
                  <TableCell>
                    <div className='text-sm font-medium'>{tok.name}</div>
                    <div className='text-muted-foreground font-mono text-xs'>
                      {tok.token_prefix}…
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className='flex max-w-xs flex-wrap gap-1'>
                      {(tok.scopes ?? []).map((sc) => (
                        <Badge
                          key={sc}
                          variant='outline'
                          className='font-mono text-[10px]'
                        >
                          {sc}
                        </Badge>
                      ))}
                    </div>
                  </TableCell>
                  <TableCell className='text-muted-foreground text-xs whitespace-nowrap'>
                    {tok.revoked_at ? (
                      <Badge variant='destructive'>已吊销</Badge>
                    ) : tok.expires_at ? (
                      formatDateTime(tok.expires_at)
                    ) : (
                      '永不过期'
                    )}
                  </TableCell>
                  <TableCell className='text-right'>
                    <div className='flex justify-end gap-1'>
                      <Button
                        type='button'
                        size='sm'
                        variant='outline'
                        className='h-7 px-2 text-xs'
                        onClick={() => {
                          const prompt = buildAgentMCPPrompt({
                            endpoint: mcpEndpoint,
                            token: `${tok.token_prefix}<请替换为完整Token>`,
                            scopes: tok.scopes ?? [],
                            name: tok.name,
                          })
                          void copyToClipboard(prompt, ' AI Agent MCP 引导词')
                        }}
                      >
                        <Bot className='mr-1 size-3.5' />
                        MCP 引导词
                      </Button>
                      <Button
                        type='button'
                        size='icon'
                        variant='ghost'
                        className='size-7'
                        onClick={() => setRemoving(tok)}
                      >
                        <Trash2 className='text-destructive size-3.5' />
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </CardContent>

      {/* 创建令牌弹窗 */}
      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent className='max-w-lg'>
          <DialogHeader>
            <DialogTitle>创建 Scoped API 令牌</DialogTitle>
            <DialogDescription>
              按最小权限原则勾选 Scope，如需接入 MCP 服务请保留{' '}
              <code className='font-mono text-xs'>mcp:connect</code>。
            </DialogDescription>
          </DialogHeader>
          <div className='space-y-4'>
            <div className='grid grid-cols-1 gap-3 sm:grid-cols-2'>
              <div className='space-y-1.5'>
                <Label htmlFor='user-token-name'>令牌名称</Label>
                <Input
                  id='user-token-name'
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder='例如：Claude Code 助手'
                />
              </div>
              <div className='space-y-1.5'>
                <Label htmlFor='user-token-expiry'>有效期（天，0=永不过期）</Label>
                <Input
                  id='user-token-expiry'
                  type='number'
                  min={0}
                  value={expiryDays}
                  onChange={(e) => setExpiryDays(e.target.value)}
                />
              </div>
            </div>

            <div className='space-y-2'>
              <Label>权限 Scopes（已选 {selectedScopes.length}）</Label>
              <div className='grid max-h-60 grid-cols-1 gap-2 overflow-y-auto rounded-md border p-3 sm:grid-cols-2'>
                {allowedScopes.map((scope) => (
                  <label
                    key={scope}
                    className='flex cursor-pointer items-start gap-2 text-xs'
                  >
                    <Checkbox
                      checked={selectedScopes.includes(scope)}
                      onCheckedChange={() => toggleScope(scope)}
                    />
                    <span>
                      <div className='font-mono font-medium'>{scope}</div>
                      {SCOPE_LABELS[scope] && (
                        <div className='text-muted-foreground'>
                          {SCOPE_LABELS[scope]}
                        </div>
                      )}
                    </span>
                  </label>
                ))}
              </div>
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setCreateOpen(false)}>
              取消
            </Button>
            <Button
              disabled={
                !name.trim() ||
                selectedScopes.length === 0 ||
                createMutation.isPending
              }
              onClick={() => createMutation.mutate()}
            >
              <KeyRound className='mr-1.5 size-4' />
              {createMutation.isPending ? '创建中…' : '创建令牌'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* 明文令牌一次性展示弹窗 */}
      <Dialog
        open={Boolean(issued)}
        onOpenChange={(o) => !o && setIssued(null)}
      >
        <DialogContent className='max-w-xl'>
          <DialogHeader>
            <DialogTitle>API 令牌已创建（明文仅展示这一次）</DialogTitle>
            <DialogDescription>
              服务端仅存储 SHA-256 哈希，关闭窗口后将无法再次查看完整令牌。
            </DialogDescription>
          </DialogHeader>
          {issued && (
            <div className='space-y-4'>
              <div className='space-y-1.5'>
                <Label className='text-xs'>Bearer Token（ssk_...）</Label>
                <div className='bg-muted rounded-md border p-3 font-mono text-xs break-all select-all'>
                  {issued.raw_token || '（后端未返回明文）'}
                </div>
              </div>
              <div className='space-y-1.5'>
                <Label className='text-xs'>MCP Streamable HTTP 端点</Label>
                <div className='bg-muted/40 rounded-md border px-3 py-2 font-mono text-xs'>
                  {getMCPEndpointURL(issued.mcp_endpoint || mcpEndpoint)}
                </div>
              </div>
              <div className='flex flex-wrap gap-2'>
                <Button
                  type='button'
                  variant='outline'
                  disabled={!issued.raw_token}
                  onClick={() =>
                    void copyToClipboard(issued.raw_token, ' API 令牌')
                  }
                >
                  <Copy className='mr-1.5 size-4' />
                  复制令牌
                </Button>
                <Button
                  type='button'
                  onClick={() => {
                    const prompt =
                      issued.mcp_prompt ||
                      buildAgentMCPPrompt({
                        endpoint: getMCPEndpointURL(
                          issued.mcp_endpoint || mcpEndpoint
                        ),
                        token: issued.raw_token || '<YOUR_TOKEN>',
                        scopes: issued.token.scopes ?? [],
                        name: issued.token.name,
                      })
                    void copyToClipboard(prompt, ' AI Agent 一键接入引导词')
                  }}
                >
                  <Bot className='mr-1.5 size-4' />
                  复制给 AI Agent 一键接入
                </Button>
              </div>
            </div>
          )}
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(removing)}
        onOpenChange={(o) => !o && setRemoving(null)}
        title='删除 API 令牌'
        desc={
          removing
            ? `确定删除令牌「${removing.name} (${removing.token_prefix}…)」吗？使用该令牌的 AI Agent 与脚本将立即失去访问权限。`
            : ''
        }
        cancelBtnText='取消'
        confirmText='确认删除'
        destructive
        isLoading={deleteMutation.isPending}
        handleConfirm={() => removing && deleteMutation.mutate(removing.id)}
      />
    </Card>
  )
}
