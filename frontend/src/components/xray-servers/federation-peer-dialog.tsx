import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ExternalLink, Link2, ShieldCheck } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { createFedPeer } from '@/features/federation/api'
import { Button } from '@/components/ui/button'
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

interface FederationPeerDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  onConnected?: () => void
}

export function FederationPeerDialog({
  open,
  onOpenChange,
  onConnected,
}: FederationPeerDialogProps) {
  const qc = useQueryClient()
  const [name, setName] = useState('')
  const [ownerURL, setOwnerURL] = useState('')
  const [token, setToken] = useState('')
  const [prefix, setPrefix] = useState('fed-')
  const [syncEnabled, setSyncEnabled] = useState(true)

  const connectMut = useMutation({
    mutationFn: () =>
      createFedPeer({
        name: name.trim(),
        owner_url: ownerURL.trim(),
        token: token.trim(),
        fixed_inbound_prefix: prefix.trim(),
        sync_enabled: syncEnabled,
      }),
    onSuccess: (peer) => {
      toast.success(
        peer.status === 'connected'
          ? `ECDH 握手成功，已接入远端主控「${peer.name}」`
          : `已保存远端主控「${peer.name}」（状态：${peer.status}）`
      )
      setName('')
      setOwnerURL('')
      setToken('')
      setPrefix('fed-')
      setSyncEnabled(true)
      void qc.invalidateQueries({ queryKey: ['fed-peers'] })
      void qc.invalidateQueries({ queryKey: ['servers'] })
      onOpenChange(false)
      onConnected?.()
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-lg'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <ShieldCheck className='text-primary size-5' />
            接入跨主控分享服务器
          </DialogTitle>
          <DialogDescription>
            通过 X25519 ECDH 分享令牌安全接入其他 Subseek 主控授权的服务器或共享套餐（禁止二次分享）。
          </DialogDescription>
        </DialogHeader>

        <div className='space-y-3 py-1'>
          <div className='space-y-1.5'>
            <Label htmlFor='fed-peer-name'>备注名称 *</Label>
            <Input
              id='fed-peer-name'
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder='例如：东京共享源站'
            />
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='fed-peer-url'>拥有方主控 URL *</Label>
            <Input
              id='fed-peer-url'
              value={ownerURL}
              onChange={(e) => setOwnerURL(e.target.value)}
              placeholder='https://owner.example.com'
              className='font-mono text-xs'
            />
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='fed-peer-token'>分享令牌 (sfed_...) *</Label>
            <Input
              id='fed-peer-token'
              value={token}
              onChange={(e) => setToken(e.target.value)}
              placeholder='粘贴对方签发的一次性分享令牌'
              className='font-mono text-xs'
            />
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='fed-peer-prefix'>授权入站前缀 *</Label>
            <Input
              id='fed-peer-prefix'
              value={prefix}
              onChange={(e) => setPrefix(e.target.value)}
              placeholder='fed-'
              className='font-mono text-xs'
            />
          </div>
          <div className='flex items-center justify-between rounded-md border px-3 py-2'>
            <div>
              <Label htmlFor='fed-peer-sync' className='text-sm'>
                启用后台周期状态同步
              </Label>
              <p className='text-muted-foreground text-xs'>自动同步配额、在线状态与远端入站列表</p>
            </div>
            <Switch id='fed-peer-sync' checked={syncEnabled} onCheckedChange={setSyncEnabled} />
          </div>
        </div>

        <DialogFooter className='flex-col gap-2 sm:flex-row sm:items-center sm:justify-between'>
          <Button variant='ghost' size='sm' asChild>
            <Link to='/packages' search={{ tab: 'shared' }} onClick={() => onOpenChange(false)}>
              <ExternalLink className='mr-1.5 size-3.5' />
              前往共享套餐详情管理
            </Link>
          </Button>
          <div className='flex gap-2'>
            <Button variant='outline' onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button
              disabled={!name.trim() || !ownerURL.trim() || !token.trim() || !prefix.trim() || connectMut.isPending}
              onClick={() => connectMut.mutate()}
            >
              <Link2 className='mr-1.5 size-4' />
              {connectMut.isPending ? '握手中...' : 'ECDH 握手接入'}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
