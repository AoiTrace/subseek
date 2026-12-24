import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { FileCode2, Save } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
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
  getUserDefaultTemplates,
  updateUserDefaultTemplates,
  type DefaultTemplatesConfig,
} from './phase3-profile-api'

interface DefaultTemplatesCardProps {
  enabled: boolean
}

const TEMPLATE_FIELDS: Array<{
  key: keyof DefaultTemplatesConfig
  label: string
  placeholder: string
}> = [
  {
    key: 'default_template_filename',
    label: 'Clash 默认模板 (.yaml / .yml)',
    placeholder: '留空使用系统默认，如 clash.yaml',
  },
  {
    key: 'default_singbox_template_filename',
    label: 'sing-box 默认模板 (.json)',
    placeholder: '留空使用系统默认，如 singbox.json',
  },
  {
    key: 'default_surge_template_filename',
    label: 'Surge 默认模板 (.conf)',
    placeholder: '留空使用系统默认，如 surge.conf',
  },
  {
    key: 'default_loon_template_filename',
    label: 'Loon 默认模板 (.lcf)',
    placeholder: '留空使用系统默认，如 loon.lcf',
  },
  {
    key: 'default_qx_template_filename',
    label: 'Quantumult X 默认模板 (.qx)',
    placeholder: '留空使用系统默认，如 qx.qx',
  },
]

export function DefaultTemplatesCard({ enabled }: DefaultTemplatesCardProps) {
  const queryClient = useQueryClient()
  const [form, setForm] = useState<DefaultTemplatesConfig>({
    default_template_filename: '',
    default_surge_template_filename: '',
    default_loon_template_filename: '',
    default_qx_template_filename: '',
    default_singbox_template_filename: '',
  })

  const query = useQuery({
    queryKey: ['user-default-template'],
    queryFn: getUserDefaultTemplates,
    enabled,
  })

  useEffect(() => {
    if (query.data) setForm(query.data)
  }, [query.data])

  const saveMutation = useMutation({
    mutationFn: () => updateUserDefaultTemplates(form),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['user-default-template'] })
      toast.success('个人默认多客户端模板已保存')
    },
    onError: handleServerError,
  })

  return (
    <Card>
      <CardHeader>
        <CardTitle className='flex items-center gap-2'>
          <FileCode2 className='text-primary size-5' />
          个人默认多客户端模板
        </CardTitle>
        <CardDescription>
          指定各客户端拉取订阅时优先采用的 rule_templates 模板文件名（留空则回退系统默认）。
        </CardDescription>
      </CardHeader>
      <CardContent className='space-y-3'>
        {TEMPLATE_FIELDS.map((f) => (
          <div key={f.key} className='space-y-1'>
            <Label htmlFor={f.key} className='text-xs'>
              {f.label}
            </Label>
            <Input
              id={f.key}
              value={form[f.key]}
              onChange={(e) =>
                setForm((p) => ({ ...p, [f.key]: e.target.value }))
              }
              placeholder={f.placeholder}
              className='font-mono text-xs'
            />
          </div>
        ))}
        <Button
          type='button'
          className='w-full'
          disabled={saveMutation.isPending || query.isLoading}
          onClick={() => saveMutation.mutate()}
        >
          <Save className='mr-1.5 size-4' />
          {saveMutation.isPending ? '保存中…' : '保存默认模板'}
        </Button>
      </CardContent>
    </Card>
  )
}
