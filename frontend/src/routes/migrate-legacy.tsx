import { useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { createFileRoute, redirect } from '@tanstack/react-router'
import {
  CheckCircle2,
  DatabaseZap,
  Radar,
  UploadCloud,
} from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { notifyNodeSyncWarnings } from '@/lib/node-sync-toast'
import { profileQueryFn } from '@/lib/profile'
import {
  claimRemoteInbounds,
  executeLegacyMigration,
  listAdminPackages,
  listServers,
  scanRemoteInbounds,
  uploadLegacyDB,
} from '@/lib/subseek-api'
import type {
  MigrationPreview,
  MigrationResult,
  ScanCandidate,
} from '@/lib/subseek-types'
import { useAuthStore } from '@/stores/auth-store'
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
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

export const Route = createFileRoute('/migrate-legacy')({
  beforeLoad: () => {
    if (!useAuthStore.getState().auth.accessToken) {
      throw redirect({ to: '/login' })
    }
  },
  component: MigrateLegacyPage,
})

function MigrateLegacyPage() {
  const { auth } = useAuthStore()
  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
  })
  const isAdmin = Boolean(profile?.is_admin)

  // DB Migration state
  const [preview, setPreview] = useState<MigrationPreview | null>(null)
  const [targetPkgId, setTargetPkgId] = useState('none')
  const [migrationResult, setMigrationResult] = useState<MigrationResult | null>(null)

  // Remote Inbound Scan & Claim state
  const [scanServerId, setScanServerId] = useState('')
  const [includeUsers, setIncludeUsers] = useState(true)
  const [candidates, setCandidates] = useState<ScanCandidate[]>([])
  const [selectedTags, setSelectedTags] = useState<Set<string>>(new Set())

  const { data: packages = [] } = useQuery({
    queryKey: ['admin-packages'],
    queryFn: () => listAdminPackages(true),
    enabled: isAdmin,
  })

  const { data: servers = [] } = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: isAdmin,
  })

  const uploadMutation = useMutation({
    mutationFn: uploadLegacyDB,
    onSuccess: (res) => {
      setPreview(res)
      setMigrationResult(null)
      toast.success(`数据库解析完成：共检测到 ${res.total_rows} 条记录`)
    },
    onError: handleServerError,
  })

  const executeMutation = useMutation({
    mutationFn: () =>
      executeLegacyMigration({
        file_id: preview!.file_id!,
        target_package_id: targetPkgId === 'none' ? undefined : Number(targetPkgId),
      }),
    onSuccess: (res) => {
      setMigrationResult(res)
      toast.success(`无损迁移完成：共导入 ${res.total} 条记录`)
    },
    onError: handleServerError,
  })

  const scanMutation = useMutation({
    mutationFn: () => scanRemoteInbounds(Number(scanServerId), includeUsers),
    onSuccess: (list) => {
      setCandidates(list)
      const pick = new Set<string>()
      for (const c of list) {
        if (!c.already_managed) pick.add(c.tag)
      }
      setSelectedTags(pick)
      toast.success(`扫描完成：发现 ${list.length} 个远程 Xray 入站`)
    },
    onError: handleServerError,
  })

  const claimMutation = useMutation({
    mutationFn: () => {
      const picked = candidates.filter((c) => selectedTags.has(c.tag))
      return claimRemoteInbounds(Number(scanServerId), picked)
    },
    onSuccess: (res) => {
      const claimed = res.claimed ?? []
      const warned = notifyNodeSyncWarnings(res, {
        title: `已认领 ${claimed.length} 个入站，但部分节点同步失败`,
      })
      if (!warned) {
        toast.success(`已成功认领 ${claimed.length} 个入站至控制台`)
      }
      setCandidates((prev) =>
        prev.map((c) =>
          selectedTags.has(c.tag) ? { ...c, already_managed: true, conflict_reason: 'tag_exists' } : c
        )
      )
      setSelectedTags(new Set())
    },
    onError: handleServerError,
  })

  if (profile && !isAdmin) {
    return (
      <main className='mx-auto w-full max-w-5xl px-4 pt-24 pb-12 sm:px-6'>
        <Card>
          <CardHeader>
            <CardTitle>权限不足</CardTitle>
            <CardDescription>仅管理员可执行数据迁移与入站认领。</CardDescription>
          </CardHeader>
        </Card>
      </main>
    )
  }

  return (
    <div className='bg-background min-h-svh'>
      <main className='mx-auto w-full max-w-6xl space-y-6 px-4 pt-24 pb-12 sm:px-6'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-bold tracking-tight'>
            <DatabaseZap className='text-primary size-6' />
            无损迁移与现有入站认领向导
          </h1>
          <p className='text-muted-foreground text-sm'>
            支持上传原版 SQLite 数据库无损导入用户/短链/节点，或扫描远程服务器现有 Xray 配置并一键认领接管。
          </p>
        </div>

        <Tabs defaultValue='db-migrate' className='space-y-4'>
          <TabsList>
            <TabsTrigger value='db-migrate'>SQLite 数据库无损迁移</TabsTrigger>
            <TabsTrigger value='claim-inbounds'>远程现有入站扫描认领</TabsTrigger>
          </TabsList>

          <TabsContent value='db-migrate' className='space-y-4'>
            <Card>
              <CardHeader>
                <CardTitle className='flex items-center gap-2 text-base'>
                  <UploadCloud className='text-primary size-4' />
                  第 1 步：上传原版 SQLite (.db) 数据库文件
                </CardTitle>
                <CardDescription>
                  仅校验 SQLite 3 文件头并执行只读 ATTACH 预览，确认无误后再触发事务性 INSERT OR IGNORE 导入。
                </CardDescription>
              </CardHeader>
              <CardContent className='space-y-3'>
                <Input
                  type='file'
                  accept='.db,.sqlite,.sqlite3'
                  disabled={uploadMutation.isPending}
                  onChange={(e) => {
                    const file = e.target.files?.[0]
                    if (file) uploadMutation.mutate(file)
                  }}
                />
                {uploadMutation.isPending && (
                  <p className='text-muted-foreground text-xs'>正在上传并解析预览...</p>
                )}
              </CardContent>
            </Card>

            {preview && (
              <Card>
                <CardHeader>
                  <CardTitle className='text-base'>第 2 步：预览导入明细并选择目标套餐</CardTitle>
                  <CardDescription>
                    总计 {preview.total_rows} 行 · 保留短链 {preview.short_codes} 条 · 节点 {preview.legacy_nodes} 条
                  </CardDescription>
                </CardHeader>
                <CardContent className='space-y-4'>
                  <div className='grid gap-2 sm:grid-cols-4'>
                    {Object.entries(preview.tables).map(([tbl, count]) => (
                      <div key={tbl} className='flex items-center justify-between rounded-md border px-3 py-2 text-xs'>
                        <span className='font-mono'>{tbl}</span>
                        <Badge variant='secondary'>{count}</Badge>
                      </div>
                    ))}
                  </div>

                  {preview.warnings && preview.warnings.length > 0 && (
                    <div className='rounded-md bg-amber-500/10 p-3 text-xs text-amber-500'>
                      {preview.warnings.map((w, i) => (
                        <div key={i}>• {w}</div>
                      ))}
                    </div>
                  )}

                  <div className='flex flex-wrap items-end gap-3'>
                    <div className='space-y-1'>
                      <Label>导入后默认关联套餐（可选）</Label>
                      <Select value={targetPkgId} onValueChange={setTargetPkgId}>
                        <SelectTrigger className='w-64'>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value='none'>暂不自动绑定套餐</SelectItem>
                          {packages.map((p) => (
                            <SelectItem key={p.id} value={String(p.id)}>
                              {p.name}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                    <Button
                      disabled={!preview.file_id || executeMutation.isPending}
                      onClick={() => executeMutation.mutate()}
                    >
                      <CheckCircle2 className='mr-1.5 size-4' />
                      {executeMutation.isPending ? '迁移执行中...' : '一键执行无损迁移'}
                    </Button>
                  </div>
                </CardContent>
              </Card>
            )}

            {migrationResult && (
              <Card className='border-emerald-500/40'>
                <CardHeader>
                  <CardTitle className='text-base text-emerald-500'>
                    迁移已完成（共导入 {migrationResult.total} 条记录）
                  </CardTitle>
                </CardHeader>
                <CardContent className='grid gap-2 sm:grid-cols-4'>
                  {Object.entries(migrationResult.imported).map(([tbl, count]) => (
                    <div key={tbl} className='flex items-center justify-between rounded border px-3 py-1.5 text-xs'>
                      <span className='font-mono'>{tbl}</span>
                      <Badge>{count}</Badge>
                    </div>
                  ))}
                </CardContent>
              </Card>
            )}
          </TabsContent>

          <TabsContent value='claim-inbounds' className='space-y-4'>
            <Card>
              <CardHeader>
                <CardTitle className='flex items-center gap-2 text-base'>
                  <Radar className='text-primary size-4' />
                  扫描远程服务器现有 Xray 入站
                </CardTitle>
                <CardDescription>
                  通过 Agent 实时读取远端现有 Xray 入站并检测 Tag / 端口冲突，勾选后一键认领纳入控制台。
                </CardDescription>
              </CardHeader>
              <CardContent className='flex flex-wrap items-center gap-3'>
                <Select value={scanServerId} onValueChange={setScanServerId}>
                  <SelectTrigger className='w-64'>
                    <SelectValue placeholder='选择目标服务器' />
                  </SelectTrigger>
                  <SelectContent>
                    {servers.map((s) => (
                      <SelectItem key={s.id} value={String(s.id)}>
                        {s.name} ({s.host})
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <div className='flex items-center gap-2'>
                  <Switch checked={includeUsers} onCheckedChange={setIncludeUsers} id='scan-users' />
                  <Label htmlFor='scan-users' className='text-xs'>同步扫描用户凭据摘要</Label>
                </div>
                <Button
                  disabled={!scanServerId || scanMutation.isPending}
                  onClick={() => scanMutation.mutate()}
                >
                  <Radar className='mr-1.5 size-4' />
                  {scanMutation.isPending ? '扫描中...' : '开始扫描'}
                </Button>
                {selectedTags.size > 0 && (
                  <Button
                    variant='secondary'
                    disabled={claimMutation.isPending}
                    onClick={() => claimMutation.mutate()}
                  >
                    一键认领选中入站 ({selectedTags.size})
                  </Button>
                )}
              </CardContent>
            </Card>

            <Card>
              <CardContent className='p-0'>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className='w-10'>选</TableHead>
                      <TableHead>Tag</TableHead>
                      <TableHead>协议栈</TableHead>
                      <TableHead>监听 / 端口</TableHead>
                      <TableHead>用户数</TableHead>
                      <TableHead>接管状态</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {candidates.length === 0 ? (
                      <TableRow>
                        <TableCell colSpan={6} className='text-muted-foreground py-8 text-center'>
                          请选择服务器并点击“开始扫描”。
                        </TableCell>
                      </TableRow>
                    ) : (
                      candidates.map((c) => (
                        <TableRow key={c.tag}>
                          <TableCell>
                            <Checkbox
                              disabled={c.already_managed}
                              checked={selectedTags.has(c.tag)}
                              onCheckedChange={(checked) => {
                                setSelectedTags((prev) => {
                                  const next = new Set(prev)
                                  if (checked) next.add(c.tag)
                                  else next.delete(c.tag)
                                  return next
                                })
                              }}
                            />
                          </TableCell>
                          <TableCell className='font-mono text-xs'>{c.tag}</TableCell>
                          <TableCell>
                            <Badge variant='outline' className='font-mono text-xs'>
                              {c.protocol}/{c.transport || 'raw'}/{c.security || 'none'}
                            </Badge>
                          </TableCell>
                          <TableCell className='font-mono text-xs'>
                            {c.listen || '0.0.0.0'}:{c.port}
                          </TableCell>
                          <TableCell className='text-xs'>{c.users?.length ?? 0}</TableCell>
                          <TableCell>
                            {c.already_managed ? (
                              <Badge variant='secondary'>已纳管</Badge>
                            ) : c.conflict_reason ? (
                              <Badge variant='destructive'>{c.conflict_reason}</Badge>
                            ) : (
                              <Badge variant='default'>可认领</Badge>
                            )}
                          </TableCell>
                        </TableRow>
                      ))
                    )}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          </TabsContent>
        </Tabs>
      </main>
    </div>
  )
}
