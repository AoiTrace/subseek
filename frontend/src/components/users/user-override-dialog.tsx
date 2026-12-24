import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Gauge } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { listAdminUserPackages, updateUserPackage } from '@/lib/subseek-api'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

interface UserOverrideDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  username: string | null
}

export function UserOverrideDialog({
  open,
  onOpenChange,
  username,
}: UserOverrideDialogProps) {
  const qc = useQueryClient()
  const [selectedId, setSelectedId] = useState('')
  const [speedOverride, setSpeedOverride] = useState('-1')
  const [deviceOverride, setDeviceOverride] = useState('-1')
  const [onlineIpOverride, setOnlineIpOverride] = useState('-1')

  const { data: userPackages = [] } = useQuery({
    queryKey: ['admin-user-packages', username],
    queryFn: () => listAdminUserPackages(username!),
    enabled: open && Boolean(username),
  })

  useEffect(() => {
    if (!open) return
    const target =
      userPackages.find((p) => String(p.id) === selectedId) ?? userPackages[0]
    if (target) {
      setSelectedId(String(target.id))
      setSpeedOverride(String(target.speed_override_mbps ?? -1))
      setDeviceOverride(String(target.device_override ?? -1))
      setOnlineIpOverride(String(target.online_ip_override ?? -1))
    } else {
      setSelectedId('')
      setSpeedOverride('-1')
      setDeviceOverride('-1')
      setOnlineIpOverride('-1')
    }
  }, [open, userPackages, selectedId])

  const saveMut = useMutation({
    mutationFn: () =>
      updateUserPackage(Number(selectedId), {
        speed_override_mbps: Number(speedOverride),
        device_override: Number(deviceOverride),
        online_ip_override: Number(onlineIpOverride),
      }),
    onSuccess: () => {
      toast.success('单用户限速与设备/IP 覆写已保存并下发')
      void qc.invalidateQueries({ queryKey: ['admin-user-packages'] })
      void qc.invalidateQueries({ queryKey: ['admin-users-overview'] })
      onOpenChange(false)
    },
    onError: handleServerError,
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-md'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Gauge className='text-primary size-5' />
            单用户 & 限速覆写 — {username}
          </DialogTitle>
          <DialogDescription>
            填写 -1 表示继承套餐默认策略，0 表示不限制，正数表示强制覆写上限。
          </DialogDescription>
        </DialogHeader>

        {userPackages.length === 0 ? (
          <div className='text-muted-foreground py-6 text-center text-sm'>
            该用户暂无已绑定套餐实例，请先通过「管理套餐 / 续期」绑定套餐。
          </div>
        ) : (
          <div className='space-y-3'>
            <div className='space-y-1.5'>
              <Label>选择套餐实例</Label>
              <Select
                value={selectedId}
                onValueChange={(id) => {
                  setSelectedId(id)
                  const found = userPackages.find((p) => String(p.id) === id)
                  if (found) {
                    setSpeedOverride(String(found.speed_override_mbps ?? -1))
                    setDeviceOverride(String(found.device_override ?? -1))
                    setOnlineIpOverride(String(found.online_ip_override ?? -1))
                  }
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {userPackages.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.package_name || `#${p.package_id}`} ({p.label})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='ov-speed'>限速覆写 speed_override_mbps (-1继承 / 0不限)</Label>
              <Input
                id='ov-speed'
                type='number'
                min={-1}
                value={speedOverride}
                onChange={(e) => setSpeedOverride(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='ov-device'>设备数覆写 device_override (-1继承 / 0不限)</Label>
              <Input
                id='ov-device'
                type='number'
                min={-1}
                value={deviceOverride}
                onChange={(e) => setDeviceOverride(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='ov-ip'>在线 IP 覆写 online_ip_override (-1继承 / 0不限)</Label>
              <Input
                id='ov-ip'
                type='number'
                min={-1}
                value={onlineIpOverride}
                onChange={(e) => setOnlineIpOverride(e.target.value)}
              />
            </div>
          </div>
        )}

        <DialogFooter>
          <Button variant='outline' onClick={() => onOpenChange(false)}>
            取消
          </Button>
          {userPackages.length > 0 && (
            <Button
              disabled={!selectedId || saveMut.isPending}
              onClick={() => saveMut.mutate()}
            >
              {saveMut.isPending ? '保存中...' : '保存覆写'}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
