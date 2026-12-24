import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Copy,
  Plus,
  RefreshCw,
  ShieldCheck,
  Smartphone,
  Trash2,
} from 'lucide-react'
import { QRCodeSVG } from 'qrcode.react'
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
import {
  addUserIPWhitelist,
  deleteUserIPWhitelist,
  getUserIPWhitelist,
  rotateUserIPWhitelistToken,
} from './phase3-profile-api'

interface IPWhitelistCardProps {
  enabled: boolean
}

export function IPWhitelistCard({ enabled }: IPWhitelistCardProps) {
  const queryClient = useQueryClient()
  const [ipInput, setIpInput] = useState('')
  const [noteInput, setNoteInput] = useState('')
  const [issuedAddURL, setIssuedAddURL] = useState('')
  const [showQR, setShowQR] = useState(true)

  const query = useQuery({
    queryKey: ['user-ip-whitelist'],
    queryFn: getUserIPWhitelist,
    enabled,
  })

  const addMutation = useMutation({
    mutationFn: (payload: { ip?: string; note?: string }) =>
      addUserIPWhitelist(payload),
    onSuccess: (res) => {
      setIpInput('')
      setNoteInput('')
      toast.success(`IP ${res.ip} 已加入白名单`)
      void queryClient.invalidateQueries({ queryKey: ['user-ip-whitelist'] })
    },
    onError: handleServerError,
  })

  const rotateTokenMutation = useMutation({
    mutationFn: rotateUserIPWhitelistToken,
    onSuccess: (res) => {
      setIssuedAddURL(res.add_url)
      toast.success('已生成专属免登录直连加白链接（请立即保存或扫码）')
      void queryClient.invalidateQueries({ queryKey: ['user-ip-whitelist'] })
    },
    onError: handleServerError,
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => deleteUserIPWhitelist(id),
    onSuccess: () => {
      toast.success('已移除白名单 IP')
      void queryClient.invalidateQueries({ queryKey: ['user-ip-whitelist'] })
    },
    onError: handleServerError,
  })

  const data = query.data
  const entries = data?.entries ?? []

  return (
    <Card>
      <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3'>
        <div>
          <CardTitle className='flex items-center gap-2'>
            <ShieldCheck className='text-primary size-5' />
            客户端 IP 白名单
          </CardTitle>
          <CardDescription className='mt-1'>
            动态家宽或手机蜂窝网络用户可通过免登录直连链接或扫码，一键将当前公网
            IP 加白（默认有效时长 {data?.ttl_hours ?? 72} 小时）。
          </CardDescription>
        </div>
        <Badge variant={data?.enabled ? 'default' : 'secondary'}>
          {data?.enabled ? '已启用' : '管理员未全局开启'}
        </Badge>
      </CardHeader>
      <CardContent className='space-y-5'>
        {/* 一键将当前连接 IP 加入白名单 */}
        <div className='bg-muted/30 flex flex-wrap items-center justify-between gap-3 rounded-lg border p-3.5'>
          <div>
            <div className='text-muted-foreground text-xs'>当前访问连接</div>
            <div className='text-sm font-medium'>
              留空 IP 提交时，后端将自动识别并加白当前客户端公网 IP
            </div>
          </div>
          <Button
            type='button'
            size='sm'
            disabled={addMutation.isPending}
            onClick={() => addMutation.mutate({ note: '当前连接设备' })}
          >
            <Plus className='mr-1.5 size-3.5' />
            一键加白当前 IP
          </Button>
        </div>

        {/* 专属免登录直连加白链接 + 本地 SVG 二维码 */}
        <div className='space-y-3 rounded-lg border p-4'>
          <div className='flex flex-wrap items-center justify-between gap-2'>
            <div className='flex items-center gap-2'>
              <Smartphone className='text-primary size-4' />
              <Label>专属免登录直连加白链接</Label>
              {data?.has_add_token && !issuedAddURL && (
                <Badge variant='outline' className='font-mono text-[10px]'>
                  已签发前缀: {data.token_prefix}…
                </Badge>
              )}
            </div>
            <div className='flex gap-2'>
              {issuedAddURL && (
                <Button
                  type='button'
                  size='sm'
                  variant='ghost'
                  className='h-7 px-2 text-xs'
                  onClick={() => setShowQR((v) => !v)}
                >
                  {showQR ? '隐藏二维码' : '显示二维码'}
                </Button>
              )}
              <Button
                type='button'
                size='sm'
                variant='outline'
                className='h-7 px-2 text-xs'
                disabled={rotateTokenMutation.isPending}
                onClick={() => rotateTokenMutation.mutate()}
              >
                <RefreshCw className='mr-1 size-3' />
                {data?.has_add_token ? '重新生成链接' : '生成加白链接'}
              </Button>
            </div>
          </div>

          {issuedAddURL ? (
            <div className='flex flex-col gap-4 sm:flex-row sm:items-center'>
              <div className='flex-1 space-y-2'>
                <div className='rounded-md border border-amber-500/40 bg-amber-500/10 p-2.5 font-mono text-xs break-all select-all'>
                  {issuedAddURL}
                </div>
                <div className='flex flex-wrap gap-2'>
                  <Button
                    type='button'
                    size='sm'
                    variant='secondary'
                    onClick={() =>
                      void copyToClipboard(issuedAddURL, '免登录直连加白链接')
                    }
                  >
                    <Copy className='mr-1.5 size-3.5' />
                    复制加白链接
                  </Button>
                </div>
                <p className='text-muted-foreground text-xs'>
                  服务端仅存储链接 Token 的 SHA-256
                  哈希（刷新页面后不再回显完整链接）；手机关闭 Wi-Fi
                  切换蜂窝网络后扫右侧二维码即可自动加白。
                </p>
              </div>
              {showQR && (
                <div className='flex shrink-0 flex-col items-center rounded-lg border bg-white p-2.5'>
                  <QRCodeSVG value={issuedAddURL} size={112} />
                  <span className='mt-1 text-[10px] text-zinc-600'>
                    扫码直连加白
                  </span>
                </div>
              )}
            </div>
          ) : (
            <p className='text-muted-foreground text-xs'>
              {data?.has_add_token
                ? '您已生成过专属加白链接（服务端仅保存 SHA-256 哈希）。如需获取新链接或展示二维码，请点击右上角「重新生成链接」。'
                : '尚未生成专属免登录直连加白链接，点击右上角「生成加白链接」即可获取并生成本地二维码。'}
            </p>
          )}
        </div>

        {/* 手动添加 IP */}
        <div className='grid grid-cols-1 gap-2 sm:grid-cols-[1fr_1fr_auto]'>
          <Input
            placeholder='指定 IP，如 1.2.3.4（留空=当前 IP）'
            value={ipInput}
            onChange={(e) => setIpInput(e.target.value)}
            className='font-mono text-xs'
          />
          <Input
            placeholder='备注（如：家里宽带 / 公司出口）'
            value={noteInput}
            onChange={(e) => setNoteInput(e.target.value)}
            className='text-xs'
          />
          <Button
            type='button'
            disabled={addMutation.isPending}
            onClick={() =>
              addMutation.mutate({
                ip: ipInput.trim() || undefined,
                note: noteInput.trim(),
              })
            }
          >
            <Plus className='mr-1 size-4' />
            添加
          </Button>
        </div>

        {/* 已加白列表 */}
        <div className='overflow-x-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>IP 地址</TableHead>
                <TableHead>备注</TableHead>
                <TableHead>过期时间</TableHead>
                <TableHead className='text-right'>操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {entries.length === 0 ? (
                <TableRow>
                  <TableCell
                    colSpan={4}
                    className='text-muted-foreground py-6 text-center text-xs'
                  >
                    暂无已加白 IP 记录
                  </TableCell>
                </TableRow>
              ) : (
                entries.map((item) => (
                  <TableRow key={item.id}>
                    <TableCell className='font-mono text-xs'>
                      {item.ip}
                    </TableCell>
                    <TableCell className='text-xs'>
                      {item.note || '—'}
                    </TableCell>
                    <TableCell className='text-muted-foreground text-xs whitespace-nowrap'>
                      {item.expires_at
                        ? formatDateTime(item.expires_at)
                        : '长期'}
                    </TableCell>
                    <TableCell className='text-right'>
                      <Button
                        type='button'
                        size='sm'
                        variant='ghost'
                        className='text-destructive h-7 px-2 text-xs'
                        disabled={deleteMutation.isPending}
                        onClick={() => deleteMutation.mutate(item.id)}
                      >
                        <Trash2 className='mr-1 size-3.5' />
                        移除
                      </Button>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>
      </CardContent>
    </Card>
  )
}
