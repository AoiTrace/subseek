import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import {
  BookOpen,
  Bot,
  Bug,
  DatabaseZap,
  HardDrive,
  Info,
  LogOut,
  Monitor,
  Moon,
  Palette,
  PanelLeft,
  PanelTop,
  QrCode,
  RefreshCw,
  Send,
  Settings2,
  Sun,
} from 'lucide-react'
import { toast } from 'sonner'
import { useTheme } from '@/context/theme-provider'
import { api } from '@/lib/api'
import { getCookie, setCookie } from '@/lib/cookies'
import { handleServerError } from '@/lib/handle-server-error'
import { profileQueryFn } from '@/lib/profile'
import { useAuthStore } from '@/stores/auth-store'
import useDialogState from '@/hooks/use-dialog-state'
import { useVersionCheck } from '@/hooks/use-version-check'
import { Avatar, AvatarFallback, AvatarImage } from '@/components/ui/avatar'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Switch } from '@/components/ui/switch'
import { BackupDialog } from '@/components/backup-dialog'
import { SignOutDialog } from '@/components/sign-out-dialog'
import { UpdateDialog } from '@/components/update-dialog'
import { AboutDialog } from './about-dialog'
import { useNavLayout } from './nav-layout'
import { QrLoginDialog } from './qr-login-dialog'
import { TgBindDialog } from './tg-bind-dialog'

const THEME_STYLE_OPTIONS = [
  { value: 'subseek', label: '默认' },
  { value: 'flat', label: '扁平' },
  { value: 'anime', label: '二次元' },
  { value: 'glass', label: '玻璃' },
  { value: 'blackgold', label: '黑金' },
] as const

interface DebugStatus {
  enabled: boolean
  log_path?: string
  started_at?: string
  file_size?: string
  duration?: string
}

export function UserMenu() {
  const [signOutOpen, setSignOutOpen] = useDialogState<boolean>()
  const [backupDialogOpen, setBackupDialogOpen] = useState(false)
  const [updateDialogOpen, setUpdateDialogOpen] = useState(false)
  const [tgBindOpen, setTgBindOpen] = useState(false)
  const [qrLoginOpen, setQrLoginOpen] = useState(false)
  const [aboutOpen, setAboutOpen] = useState(false)

  const navigate = useNavigate()
  const { auth } = useAuthStore()
  const { theme, setTheme } = useTheme()
  const { layout, toggleLayout } = useNavLayout()
  const { currentVersion, hasUpdate } = useVersionCheck()
  const queryClient = useQueryClient()

  const { data: profile } = useQuery({
    queryKey: ['profile'],
    queryFn: profileQueryFn,
    enabled: Boolean(auth.accessToken),
    staleTime: 5 * 60 * 1000,
  })

  const { data: debugStatus } = useQuery({
    queryKey: ['debug-status'],
    queryFn: async () => {
      const response = await api.get<DebugStatus>('/api/user/debug/status')
      return response.data
    },
    enabled: Boolean(auth.accessToken),
    refetchInterval: (query) => (query.state.data?.enabled ? 5000 : false),
  })

  const enableDebugMutation = useMutation({
    mutationFn: async () => {
      const response = await api.post('/api/user/debug/enable')
      return response.data
    },
    onSuccess: () => {
      toast.success('Debug 日志已开启')
      void queryClient.invalidateQueries({ queryKey: ['debug-status'] })
    },
    onError: (error) => {
      handleServerError(error)
      toast.error('开启 Debug 日志失败')
    },
  })

  const disableDebugMutation = useMutation({
    mutationFn: async () => {
      const response = await api.post('/api/user/debug/disable')
      return response.data
    },
    onSuccess: () => {
      toast.success('Debug 日志已关闭')
      void queryClient.invalidateQueries({ queryKey: ['debug-status'] })
    },
    onError: (error) => {
      handleServerError(error)
      toast.error('关闭 Debug 日志失败')
    },
  })

  const handleDebugToggle = (checked: boolean) => {
    if (checked) {
      enableDebugMutation.mutate()
    } else {
      disableDebugMutation.mutate()
    }
  }

  const currentStyle = getCookie('subseek-theme-style') || 'subseek'
  const displayName = profile?.nickname || profile?.username || '用户'
  const fallbackAvatar = profile?.is_admin
    ? `${import.meta.env.BASE_URL}images/admin-avatar.webp`
    : `${import.meta.env.BASE_URL}images/user-avatar.png`
  const avatarSrc = profile?.avatar_url?.trim()
    ? profile.avatar_url.trim()
    : fallbackAvatar
  const fallbackText = displayName.slice(0, 2)
  const emailText = profile?.email?.trim()
  const levelText = profile?.role ? profile.role.toUpperCase() : 'USER'

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant='outline'
            size='sm'
            aria-label={`用户菜单: ${displayName}`}
            className='user-menu-trigger pixel-button h-9 min-w-0 justify-center gap-2 overflow-hidden px-2 py-2 sm:min-w-[116px] sm:px-3'
          >
            <span className='sr-only'>{`用户菜单: ${displayName}`}</span>
            <Avatar className='um-avatar size-7 border-[1.5px] border-[color:rgba(241,140,110,0.45)] shadow-[2px_2px_0_rgba(0,0,0,0.2)]'>
              <AvatarImage src={avatarSrc} alt={displayName} />
              <AvatarFallback>{fallbackText || '用户'}</AvatarFallback>
            </Avatar>
            <div className='hidden sm:flex sm:flex-col sm:items-start sm:leading-tight'>
              <span className='um-name max-w-[78px] truncate text-xs font-semibold'>
                {displayName}
              </span>
              <span className='um-level text-muted-foreground text-[10px] tracking-[0.14em] uppercase'>
                {levelText}
              </span>
            </div>
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align='end' className='w-64 space-y-1 p-2'>
          <div className='flex items-center gap-3 px-2 py-2'>
            <Avatar className='size-10 shrink-0'>
              <AvatarImage src={avatarSrc} alt={displayName} />
              <AvatarFallback>{fallbackText || '用户'}</AvatarFallback>
            </Avatar>
            <div className='min-w-0 flex-1'>
              <p className='truncate text-sm leading-tight font-semibold'>{displayName}</p>
              <p className='text-muted-foreground truncate text-xs'>
                {profile?.username || '未登录'}
              </p>
              {emailText && (
                <p className='text-muted-foreground truncate text-[11px]'>{emailText}</p>
              )}
            </div>
          </div>

          <DropdownMenuSeparator />

          <DropdownMenuItem asChild className='cursor-pointer'>
            <Link to='/settings' className='flex items-center gap-2'>
              <Settings2 className='size-4' />
              个人设置
            </Link>
          </DropdownMenuItem>
          <DropdownMenuItem
            className='cursor-pointer gap-2'
            onClick={() => setTgBindOpen(true)}
          >
            <Send className='size-4' />
            绑定 Telegram
          </DropdownMenuItem>
          <DropdownMenuItem
            className='cursor-pointer gap-2'
            onClick={() => setQrLoginOpen(true)}
          >
            <QrCode className='size-4' />
            扫码登录客户端
          </DropdownMenuItem>
          <DropdownMenuItem className='cursor-pointer gap-2' onClick={toggleLayout}>
            {layout === 'topbar' ? (
              <>
                <PanelLeft className='size-4' />
                切换到侧边栏
              </>
            ) : (
              <>
                <PanelTop className='size-4' />
                切换到顶栏
              </>
            )}
          </DropdownMenuItem>

          <DropdownMenuSeparator />

          <DropdownMenuLabel className='text-muted-foreground flex items-center gap-1.5 px-2 py-1 text-[11px] font-normal'>
            <Palette className='size-3.5' />
            界面风格与明暗
          </DropdownMenuLabel>
          <div className='space-y-1.5 px-2 pb-1.5'>
            <div className='grid grid-cols-5 gap-1'>
              {THEME_STYLE_OPTIONS.map((opt) => (
                <button
                  key={opt.value}
                  type='button'
                  onClick={(e) => {
                    e.stopPropagation()
                    if (currentStyle !== opt.value) {
                      setCookie('subseek-theme-style', opt.value, 60 * 60 * 24 * 365)
                      window.location.reload()
                    }
                  }}
                  className={`rounded border px-1 py-1 text-[10px] font-medium transition-colors ${
                    currentStyle === opt.value
                      ? 'bg-primary text-primary-foreground border-primary'
                      : 'bg-background hover:bg-muted border-border'
                  }`}
                >
                  {opt.label}
                </button>
              ))}
            </div>
            <div className='grid grid-cols-3 gap-1'>
              {[
                { value: 'light' as const, label: '浅色', icon: Sun },
                { value: 'dark' as const, label: '深色', icon: Moon },
                { value: 'system' as const, label: '跟随', icon: Monitor },
              ].map((m) => {
                const Icon = m.icon
                return (
                  <button
                    key={m.value}
                    type='button'
                    onClick={(e) => {
                      e.stopPropagation()
                      setTheme(m.value)
                    }}
                    className={`inline-flex items-center justify-center gap-1 rounded border px-1.5 py-1 text-[10px] transition-colors ${
                      theme === m.value
                        ? 'bg-primary/15 text-primary border-primary/50 font-semibold'
                        : 'bg-background hover:bg-muted border-border'
                    }`}
                  >
                    <Icon className='size-3' />
                    {m.label}
                  </button>
                )
              })}
            </div>
          </div>

          <DropdownMenuItem
            className='cursor-pointer justify-between'
            onSelect={(e) => e.preventDefault()}
          >
            <div className='flex items-center gap-2'>
              <Bug className='size-4' />
              <span>Debug 日志</span>
            </div>
            <Switch
              checked={Boolean(debugStatus?.enabled)}
              onCheckedChange={handleDebugToggle}
              disabled={enableDebugMutation.isPending || disableDebugMutation.isPending}
              onClick={(e) => e.stopPropagation()}
            />
          </DropdownMenuItem>

          {profile?.is_admin && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuLabel className='text-muted-foreground px-2 py-1 text-[11px] font-normal'>
                管理员工具
              </DropdownMenuLabel>
              <DropdownMenuItem
                className='cursor-pointer gap-2'
                onClick={() => {
                  void navigate({
                    to: '/system-settings',
                    search: { tab: 'tgbot' } as never,
                  })
                }}
              >
                <Bot className='size-4' />
                TG Bot &amp; MiniApp
              </DropdownMenuItem>
              <DropdownMenuItem
                className='cursor-pointer gap-2'
                onClick={() => setBackupDialogOpen(true)}
              >
                <HardDrive className='size-4' />
                备份数据
              </DropdownMenuItem>
              <DropdownMenuItem asChild className='cursor-pointer'>
                <Link to='/migrate-legacy' className='flex items-center gap-2'>
                  <DatabaseZap className='size-4' />
                  从旧版迁移
                </Link>
              </DropdownMenuItem>
              <DropdownMenuItem
                className='cursor-pointer gap-2'
                onClick={() => setUpdateDialogOpen(true)}
              >
                <RefreshCw className='size-4' />
                <span className='relative flex items-center gap-1.5'>
                  检查更新
                  {hasUpdate && (
                    <span className='relative flex size-2'>
                      <span className='bg-primary absolute inline-flex h-full w-full animate-ping rounded-full opacity-75' />
                      <span className='bg-primary relative inline-flex size-2 rounded-full' />
                    </span>
                  )}
                </span>
              </DropdownMenuItem>
            </>
          )}

          <DropdownMenuSeparator />

          <DropdownMenuItem asChild className='cursor-pointer'>
            <a
              href='https://github.com/AoiTrace/subseek#readme'
              target='_blank'
              rel='noopener noreferrer'
              className='flex items-center gap-2'
            >
              <BookOpen className='size-4' />
              使用帮助
            </a>
          </DropdownMenuItem>
          <DropdownMenuItem
            className='cursor-pointer justify-between'
            onClick={() => setAboutOpen(true)}
          >
            <span className='flex items-center gap-2'>
              <Info className='size-4' />
              关于 Subseek
            </span>
            <span className='text-muted-foreground font-mono text-[11px]'>
              v{currentVersion}
            </span>
          </DropdownMenuItem>

          <DropdownMenuSeparator />

          <DropdownMenuItem
            onClick={() => setSignOutOpen(true)}
            className='text-destructive focus:text-destructive cursor-pointer gap-2'
          >
            <LogOut className='size-4' />
            退出登录
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>

      <SignOutDialog open={Boolean(signOutOpen)} onOpenChange={(value) => setSignOutOpen(value)} />
      <BackupDialog open={backupDialogOpen} onOpenChange={setBackupDialogOpen} />
      <UpdateDialog open={updateDialogOpen} onOpenChange={setUpdateDialogOpen} />
      <TgBindDialog open={tgBindOpen} onOpenChange={setTgBindOpen} />
      <QrLoginDialog open={qrLoginOpen} onOpenChange={setQrLoginOpen} />
      <AboutDialog open={aboutOpen} onOpenChange={setAboutOpen} />
    </>
  )
}
