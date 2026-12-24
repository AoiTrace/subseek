import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Palette, Plus, RefreshCw, Sparkles, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { handleServerError } from '@/lib/handle-server-error'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import {
  Dialog,
  DialogContent,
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
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import {
  createCSSProfile,
  deleteCSSProfile,
  getBranding,
  listCSSProfiles,
  syncCSSProfile,
  updateBranding,
  updateCSSProfile,
  type BrandConfig,
  type CSSProfile,
  type PanelTheme,
} from './api'

const THEME_OPTIONS: { id: PanelTheme; label: string; desc: string; swatch: string }[] = [
  { id: 'glass', label: '液态玻璃', desc: '半透明折射高光 + 极光背景', swatch: 'from-sky-400/50 via-slate-900 to-amber-300/40' },
  { id: 'blackgold', label: '高级黑金', desc: '深曜石底 + 拉丝香槟金细线', swatch: 'from-amber-400/60 via-zinc-950 to-yellow-700/40' },
  { id: 'flat', label: '扁平极简', desc: '低阴影清爽商务信息密度', swatch: 'from-slate-200 via-white to-slate-300' },
  { id: 'anime', label: '二次元星穹', desc: '粉紫渐变毛玻璃与星光背景', swatch: 'from-violet-400/60 via-fuchsia-200 to-cyan-200' },
]

function applyLiveThemePreview(theme: PanelTheme, opacity: number, blur: number, sat: number) {
  const root = document.documentElement
  root.classList.remove('theme-glass', 'theme-blackgold', 'theme-flat', 'theme-anime')
  root.classList.add(`theme-${theme}`)
  root.style.setProperty('--subseek-wallpaper-opacity', `${opacity}%`)
  root.style.setProperty('--subseek-glass-blur', `${blur}px`)
  root.style.setProperty('--subseek-glass-saturate', `${sat}%`)
  root.style.setProperty('--g-dim', ((100 - opacity) / 100).toFixed(2))
}

export function BrandingCenter() {
  const qc = useQueryClient()
  const { data: cfg } = useQuery({ queryKey: ['branding-config'], queryFn: getBranding })
  const { data: profiles = [] } = useQuery({ queryKey: ['branding-css'], queryFn: listCSSProfiles })

  const [draft, setDraft] = useState<BrandConfig>({
    site_title: 'Subseek',
    site_subtitle: '',
    site_description: '',
    logo_url: '',
    favicon_url: '',
    footer_text: 'Powered by Subseek',
    default_theme: 'glass',
    wallpaper_opacity: 80,
    glass_blur_px: 22,
    glass_saturate_pct: 150,
    custom_css_enabled: true,
    auto_sync_enabled: false,
    auto_sync_interval_min: 60,
  })

  const [dialogOpen, setDialogOpen] = useState(false)
  const [editingId, setEditingId] = useState<number | null>(null)
  const [pName, setPName] = useState('')
  const [pType, setPType] = useState<'inline' | 'remote_url'>('inline')
  const [pInline, setPInline] = useState('')
  const [pURL, setPURL] = useState('')
  const [pSort, setPSort] = useState('10')
  const [pEnabled, setPEnabled] = useState(true)

  useEffect(() => {
    if (cfg) {
      setDraft(cfg)
    }
  }, [cfg])

  const saveBrandMut = useMutation({
    mutationFn: () => updateBranding(draft),
    onSuccess: (saved) => {
      applyLiveThemePreview(saved.default_theme, saved.wallpaper_opacity, saved.glass_blur_px, saved.glass_saturate_pct)
      toast.success('品牌与主题设置已保存')
      void qc.invalidateQueries({ queryKey: ['branding-config'] })
    },
    onError: handleServerError,
  })

  const saveProfileMut = useMutation({
    mutationFn: () => {
      const payload = {
        name: pName.trim(),
        source_type: pType,
        inline_css: pInline,
        remote_url: pURL.trim(),
        enabled: pEnabled,
        sort_order: Number(pSort) || 0,
      }
      return editingId ? updateCSSProfile(editingId, payload) : createCSSProfile(payload)
    },
    onSuccess: () => {
      setDialogOpen(false)
      setEditingId(null)
      toast.success('自定义 CSS 方案已保存并完成安全净化')
      void qc.invalidateQueries({ queryKey: ['branding-css'] })
    },
    onError: handleServerError,
  })

  const syncMut = useMutation({
    mutationFn: syncCSSProfile,
    onSuccess: () => {
      toast.success('远程 CSS 已完成 SSRF 校验并净化缓存')
      void qc.invalidateQueries({ queryKey: ['branding-css'] })
    },
    onError: handleServerError,
  })

  const delMut = useMutation({
    mutationFn: deleteCSSProfile,
    onSuccess: () => {
      toast.success('已删除 CSS 方案')
      void qc.invalidateQueries({ queryKey: ['branding-css'] })
    },
    onError: handleServerError,
  })

  const openEdit = (p: CSSProfile) => {
    setEditingId(p.id)
    setPName(p.name)
    setPType(p.source_type)
    setPInline(p.inline_css)
    setPURL(p.remote_url)
    setPSort(String(p.sort_order))
    setPEnabled(p.enabled)
    setDialogOpen(true)
  }

  return (
    <div className='container mx-auto space-y-6 px-4 py-6'>
      <div className='flex flex-wrap items-center justify-between gap-4'>
        <div>
          <h1 className='flex items-center gap-2 text-2xl font-semibold tracking-tight'>
            <Palette className='text-primary size-6' />
            自定义品牌、主题与 CSS 中心
          </h1>
          <p className='text-muted-foreground mt-1 text-sm'>
            支持液态玻璃 / 高级黑金 / 扁平 / 二次元四套主题实时切换，壁纸透明度与毛玻璃调节，以及多配置远程 URL 安全 CSS 同步。
          </p>
        </div>
        <Button onClick={() => saveBrandMut.mutate()} disabled={saveBrandMut.isPending}>
          <Sparkles className='mr-2 size-4' />
          保存并应用
        </Button>
      </div>

      <Tabs defaultValue='brand' className='space-y-4'>
        <TabsList>
          <TabsTrigger value='brand'>品牌信息与主题预览</TabsTrigger>
          <TabsTrigger value='css'>多配置自定义 CSS</TabsTrigger>
        </TabsList>

        <TabsContent value='brand' className='grid gap-4 lg:grid-cols-3'>
          <Card className='lg:col-span-2'>
            <CardHeader>
              <CardTitle>站点品牌元数据</CardTitle>
              <CardDescription>首屏服务端渲染自动做 HTML 转义，防止 XSS 注入。</CardDescription>
            </CardHeader>
            <CardContent className='grid gap-4 md:grid-cols-2'>
              <div className='space-y-1'><Label>站点标题</Label><Input value={draft.site_title} onChange={(e) => setDraft((d) => ({ ...d, site_title: e.target.value }))} /></div>
              <div className='space-y-1'><Label>站点副标题</Label><Input value={draft.site_subtitle} onChange={(e) => setDraft((d) => ({ ...d, site_subtitle: e.target.value }))} /></div>
              <div className='space-y-1 md:col-span-2'><Label>站点描述</Label><Input value={draft.site_description} onChange={(e) => setDraft((d) => ({ ...d, site_description: e.target.value }))} /></div>
              <div className='space-y-1'><Label>Logo URL</Label><Input value={draft.logo_url} onChange={(e) => setDraft((d) => ({ ...d, logo_url: e.target.value }))} placeholder='https://...' /></div>
              <div className='space-y-1'><Label>Favicon URL</Label><Input value={draft.favicon_url} onChange={(e) => setDraft((d) => ({ ...d, favicon_url: e.target.value }))} placeholder='/images/favicon.svg' /></div>
              <div className='space-y-1 md:col-span-2'><Label>页脚文案</Label><Input value={draft.footer_text} onChange={(e) => setDraft((d) => ({ ...d, footer_text: e.target.value }))} /></div>
            </CardContent>
          </Card>

          <Card className='blackgold-preview-surface'>
            <CardHeader>
              <CardTitle>高级黑金质感预览</CardTitle>
              <CardDescription className='text-amber-100/70'>深曜石黑底 · 拉丝香槟金描边</CardDescription>
            </CardHeader>
            <CardContent className='space-y-4'>
              <div className='space-y-2'>
                <div className='flex justify-between text-xs'><span>壁纸透明度</span><span>{draft.wallpaper_opacity}%</span></div>
                <input
                  type='range'
                  min={0}
                  max={100}
                  value={draft.wallpaper_opacity}
                  onChange={(e) => {
                    const v = Number(e.target.value)
                    setDraft((d) => ({ ...d, wallpaper_opacity: v }))
                    applyLiveThemePreview(draft.default_theme, v, draft.glass_blur_px, draft.glass_saturate_pct)
                  }}
                  className='w-full accent-amber-400'
                />
              </div>
              <div className='space-y-2'>
                <div className='flex justify-between text-xs'><span>毛玻璃模糊半径</span><span>{draft.glass_blur_px}px</span></div>
                <input
                  type='range'
                  min={0}
                  max={40}
                  value={draft.glass_blur_px}
                  onChange={(e) => {
                    const v = Number(e.target.value)
                    setDraft((d) => ({ ...d, glass_blur_px: v }))
                    applyLiveThemePreview(draft.default_theme, draft.wallpaper_opacity, v, draft.glass_saturate_pct)
                  }}
                  className='w-full accent-amber-400'
                />
              </div>
              <div className='space-y-2'>
                <div className='flex justify-between text-xs'><span>玻璃饱和度</span><span>{draft.glass_saturate_pct}%</span></div>
                <input
                  type='range'
                  min={100}
                  max={250}
                  value={draft.glass_saturate_pct}
                  onChange={(e) => {
                    const v = Number(e.target.value)
                    setDraft((d) => ({ ...d, glass_saturate_pct: v }))
                    applyLiveThemePreview(draft.default_theme, draft.wallpaper_opacity, draft.glass_blur_px, v)
                  }}
                  className='w-full accent-amber-400'
                />
              </div>
            </CardContent>
          </Card>

          <Card className='lg:col-span-3'>
            <CardHeader>
              <CardTitle>默认主题选择（点击实时预览）</CardTitle>
            </CardHeader>
            <CardContent className='grid gap-3 sm:grid-cols-2 lg:grid-cols-4'>
              {THEME_OPTIONS.map((t) => {
                const active = draft.default_theme === t.id
                return (
                  <button
                    key={t.id}
                    type='button'
                    onClick={() => {
                      setDraft((d) => ({ ...d, default_theme: t.id }))
                      applyLiveThemePreview(t.id, draft.wallpaper_opacity, draft.glass_blur_px, draft.glass_saturate_pct)
                    }}
                    className={`rounded-md border p-3 text-left transition ${active ? 'border-primary ring-primary/40 ring-2' : 'hover:border-primary/50'}`}
                  >
                    <div className={`mb-2 h-14 w-full rounded-sm bg-gradient-to-br ${t.swatch}`} />
                    <div className='flex items-center justify-between'>
                      <span className='font-medium'>{t.label}</span>
                      {active && <Badge>当前</Badge>}
                    </div>
                    <p className='text-muted-foreground mt-1 text-xs'>{t.desc}</p>
                  </button>
                )
              })}
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value='css'>
          <Card>
            <CardHeader className='flex flex-row flex-wrap items-center justify-between gap-3'>
              <div>
                <CardTitle>自定义 CSS 方案（合并输出至 /api/public/custom.css）</CardTitle>
                <CardDescription>远程 URL 强制执行 SSRF 私网拦截、256KB 限制与 XSS 净化。</CardDescription>
              </div>
              <div className='flex items-center gap-4'>
                <label className='flex items-center gap-2 text-sm'>
                  <Switch checked={draft.custom_css_enabled} onCheckedChange={(v) => setDraft((d) => ({ ...d, custom_css_enabled: v }))} />
                  总开关
                </label>
                <label className='flex items-center gap-2 text-sm'>
                  <Switch checked={draft.auto_sync_enabled} onCheckedChange={(v) => setDraft((d) => ({ ...d, auto_sync_enabled: v }))} />
                  远程定时同步
                </label>
                <Button
                  size='sm'
                  onClick={() => {
                    setEditingId(null)
                    setPName('')
                    setPType('inline')
                    setPInline('')
                    setPURL('')
                    setPSort('10')
                    setPEnabled(true)
                    setDialogOpen(true)
                  }}
                >
                  <Plus className='mr-1 size-4' />新建方案
                </Button>
              </div>
            </CardHeader>
            <CardContent>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>排序 / 名称</TableHead>
                    <TableHead>来源类型</TableHead>
                    <TableHead>状态 / 同步</TableHead>
                    <TableHead className='text-right'>操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {profiles.length === 0 ? (
                    <TableRow><TableCell colSpan={4} className='text-muted-foreground py-8 text-center'>暂无自定义 CSS 方案</TableCell></TableRow>
                  ) : (
                    profiles.map((p) => (
                      <TableRow key={p.id}>
                        <TableCell>
                          <div className='font-medium'>#{p.sort_order} · {p.name}</div>
                          {p.remote_url && <div className='text-muted-foreground font-mono text-xs'>{p.remote_url}</div>}
                        </TableCell>
                        <TableCell><Badge variant='outline'>{p.source_type === 'remote_url' ? '远程 URL' : '内联 CSS'}</Badge></TableCell>
                        <TableCell className='text-xs'>
                          <Badge variant={p.enabled ? 'default' : 'secondary'}>{p.enabled ? '启用' : '禁用'}</Badge>
                          {p.last_error && <div className='text-destructive mt-1'>{p.last_error}</div>}
                        </TableCell>
                        <TableCell className='space-x-1 text-right'>
                          {p.source_type === 'remote_url' && (
                            <Button size='sm' variant='outline' onClick={() => syncMut.mutate(p.id)}>
                              <RefreshCw className='mr-1 size-3.5' />拉取
                            </Button>
                          )}
                          <Button size='sm' variant='ghost' onClick={() => openEdit(p)}>编辑</Button>
                          <Button size='icon' variant='ghost' onClick={() => delMut.mutate(p.id)}>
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
      </Tabs>

      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent className='max-w-lg'>
          <DialogHeader>
            <DialogTitle>{editingId ? '编辑 CSS 方案' : '新建 CSS 方案'}</DialogTitle>
          </DialogHeader>
          <div className='space-y-3'>
            <div className='grid grid-cols-3 gap-2'>
              <div className='col-span-2 space-y-1'><Label>方案名称</Label><Input value={pName} onChange={(e) => setPName(e.target.value)} /></div>
              <div className='space-y-1'><Label>排序权重</Label><Input type='number' value={pSort} onChange={(e) => setPSort(e.target.value)} /></div>
            </div>
            <div className='space-y-1'>
              <Label>来源类型</Label>
              <Select value={pType} onValueChange={(v) => setPType(v as 'inline' | 'remote_url')}>
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value='inline'>内联手写 CSS</SelectItem>
                  <SelectItem value='remote_url'>远程 URL 自动拉取</SelectItem>
                </SelectContent>
              </Select>
            </div>
            {pType === 'inline' ? (
              <div className='space-y-1'>
                <Label>CSS 内容（保存时自动安全净化）</Label>
                <Textarea rows={8} className='font-mono text-xs' value={pInline} onChange={(e) => setPInline(e.target.value)} />
              </div>
            ) : (
              <div className='space-y-1'>
                <Label>远程 CSS URL（HTTPS/HTTP，禁私网 IP）</Label>
                <Input value={pURL} onChange={(e) => setPURL(e.target.value)} placeholder='https://cdn.example.com/custom.css' />
              </div>
            )}
            <div className='flex items-center justify-between'>
              <Label>启用该方案</Label>
              <Switch checked={pEnabled} onCheckedChange={setPEnabled} />
            </div>
          </div>
          <DialogFooter>
            <Button variant='outline' onClick={() => setDialogOpen(false)}>取消</Button>
            <Button onClick={() => saveProfileMut.mutate()} disabled={!pName.trim()}>保存</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
