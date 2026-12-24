import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Save, Users } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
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
import { Switch } from '@/components/ui/switch'
import {
  USER_DEFAULT_MENUS,
  updateExtendedSystemSettings,
  type ExtendedSystemSettings,
  type UserDefaultSettings,
} from './phase3-settings-api'

interface UsersTabProps {
  extended: ExtendedSystemSettings
}

export function UsersTab({ extended }: UsersTabProps) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<UserDefaultSettings>(extended.user_defaults)
  const [dirty, setDirty] = useState(false)

  useEffect(() => {
    if (!dirty) {
      setForm(extended.user_defaults)
    }
  }, [extended.user_defaults, dirty])

  const saveMutation = useMutation({
    mutationFn: () =>
      updateExtendedSystemSettings({
        ...extended,
        user_defaults: form,
      }),
    onSuccess: (saved) => {
      setDirty(false)
      setForm(saved.user_defaults)
      queryClient.setQueryData(['system-settings-extended'], saved)
      toast.success('普通用户默认权限与配额已保存')
    },
    onError: handleServerError,
  })

  const toggleMenu = (key: string, checked: boolean) => {
    setForm((prev) => {
      const set = new Set(prev.visible_menus)
      if (checked) set.add(key)
      else set.delete(key)
      return {
        ...prev,
        visible_menus: USER_DEFAULT_MENUS.map((m) => m.key).filter((k) =>
          set.has(k)
        ),
      }
    })
    setDirty(true)
  }

  return (
    <div className='space-y-6'>
      <Card>
        <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-3 pb-4'>
          <div>
            <CardTitle className='flex items-center gap-2'>
              <Users className='text-primary size-5' />
              普通用户默认可见菜单
            </CardTitle>
            <CardDescription className='mt-1'>
              控制普通用户登录后默认展示的侧边栏 / 顶栏功能入口，不暴露管理员专属菜单（同步下发至{' '}
              <code className='font-mono text-xs'>/api/user/menu-policy</code>）。
            </CardDescription>
          </div>
          <div className='flex items-center gap-2'>
            {dirty && <Badge variant='secondary'>未保存变更</Badge>}
            <Button
              type='button'
              variant='outline'
              size='sm'
              onClick={() => {
                setForm((prev) => ({
                  ...prev,
                  visible_menus: USER_DEFAULT_MENUS.map((m) => m.key),
                }))
                setDirty(true)
              }}
            >
              全选
            </Button>
            <Button
              type='button'
              variant='outline'
              size='sm'
              onClick={() => {
                setForm((prev) => ({ ...prev, visible_menus: [] }))
                setDirty(true)
              }}
            >
              清空
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          <div className='grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3'>
            {USER_DEFAULT_MENUS.map((m) => {
              const checked = form.visible_menus.includes(m.key)
              return (
                <label
                  key={m.key}
                  className='hover:bg-muted/40 flex cursor-pointer items-start gap-3 rounded-lg border p-3 transition-colors'
                >
                  <Checkbox
                    checked={checked}
                    onCheckedChange={(v) => toggleMenu(m.key, v === true)}
                  />
                  <div className='min-w-0'>
                    <div className='text-sm font-medium'>{m.label}</div>
                    <div className='text-muted-foreground text-xs'>
                      {m.desc} · <span className='font-mono'>{m.key}</span>
                    </div>
                  </div>
                </label>
              )
            })}
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader className='pb-4'>
          <CardTitle>普通用户默认配额与订阅策略</CardTitle>
          <CardDescription>
            未单独配置配额的普通用户将继承以下全局默认限制；0 表示不允许自助创建。
          </CardDescription>
        </CardHeader>
        <CardContent className='space-y-5'>
          <div className='grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4'>
            <div className='space-y-1.5'>
              <Label htmlFor='quota-templates'>最大模板数</Label>
              <Input
                id='quota-templates'
                type='number'
                min={0}
                value={form.max_templates}
                onChange={(e) => {
                  setForm((p) => ({
                    ...p,
                    max_templates: Math.max(0, Number(e.target.value) || 0),
                  }))
                  setDirty(true)
                }}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='quota-overrides'>最大覆写数</Label>
              <Input
                id='quota-overrides'
                type='number'
                min={0}
                value={form.max_custom_rules}
                onChange={(e) => {
                  setForm((p) => ({
                    ...p,
                    max_custom_rules: Math.max(0, Number(e.target.value) || 0),
                  }))
                  setDirty(true)
                }}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='quota-external-subs'>最大外部订阅数</Label>
              <Input
                id='quota-external-subs'
                type='number'
                min={0}
                value={form.max_subscriptions}
                onChange={(e) => {
                  setForm((p) => ({
                    ...p,
                    max_subscriptions: Math.max(0, Number(e.target.value) || 0),
                  }))
                  setDirty(true)
                }}
              />
            </div>
            <div className='space-y-1.5'>
              <Label htmlFor='quota-routed-exits'>最大路由出站数</Label>
              <Input
                id='quota-routed-exits'
                type='number'
                min={0}
                value={form.max_routed_exits}
                onChange={(e) => {
                  setForm((p) => ({
                    ...p,
                    max_routed_exits: Math.max(0, Number(e.target.value) || 0),
                  }))
                  setDirty(true)
                }}
              />
            </div>
          </div>

          <div className='flex items-center justify-between rounded-lg border p-4'>
            <div className='space-y-0.5'>
              <Label
                htmlFor='allow-custom-package-sub'
                className='cursor-pointer'
              >
                允许用户自定义套餐订阅
              </Label>
              <p className='text-muted-foreground text-xs'>
                开启后，普通用户可在个人套餐范围内自主选择默认客户端模板及合并/拆分订阅视图。
              </p>
            </div>
            <Switch
              id='allow-custom-package-sub'
              checked={form.allow_custom_package_sub}
              onCheckedChange={(checked) => {
                setForm((p) => ({ ...p, allow_custom_package_sub: checked }))
                setDirty(true)
              }}
            />
          </div>

          <div className='flex justify-end'>
            <Button
              disabled={saveMutation.isPending}
              onClick={() => saveMutation.mutate()}
            >
              <Save className='mr-1.5 size-4' />
              {saveMutation.isPending ? '保存中…' : '保存用户默认设置'}
            </Button>
          </div>
        </CardContent>
      </Card>
    </div>
  )
}
