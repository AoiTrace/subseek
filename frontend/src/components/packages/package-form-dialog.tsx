import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AxiosError } from 'axios'
import { AlertCircle, AlertTriangle, Loader2, RefreshCw } from 'lucide-react'
import { toast } from 'sonner'
import { listForwardChains } from '@/features/forward/api'
import type { ChainRecord } from '@/features/forward/types'
import {
  listAvailableTemplates,
  type ClientTemplateKey,
  type Phase3PackageRecord,
  type Phase3PackageUpsertPayload,
  type TemplateOption,
} from '@/lib/phase3-workflows-api'
import {
  bytesToGiB,
  createAdminPackage,
  createRateLimitRule,
  gibToBytes,
  listInbounds,
  listPackageNodes,
  listRateLimitRules,
  listServers,
  setPackageNodes,
  updateAdminPackage,
  updateRateLimitRule,
} from '@/lib/subseek-api'
import type {
  BillingDirection,
  InboundNodeInfo,
  InboundRecord,
  IPExceedAction,
  RateLimitMode,
  RateLimitRule,
  ResetMode,
  ServerRecord,
} from '@/lib/subseek-types'
import {
  assertPackageFormNodesCanSave,
  buildEditablePackageNodeRows,
  buildPackageNodeSavePayload,
  derivePackageFormNodesState,
  refetchFailedPackageNodeQueries,
  togglePackageNodeRow,
  type EditableNodeRow,
  type PackageFormNodesState,
} from '@/components/packages/package-nodes-state'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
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
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'

interface PackageFormDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  pkg: Phase3PackageRecord | null
  allPackages: Phase3PackageRecord[]
  onSaved: () => void
}

const CLIENT_TEMPLATE_FIELDS: Array<{ key: ClientTemplateKey; label: string }> = [
  { key: 'clash', label: 'Clash / Mihomo' },
  { key: 'singbox', label: 'sing-box' },
  { key: 'surge', label: 'Surge' },
  { key: 'loon', label: 'Loon' },
  { key: 'qx', label: 'QuantumultX' },
]

const EMPTY_TEMPLATES: TemplateOption[] = []
const EMPTY_FORWARD_CHAINS: ChainRecord[] = []
const EMPTY_SERVERS: ServerRecord[] = []
const EMPTY_INBOUNDS: InboundRecord[] = []
const EMPTY_BOUND_NODES: InboundNodeInfo[] = []
const EMPTY_RATE_LIMIT_RULES: RateLimitRule[] = []

function extractErrMsg(error: unknown): string {
  if (error instanceof AxiosError) {
    const data = error.response?.data as Record<string, unknown> | string | undefined
    if (typeof data === 'string' && data.trim()) return data.trim()
    if (data && typeof data === 'object') {
      for (const field of ['msg', 'message', 'error', 'title'] as const) {
        const value = data[field]
        if (typeof value === 'string' && value.trim()) return value.trim()
      }
    }
  }
  if (error instanceof Error && error.message.trim()) return error.message.trim()
  return '保存失败，请稍后重试'
}

export interface PackageFormNodesSectionProps {
  bindAllNodes: boolean
  nodesState: PackageFormNodesState
  nodeRows: EditableNodeRow[]
  isSaving: boolean
  isRetrying?: boolean
  onRetry: () => void
  onToggleBindAll: (checked: boolean) => void
  onSelectAll: () => void
  onClearAll: () => void
  onToggleRow: (inboundId: number, checked: boolean) => void
  onUpdateMultiplier: (inboundId: number, value: string) => void
}

export function PackageFormNodesSection({
  bindAllNodes,
  nodesState,
  nodeRows,
  isSaving,
  isRetrying = false,
  onRetry,
  onToggleBindAll,
  onSelectAll,
  onClearAll,
  onToggleRow,
  onUpdateMultiplier,
}: PackageFormNodesSectionProps) {
  const controlsDisabled = !nodesState.isReady || isSaving
  const selectedNodeCount = nodeRows.filter((r) => r.selected).length
  const explicitOverrideCount = nodeRows.filter((r) => r.has_explicit_setting).length
  const disabledOverrideCount = nodeRows.filter(
    (r) => r.has_explicit_setting && !r.enabled
  ).length

  const summaryText = nodesState.hasQueryError
    ? '加载失败'
    : !nodesState.isReady
      ? '加载中...'
      : bindAllNodes
        ? '全部节点'
        : `已选 ${selectedNodeCount}/${nodeRows.length}`

  return (
    <div className='space-y-2 rounded-md border p-3'>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <div>
          <Label className='text-sm font-medium'>关联受管入站节点（{summaryText}）</Label>
          <p className='text-muted-foreground text-xs'>
            {bindAllNodes
              ? '已开启关联全部节点，保存时将保留既有单节点覆写配置。'
              : '不勾选任何节点时保存将提示确认并默认关联【全部节点】（含后续新增入站）。'}
          </p>
        </div>
        <div className='flex items-center gap-2'>
          <Label htmlFor='pkg-bind-all-nodes' className='text-xs'>
            关联全部节点（含后续新增入站）
          </Label>
          <Switch
            id='pkg-bind-all-nodes'
            checked={bindAllNodes}
            disabled={controlsDisabled}
            onCheckedChange={onToggleBindAll}
          />
        </div>
      </div>

      {nodesState.hasQueryError ? (
        <div
          role='alert'
          className='border-destructive/50 bg-destructive/10 text-destructive flex flex-wrap items-center justify-between gap-3 rounded-md border px-3 py-2.5 text-sm'
        >
          <div className='flex items-start gap-2'>
            <AlertCircle className='mt-0.5 size-4 shrink-0' />
            <div className='space-y-0.5'>
              <div className='font-medium'>加载节点绑定配置失败，已禁止保存以防覆盖原有数据</div>
              <div className='text-xs opacity-90'>
                {nodesState.errorItems.map((item) => `${item.label}：${item.message}`).join('；')}
              </div>
            </div>
          </div>
          <Button
            type='button'
            size='sm'
            variant='outline'
            disabled={isRetrying}
            onClick={onRetry}
          >
            <RefreshCw className={`mr-1.5 size-3.5 ${isRetrying ? 'animate-spin' : ''}`} />
            {isRetrying ? '重试中...' : '重试加载'}
          </Button>
        </div>
      ) : !nodesState.isReady ? (
        <div className='text-muted-foreground flex items-center justify-center gap-2 rounded border border-dashed py-4 text-xs'>
          <Loader2 className='size-4 animate-spin' />
          正在加载受管入站节点与绑定配置...
        </div>
      ) : bindAllNodes ? (
        <div className='text-muted-foreground space-y-1 rounded border border-dashed py-3 text-center text-xs'>
          <div>
            当前为【关联全部节点】模式（共 {nodeRows.length} 个已发现入站，含后续新增入站）。关闭开关可切换为手动勾选指定节点。
          </div>
          {explicitOverrideCount > 0 && (
            <div>
              已保留 {explicitOverrideCount} 项显式覆写（含 {disabledOverrideCount} 项已禁用），可在“节点配置”弹窗中细调。
            </div>
          )}
        </div>
      ) : (
        <>
          {nodeRows.length > 0 && (
            <div className='flex justify-end gap-1.5'>
              <Button
                type='button'
                size='sm'
                variant='outline'
                className='h-7 text-xs'
                disabled={controlsDisabled}
                onClick={onSelectAll}
              >
                全选
              </Button>
              <Button
                type='button'
                size='sm'
                variant='ghost'
                className='h-7 text-xs'
                disabled={controlsDisabled}
                onClick={onClearAll}
              >
                清空
              </Button>
            </div>
          )}
          {nodeRows.length === 0 ? (
            <div className='text-muted-foreground rounded border border-dashed py-4 text-center text-xs'>
              暂无受管 Xray 入站节点。保存后默认关联未来新增的全部节点。
            </div>
          ) : (
            <div className='max-h-56 space-y-1.5 overflow-y-auto pr-1'>
              {nodeRows.map((row) => (
                <div
                  key={row.inbound_id}
                  className='flex flex-wrap items-center gap-2 rounded border px-2.5 py-1.5 text-xs'
                >
                  <Checkbox
                    checked={row.selected}
                    disabled={controlsDisabled}
                    onCheckedChange={(v) => onToggleRow(row.inbound_id, Boolean(v))}
                  />
                  <div className='min-w-[160px] flex-1'>
                    <span className='font-medium'>{row.server_name}</span>
                    <span className='text-muted-foreground mx-1.5 font-mono'>
                      {row.inbound_tag}
                    </span>
                    <Badge variant='outline' className='font-mono text-[10px]'>
                      {row.protocol}:{row.port}
                    </Badge>
                    {row.selected && !row.enabled && (
                      <Badge variant='secondary' className='ml-1 text-[10px]'>
                        已停用
                      </Badge>
                    )}
                    {row.selected && row.speed_override_mbps.trim() !== '' && (
                      <Badge variant='secondary' className='ml-1 text-[10px]'>
                        限速 {row.speed_override_mbps}Mbps
                      </Badge>
                    )}
                  </div>
                  <div className='flex items-center gap-1.5'>
                    <span className='text-muted-foreground'>倍率</span>
                    <Input
                      type='number'
                      step='0.1'
                      min={0}
                      disabled={controlsDisabled || !row.selected}
                      placeholder={`默认 ${row.default_multiplier}`}
                      value={row.multiplier_override}
                      onChange={(e) => onUpdateMultiplier(row.inbound_id, e.target.value)}
                      className='h-7 w-24 text-xs'
                    />
                  </div>
                </div>
              ))}
            </div>
          )}
        </>
      )}
    </div>
  )
}

export interface PackageFormFooterProps {
  name: string
  canSave: boolean
  isSaving: boolean
  onClose: () => void
  onSave: () => void
}

export function PackageFormFooter({
  name,
  canSave,
  isSaving,
  onClose,
  onSave,
}: PackageFormFooterProps) {
  return (
    <DialogFooter>
      <Button variant='outline' onClick={onClose}>
        取消
      </Button>
      <Button disabled={!name.trim() || !canSave || isSaving} onClick={onSave}>
        {isSaving ? '保存中...' : '保存'}
      </Button>
    </DialogFooter>
  )
}

export function PackageFormDialog({
  open,
  onOpenChange,
  pkg,
  allPackages,
  onSaved,
}: PackageFormDialogProps) {
  const qc = useQueryClient()
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [trafficGiB, setTrafficGiB] = useState('100')
  const [billingDirection, setBillingDirection] = useState<BillingDirection>('both')
  const [durationDays, setDurationDays] = useState('30')
  const [resetMode, setResetMode] = useState<ResetMode>('bind_day')
  const [resetDay, setResetDay] = useState('1')
  const [speedLimitMbps, setSpeedLimitMbps] = useState('0')
  const [deviceLimit, setDeviceLimit] = useState('0')
  const [onlineIPLimit, setOnlineIPLimit] = useState('0')
  const [ipExceedAction, setIpExceedAction] = useState<IPExceedAction>('reject')
  const [fallbackPkgId, setFallbackPkgId] = useState('none')
  const [allowRoutedExit, setAllowRoutedExit] = useState(false)
  const [maxRoutedExits, setMaxRoutedExits] = useState('2')
  const [allowSelfForward, setAllowSelfForward] = useState(false)
  const [maxForwardRules, setMaxForwardRules] = useState('2')
  const [forwardMultiplier, setForwardMultiplier] = useState('1')
  const [enabled, setEnabled] = useState(true)
  const [sortOrder, setSortOrder] = useState('0')

  // Phase 3 extensions
  const [billLandingNodes, setBillLandingNodes] = useState(false)
  const [naturalDayRenew, setNaturalDayRenew] = useState(false)
  const [clientTemplates, setClientTemplates] = useState<Partial<Record<ClientTemplateKey, string>>>({})
  const [allowedChains, setAllowedChains] = useState<string[]>([])
  const [bindAllNodes, setBindAllNodes] = useState(false)
  const [nodesDirty, setNodesDirty] = useState(false)
  const [persistedPkg, setPersistedPkg] = useState<Phase3PackageRecord | null>(null)
  const [nodeRows, setNodeRows] = useState<EditableNodeRow[]>([])
  const [initializedNodesSession, setInitializedNodesSession] = useState<string | null>(null)
  const [rlInitializedSession, setRlInitializedSession] = useState<string | null>(null)
  const [confirmAllNodesOpen, setConfirmAllNodesOpen] = useState(false)

  // Session refs prevent query refetches from clobbering user edits mid-session
  const baseInitRef = useRef<string | null>(null)
  const rlInitRef = useRef<string | null>(null)
  const nodesExplicitlyWrittenRef = useRef(false)

  // Quick package-level auto rate-limit rule
  const [rlEnabled, setRlEnabled] = useState(false)
  const [rlId, setRlId] = useState<number | null>(null)
  const [rlMode, setRlMode] = useState<RateLimitMode>('sustained')
  const [rlThresholdMbps, setRlThresholdMbps] = useState('200')
  const [rlSustainSec, setRlSustainSec] = useState('180')
  const [rlWindowSec, setRlWindowSec] = useState('600')
  const [rlBurstCount, setRlBurstCount] = useState('3')
  const [rlLimitMbps, setRlLimitMbps] = useState('50')
  const [rlDurationSec, setRlDurationSec] = useState('1800')
  const [rlCooldownSec, setRlCooldownSec] = useState('600')

  const { data: templates = EMPTY_TEMPLATES } = useQuery({
    queryKey: ['package-template-options'],
    queryFn: listAvailableTemplates,
    enabled: open,
    staleTime: 60_000,
  })
  const { data: forwardChains = EMPTY_FORWARD_CHAINS } = useQuery({
    queryKey: ['forward-chains-for-pkg'],
    queryFn: listForwardChains,
    enabled: open,
    staleTime: 30_000,
  })
  const isEdit = Boolean(pkg)
  const isPkgBindAll = Boolean(pkg?.bind_all_nodes)

  const serversQuery = useQuery({
    queryKey: ['servers'],
    queryFn: listServers,
    enabled: open,
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const inboundsQuery = useQuery({
    queryKey: ['xray-inbounds', 'all'],
    queryFn: () => listInbounds(),
    enabled: open,
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const boundNodesQuery = useQuery({
    queryKey: ['package-nodes', pkg?.id],
    queryFn: () => listPackageNodes(pkg!.id),
    enabled: open && isEdit,
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const rlRulesQuery = useQuery({
    queryKey: ['ratelimit-rules', 'package', pkg?.id],
    queryFn: () => listRateLimitRules('package', pkg!.id),
    enabled: open && isEdit,
    staleTime: 0,
    refetchOnMount: 'always',
    retry: false,
  })
  const existingRlRules = rlRulesQuery.data ?? EMPTY_RATE_LIMIT_RULES

  const servers = serversQuery.data ?? EMPTY_SERVERS
  const allInbounds = inboundsQuery.data ?? EMPTY_INBOUNDS
  const boundNodes = boundNodesQuery.data ?? EMPTY_BOUND_NODES

  const sessionKey = pkg ? String(pkg.id) : 'new'

  useEffect(() => {
    if (!open) {
      baseInitRef.current = null
      rlInitRef.current = null
      nodesExplicitlyWrittenRef.current = false
      setPersistedPkg(null)
      setNodesDirty(false)
      setRlInitializedSession(null)
      setConfirmAllNodesOpen(false)
      return
    }
    if (baseInitRef.current === sessionKey) return
    setPersistedPkg(pkg)
    setNodesDirty(false)
    nodesExplicitlyWrittenRef.current = false
    if (pkg) {
      setName(pkg.name)
      setDescription(pkg.description)
      setTrafficGiB(String(bytesToGiB(pkg.traffic_limit_bytes)))
      setBillingDirection(pkg.billing_direction)
      setDurationDays(String(pkg.duration_days))
      setResetMode(pkg.reset_mode)
      setResetDay(String(pkg.reset_day || 1))
      setSpeedLimitMbps(String(pkg.speed_limit_mbps || 0))
      setDeviceLimit(String(pkg.device_limit || 0))
      setOnlineIPLimit(String(pkg.online_ip_limit || 0))
      setIpExceedAction(pkg.ip_exceed_action || 'reject')
      setFallbackPkgId(pkg.fallback_package_id ? String(pkg.fallback_package_id) : 'none')
      setAllowRoutedExit(pkg.allow_routed_exit)
      setMaxRoutedExits(String(pkg.max_routed_exits || 0))
      setAllowSelfForward(pkg.allow_self_forward)
      setMaxForwardRules(String(pkg.max_forward_rules || 0))
      setForwardMultiplier(String(pkg.forward_multiplier || 1))
      setEnabled(pkg.enabled)
      setSortOrder(String(pkg.sort_order || 0))
      setBillLandingNodes(Boolean(pkg.bill_landing_nodes))
      setNaturalDayRenew(Boolean(pkg.natural_day_renew))
      setClientTemplates(pkg.client_templates ?? {})
      setAllowedChains(pkg.allowed_forward_chains ?? [])
      setBindAllNodes(Boolean(pkg.bind_all_nodes))
    } else {
      setName('')
      setDescription('')
      setTrafficGiB('100')
      setBillingDirection('both')
      setDurationDays('30')
      setResetMode('bind_day')
      setResetDay('1')
      setSpeedLimitMbps('0')
      setDeviceLimit('0')
      setOnlineIPLimit('0')
      setIpExceedAction('reject')
      setFallbackPkgId('none')
      setAllowRoutedExit(false)
      setMaxRoutedExits('2')
      setAllowSelfForward(false)
      setMaxForwardRules('2')
      setForwardMultiplier('1')
      setEnabled(true)
      setSortOrder('0')
      setBillLandingNodes(false)
      setNaturalDayRenew(false)
      setClientTemplates({})
      setAllowedChains([])
      setBindAllNodes(false)
    }
    baseInitRef.current = sessionKey
  }, [open, pkg, sessionKey])

  useEffect(() => {
    if (!open) return
    if (rlInitRef.current === sessionKey) return
    if (isEdit && !(rlRulesQuery.isSuccess && !rlRulesQuery.isFetching)) return
    const rule = pkg ? existingRlRules[0] : undefined
    if (rule) {
      setRlId(rule.id)
      setRlEnabled(rule.enabled)
      setRlMode(rule.mode)
      setRlThresholdMbps(String(rule.threshold_mbps))
      setRlSustainSec(String(rule.sustain_seconds))
      setRlWindowSec(String(rule.window_seconds))
      setRlBurstCount(String(rule.burst_count))
      setRlLimitMbps(String(rule.limit_mbps))
      setRlDurationSec(String(rule.duration_seconds))
      setRlCooldownSec(String(rule.cooldown_seconds))
    } else {
      setRlId(null)
      setRlEnabled(false)
      setRlMode('sustained')
      setRlThresholdMbps('200')
      setRlSustainSec('180')
      setRlWindowSec('600')
      setRlBurstCount('3')
      setRlLimitMbps('50')
      setRlDurationSec('1800')
      setRlCooldownSec('600')
    }
    rlInitRef.current = sessionKey
    setRlInitializedSession(sessionKey)
  }, [
    open,
    pkg,
    isEdit,
    sessionKey,
    existingRlRules,
    rlRulesQuery.isSuccess,
    rlRulesQuery.isFetching,
  ])

  const saveMutation = useMutation({
    mutationFn: async (effectiveBindAllNodes: boolean) => {
      assertPackageFormNodesCanSave({
        isEdit,
        pkg,
        isReady: nodesState.isReady,
        hasQueryError: nodesState.hasQueryError,
      })
      if (isEdit && (rlRulesQuery.isError || rlInitRef.current !== sessionKey)) {
        throw new Error('套餐自动限速规则尚未就绪或加载失败，已禁止保存以防重复创建规则')
      }
      const cleanedTemplates: Partial<Record<ClientTemplateKey, string>> = {}
      for (const field of CLIENT_TEMPLATE_FIELDS) {
        const val = clientTemplates[field.key]?.trim()
        if (val) cleanedTemplates[field.key] = val
      }
      const payload: Phase3PackageUpsertPayload = {
        name: name.trim(),
        description: description.trim(),
        traffic_limit_bytes: gibToBytes(Number(trafficGiB) || 0),
        billing_direction: billingDirection,
        duration_days: Math.max(0, Number(durationDays) || 0),
        reset_mode: resetMode,
        reset_day: Math.min(28, Math.max(1, Number(resetDay) || 1)),
        speed_limit_mbps: Math.max(0, Number(speedLimitMbps) || 0),
        device_limit: Math.max(0, Number(deviceLimit) || 0),
        online_ip_limit: Math.max(0, Number(onlineIPLimit) || 0),
        ip_exceed_action: ipExceedAction,
        fallback_package_id: fallbackPkgId === 'none' ? null : Number(fallbackPkgId),
        allow_routed_exit: allowRoutedExit,
        max_routed_exits: Math.max(0, Number(maxRoutedExits) || 0),
        allow_self_forward: allowSelfForward,
        max_forward_rules: Math.max(0, Number(maxForwardRules) || 0),
        forward_multiplier: Number(forwardMultiplier) > 0 ? Number(forwardMultiplier) : 1,
        enabled,
        sort_order: Number(sortOrder) || 0,
        client_templates: cleanedTemplates,
        bind_all_nodes: effectiveBindAllNodes,
        bill_landing_nodes: billLandingNodes,
        natural_day_renew: naturalDayRenew,
        allowed_forward_chains: allowSelfForward ? allowedChains : [],
      }

      const targetPkg = persistedPkg ?? pkg
      const saved = targetPkg
        ? await updateAdminPackage(targetPkg.id, payload)
        : await createAdminPackage(payload)
      setPersistedPkg(saved)
      void qc.invalidateQueries({ queryKey: ['admin-packages'] })
      void qc.invalidateQueries({ queryKey: ['packages'] })

      // Sync bound nodes only when creating or when node mode/rows were modified
      const shouldSyncNodes =
        !pkg || nodesDirty || effectiveBindAllNodes !== Boolean(pkg.bind_all_nodes)
      if (shouldSyncNodes) {
        try {
          if (effectiveBindAllNodes) {
            const hadExplicitSettings =
              boundNodes.some((b) => b.setting_id > 0) || nodesExplicitlyWrittenRef.current
            const switchingToBindAll =
              !pkg || !pkg.bind_all_nodes || nodesExplicitlyWrittenRef.current
            if (switchingToBindAll && hadExplicitSettings) {
              await setPackageNodes(saved.id, [])
              nodesExplicitlyWrittenRef.current = false
              await qc.invalidateQueries({ queryKey: ['package-nodes', saved.id] })
            }
          } else {
            const selectedPayload = buildPackageNodeSavePayload(false, nodeRows, false)
            await setPackageNodes(saved.id, selectedPayload)
            nodesExplicitlyWrittenRef.current = selectedPayload.length > 0
            await qc.invalidateQueries({ queryKey: ['package-nodes', saved.id] })
          }
          void qc.invalidateQueries({ queryKey: ['package-nodes'] })
        } catch (err) {
          throw new Error(`套餐主体已保存，但关联节点同步失败: ${extractErrMsg(err)}`)
        }
      }

      // Sync quick package auto rate-limit rule if enabled or previously existed
      if (rlEnabled || rlId !== null) {
        const rlPayload = {
          scope: 'package' as const,
          scope_id: saved.id,
          mode: rlMode,
          threshold_mbps: Number(rlThresholdMbps) || 200,
          sustain_seconds: Number(rlSustainSec) || 180,
          window_seconds: Number(rlWindowSec) || 600,
          burst_count: Number(rlBurstCount) || 3,
          limit_mbps: Number(rlLimitMbps) || 50,
          duration_seconds: Number(rlDurationSec) || 1800,
          cooldown_seconds: Number(rlCooldownSec) || 600,
          enabled: rlEnabled,
        }
        try {
          if (rlId !== null) {
            await updateRateLimitRule(rlId, rlPayload)
          } else if (rlEnabled) {
            const createdRule = await createRateLimitRule(rlPayload)
            setRlId(createdRule.id)
          }
          await qc.invalidateQueries({ queryKey: ['ratelimit-rules', 'package', saved.id] })
          void qc.invalidateQueries({ queryKey: ['ratelimit-rules'] })
        } catch (err) {
          throw new Error(`套餐主体与节点已保存，但自动限速规则保存失败: ${extractErrMsg(err)}`)
        }
      }
      return saved
    },
    onSuccess: (_, effectiveBindAllNodes) => {
      toast.success(
        pkg
          ? `套餐模板已更新（${effectiveBindAllNodes ? '关联全部节点' : '关联指定节点'}）`
          : `套餐模板已创建（${effectiveBindAllNodes ? '关联全部节点' : '关联指定节点'}）`
      )
      setConfirmAllNodesOpen(false)
      onOpenChange(false)
      void qc.invalidateQueries({ queryKey: ['package-nodes'] })
      void qc.invalidateQueries({ queryKey: ['ratelimit-rules'] })
      onSaved()
    },
    onError: (err) => {
      toast.error(extractErrMsg(err))
    },
  })

  const nodesState = derivePackageFormNodesState({
    open,
    pkg,
    initializedSession: initializedNodesSession,
    serversQuery,
    inboundsQuery,
    boundNodesQuery,
    isSaving: saveMutation.isPending,
  })

  const isNodesRetrying =
    (serversQuery.isError && serversQuery.isFetching) ||
    (inboundsQuery.isError && inboundsQuery.isFetching) ||
    (isEdit && boundNodesQuery.isError && boundNodesQuery.isFetching)

  const rlQueryHasError = isEdit && rlRulesQuery.isError
  const rlQueryReady =
    !isEdit || (rlInitializedSession === sessionKey && !rlQueryHasError)
  const isRlRetrying = isEdit && rlRulesQuery.isError && rlRulesQuery.isFetching
  const rlControlsDisabled = !rlQueryReady || saveMutation.isPending
  const dialogCanSave = nodesState.canSave && rlQueryReady

  useEffect(() => {
    if (!nodesState.sessionKey || nodesState.hasQueryError) {
      setNodeRows((prev) => (prev.length === 0 ? prev : []))
      setInitializedNodesSession((prev) => (prev === null ? prev : null))
      return
    }
    if (initializedNodesSession === nodesState.sessionKey) return
    if (!nodesState.canInitialize) {
      setNodeRows((prev) => (prev.length === 0 ? prev : []))
      setInitializedNodesSession((prev) => (prev === null ? prev : null))
      return
    }

    setNodeRows(
      buildEditablePackageNodeRows(
        isPkgBindAll,
        servers,
        allInbounds,
        isEdit ? boundNodes : EMPTY_BOUND_NODES
      )
    )
    setInitializedNodesSession(nodesState.sessionKey)
  }, [
    nodesState.sessionKey,
    nodesState.hasQueryError,
    nodesState.canInitialize,
    initializedNodesSession,
    isEdit,
    isPkgBindAll,
    servers,
    allInbounds,
    boundNodes,
  ])

  const selectedNodeCount = nodeRows.filter((r) => r.selected).length
  const enabledChains = forwardChains.filter((c) => c.enabled)

  const handleSaveClick = () => {
    if (!name.trim() || !dialogCanSave) return
    if (bindAllNodes) {
      saveMutation.mutate(true)
      return
    }
    if (selectedNodeCount === 0) {
      setConfirmAllNodesOpen(true)
      return
    }
    saveMutation.mutate(false)
  }

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className='max-h-[92vh] overflow-y-auto sm:max-w-3xl'>
          <DialogHeader>
            <DialogTitle>{pkg ? '编辑套餐模板' : '新建套餐模板'}</DialogTitle>
            <DialogDescription>
              配置配额计费、客户端专属模板、自动限速、转发入口链授权及关联入站节点。
            </DialogDescription>
          </DialogHeader>

          <div className='grid gap-4 sm:grid-cols-2'>
            <div className='space-y-1.5 sm:col-span-2'>
              <Label htmlFor='pkg-name'>套餐名称 *</Label>
              <Input
                id='pkg-name'
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder='例如: 轻量标准版 200G'
              />
            </div>
            <div className='space-y-1.5 sm:col-span-2'>
              <Label htmlFor='pkg-desc'>套餐描述</Label>
              <Textarea
                id='pkg-desc'
                rows={2}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label>流量配额 (GiB, 0=不限)</Label>
              <Input
                type='number'
                min={0}
                step='1'
                value={trafficGiB}
                onChange={(e) => setTrafficGiB(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label>计费方向</Label>
              <Select
                value={billingDirection}
                onValueChange={(v) => setBillingDirection(v as BillingDirection)}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='both'>双向计费 (上传+下载 ×2)</SelectItem>
                  <SelectItem value='down'>单向计费 (仅下行 ×1)</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label>有效天数 (0=永久)</Label>
              <Input
                type='number'
                min={0}
                value={durationDays}
                onChange={(e) => setDurationDays(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label>周期重置模式</Label>
              <Select value={resetMode} onValueChange={(v) => setResetMode(v as ResetMode)}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='bind_day'>按绑定日重置 (bind_day)</SelectItem>
                  <SelectItem value='fixed_day'>按每月固定日重置 (fixed_day)</SelectItem>
                  <SelectItem value='none'>不重置 (none)</SelectItem>
                </SelectContent>
              </Select>
            </div>
            {resetMode === 'fixed_day' && (
              <div className='space-y-1.5'>
                <Label>固定重置日 (1-28)</Label>
                <Input
                  type='number'
                  min={1}
                  max={28}
                  value={resetDay}
                  onChange={(e) => setResetDay(e.target.value)}
                />
              </div>
            )}
            <div className='space-y-1.5'>
              <Label>默认限速 (Mbps, 0=不限)</Label>
              <Input
                type='number'
                min={0}
                value={speedLimitMbps}
                onChange={(e) => setSpeedLimitMbps(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label>设备数上限 (0=不限)</Label>
              <Input
                type='number'
                min={0}
                value={deviceLimit}
                onChange={(e) => setDeviceLimit(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label>同时在线 IP 上限 (0=不限)</Label>
              <Input
                type='number'
                min={0}
                value={onlineIPLimit}
                onChange={(e) => setOnlineIPLimit(e.target.value)}
              />
            </div>
            <div className='space-y-1.5'>
              <Label>IP 超限处理策略</Label>
              <Select
                value={ipExceedAction}
                onValueChange={(v) => setIpExceedAction(v as IPExceedAction)}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='reject'>拒绝新连接 (reject)</SelectItem>
                  <SelectItem value='kick_oldest'>踢出最早连接 (kick_oldest)</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label>到期/耗尽降级备用套餐</Label>
              <Select value={fallbackPkgId} onValueChange={setFallbackPkgId}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value='none'>不降级（直接停用）</SelectItem>
                  {allPackages
                    .filter((p) => p.id !== pkg?.id)
                    .map((p) => (
                      <SelectItem key={p.id} value={String(p.id)}>
                        {p.name}
                      </SelectItem>
                    ))}
                </SelectContent>
              </Select>
            </div>
            <div className='space-y-1.5'>
              <Label>排序号</Label>
              <Input
                type='number'
                value={sortOrder}
                onChange={(e) => setSortOrder(e.target.value)}
              />
            </div>
          </div>

          {/* Phase 3: Billing & Renewal Flags */}
          <div className='grid gap-3 rounded-md border p-3 sm:grid-cols-3'>
            <div className='flex items-center justify-between gap-2'>
              <div>
                <Label htmlFor='pkg-bill-landing' className='text-sm'>
                  落地/分流计费
                </Label>
                <p className='text-muted-foreground text-[11px]'>
                  统计落地节点与多跳下游出站流量（关闭时仅计入口）
                </p>
              </div>
              <Switch
                id='pkg-bill-landing'
                checked={billLandingNodes}
                onCheckedChange={setBillLandingNodes}
              />
            </div>
            <div className='flex items-center justify-between gap-2'>
              <div>
                <Label htmlFor='pkg-natural-day' className='text-sm'>
                  自然日续期
                </Label>
                <p className='text-muted-foreground text-[11px]'>按自然日 00:00 对齐</p>
              </div>
              <Switch
                id='pkg-natural-day'
                checked={naturalDayRenew}
                onCheckedChange={setNaturalDayRenew}
              />
            </div>
            <div className='flex items-center justify-between gap-2'>
              <Label htmlFor='pkg-enabled' className='text-sm'>
                启用此套餐模板
              </Label>
              <Switch id='pkg-enabled' checked={enabled} onCheckedChange={setEnabled} />
            </div>
          </div>

          {/* Phase 3: Per-client exclusive subscription templates */}
          <div className='space-y-2.5 rounded-md border p-3'>
            <div>
              <Label className='text-sm font-medium'>按客户端类型指定专属订阅模板</Label>
              <p className='text-muted-foreground text-xs'>
                留空时自动回退用户默认模板或系统默认 V3 模板
              </p>
            </div>
            <div className='grid gap-2.5 sm:grid-cols-2 lg:grid-cols-3'>
              {CLIENT_TEMPLATE_FIELDS.map((ct) => (
                <div key={ct.key} className='space-y-1'>
                  <Label className='text-xs'>{ct.label}</Label>
                  <Select
                    value={clientTemplates[ct.key] || '__default__'}
                    onValueChange={(v) =>
                      setClientTemplates((prev) => ({
                        ...prev,
                        [ct.key]: v === '__default__' ? '' : v,
                      }))
                    }
                  >
                    <SelectTrigger className='h-8 text-xs'>
                      <SelectValue placeholder='默认模板' />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='__default__'>跟随系统/用户默认</SelectItem>
                      {templates.map((t) => (
                        <SelectItem key={`${t.version}-${t.filename}`} value={t.filename}>
                          [{t.version.toUpperCase()}] {t.name}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              ))}
            </div>
          </div>

          {/* Phase 3: Quick Auto Rate-Limit Rule */}
          <div className='space-y-2.5 rounded-md border p-3'>
            <div className='flex items-center justify-between'>
              <div>
                <Label htmlFor='pkg-rl-enabled' className='text-sm font-medium'>
                  套餐级自动限速规则 (SpeedMonitor)
                </Label>
                <p className='text-muted-foreground text-xs'>
                  支持 sustained 持续超速或 burst 突发超速自动临时降速
                </p>
              </div>
              <Switch
                id='pkg-rl-enabled'
                checked={rlEnabled}
                disabled={rlControlsDisabled}
                onCheckedChange={setRlEnabled}
              />
            </div>
            {rlQueryHasError ? (
              <div
                role='alert'
                className='border-destructive/50 bg-destructive/10 text-destructive flex flex-wrap items-center justify-between gap-3 rounded-md border px-3 py-2.5 text-sm'
              >
                <div className='flex items-start gap-2'>
                  <AlertCircle className='mt-0.5 size-4 shrink-0' />
                  <div className='space-y-0.5'>
                    <div className='font-medium'>加载套餐自动限速规则失败，已禁止保存以防重复创建规则</div>
                    <div className='text-xs opacity-90'>{extractErrMsg(rlRulesQuery.error)}</div>
                  </div>
                </div>
                <Button
                  type='button'
                  size='sm'
                  variant='outline'
                  disabled={isRlRetrying}
                  onClick={() => void rlRulesQuery.refetch()}
                >
                  <RefreshCw className={`mr-1.5 size-3.5 ${isRlRetrying ? 'animate-spin' : ''}`} />
                  {isRlRetrying ? '重试中...' : '重试加载'}
                </Button>
              </div>
            ) : !rlQueryReady ? (
              <div className='text-muted-foreground flex items-center justify-center gap-2 rounded border border-dashed py-3 text-xs'>
                <Loader2 className='size-4 animate-spin' />
                正在加载套餐自动限速规则...
              </div>
            ) : rlEnabled && (
              <div className='grid gap-2.5 pt-1 sm:grid-cols-3'>
                <div className='space-y-1'>
                  <Label className='text-xs'>检测模式</Label>
                  <Select
                    value={rlMode}
                    disabled={rlControlsDisabled}
                    onValueChange={(v) => setRlMode(v as RateLimitMode)}
                  >
                    <SelectTrigger className='h-8 text-xs'>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value='sustained'>持续超速 (sustained)</SelectItem>
                      <SelectItem value='burst'>突发超速 (burst)</SelectItem>
                    </SelectContent>
                  </Select>
                </div>
                <div className='space-y-1'>
                  <Label className='text-xs'>触发阈值 (Mbps)</Label>
                  <Input
                    type='number'
                    disabled={rlControlsDisabled}
                    value={rlThresholdMbps}
                    onChange={(e) => setRlThresholdMbps(e.target.value)}
                    className='h-8 text-xs'
                  />
                </div>
                {rlMode === 'sustained' ? (
                  <div className='space-y-1'>
                    <Label className='text-xs'>持续秒数</Label>
                    <Input
                      type='number'
                      disabled={rlControlsDisabled}
                      value={rlSustainSec}
                      onChange={(e) => setRlSustainSec(e.target.value)}
                      className='h-8 text-xs'
                    />
                  </div>
                ) : (
                  <>
                    <div className='space-y-1'>
                      <Label className='text-xs'>窗口秒数</Label>
                      <Input
                        type='number'
                        disabled={rlControlsDisabled}
                        value={rlWindowSec}
                        onChange={(e) => setRlWindowSec(e.target.value)}
                        className='h-8 text-xs'
                      />
                    </div>
                    <div className='space-y-1'>
                      <Label className='text-xs'>突发次数</Label>
                      <Input
                        type='number'
                        disabled={rlControlsDisabled}
                        value={rlBurstCount}
                        onChange={(e) => setRlBurstCount(e.target.value)}
                        className='h-8 text-xs'
                      />
                    </div>
                  </>
                )}
                <div className='space-y-1'>
                  <Label className='text-xs'>临时限速 (Mbps)</Label>
                  <Input
                    type='number'
                    disabled={rlControlsDisabled}
                    value={rlLimitMbps}
                    onChange={(e) => setRlLimitMbps(e.target.value)}
                    className='h-8 text-xs'
                  />
                </div>
                <div className='space-y-1'>
                  <Label className='text-xs'>惩罚时长 (秒)</Label>
                  <Input
                    type='number'
                    disabled={rlControlsDisabled}
                    value={rlDurationSec}
                    onChange={(e) => setRlDurationSec(e.target.value)}
                    className='h-8 text-xs'
                  />
                </div>
                <div className='space-y-1'>
                  <Label className='text-xs'>冷却时长 (秒)</Label>
                  <Input
                    type='number'
                    disabled={rlControlsDisabled}
                    value={rlCooldownSec}
                    onChange={(e) => setRlCooldownSec(e.target.value)}
                    className='h-8 text-xs'
                  />
                </div>
              </div>
            )}
          </div>

          {/* Routed exit & Self-forward + allowed chains */}
          <div className='space-y-3 rounded-md border p-3'>
            <div className='grid gap-3 sm:grid-cols-2'>
              <div className='flex items-center justify-between'>
                <Label htmlFor='pkg-routed-exit'>允许自助路由出站</Label>
                <Switch
                  id='pkg-routed-exit'
                  checked={allowRoutedExit}
                  onCheckedChange={setAllowRoutedExit}
                />
              </div>
              <div className='space-y-1'>
                <Label className='text-xs'>最大路由出站数</Label>
                <Input
                  type='number'
                  min={0}
                  disabled={!allowRoutedExit}
                  value={maxRoutedExits}
                  onChange={(e) => setMaxRoutedExits(e.target.value)}
                  className='h-8 text-xs'
                />
              </div>
              <div className='flex items-center justify-between'>
                <Label htmlFor='pkg-self-fwd'>允许自助端口转发</Label>
                <Switch
                  id='pkg-self-fwd'
                  checked={allowSelfForward}
                  onCheckedChange={setAllowSelfForward}
                />
              </div>
              <div className='flex gap-2'>
                <div className='flex-1 space-y-1'>
                  <Label className='text-xs'>转发条数上限</Label>
                  <Input
                    type='number'
                    min={0}
                    disabled={!allowSelfForward}
                    value={maxForwardRules}
                    onChange={(e) => setMaxForwardRules(e.target.value)}
                    className='h-8 text-xs'
                  />
                </div>
                <div className='w-28 space-y-1'>
                  <Label className='text-xs'>转发倍率</Label>
                  <Input
                    type='number'
                    step='0.1'
                    min={0.1}
                    disabled={!allowSelfForward}
                    value={forwardMultiplier}
                    onChange={(e) => setForwardMultiplier(e.target.value)}
                    className='h-8 text-xs'
                  />
                </div>
              </div>
            </div>

            {allowSelfForward && (
              <div className='space-y-1.5 border-t pt-2.5'>
                <Label className='text-xs font-medium'>
                  授权可用转发入口链 ({allowedChains.length}/{enabledChains.length})
                </Label>
                {enabledChains.length === 0 ? (
                  <p className='text-muted-foreground text-xs'>暂无已启用的转发链。</p>
                ) : (
                  <div className='grid gap-1.5 sm:grid-cols-2'>
                    {enabledChains.map((ch) => {
                      const checked = allowedChains.includes(ch.id)
                      return (
                        <label
                          key={ch.id}
                          className='hover:bg-accent/40 flex cursor-pointer items-center gap-2 rounded border px-2.5 py-1.5 text-xs'
                        >
                          <Checkbox
                            checked={checked}
                            onCheckedChange={(v) =>
                              setAllowedChains((prev) =>
                                v ? [...prev, ch.id] : prev.filter((id) => id !== ch.id)
                              )
                            }
                          />
                          <span className='truncate font-medium'>{ch.name}</span>
                          {ch.entry_domain && (
                            <span className='text-muted-foreground truncate font-mono text-[10px]'>
                              {ch.entry_domain}
                            </span>
                          )}
                        </label>
                      )
                    })}
                  </div>
                )}
              </div>
            )}
          </div>

          {/* Phase 3: Same-dialog associated managed inbound nodes */}
          <PackageFormNodesSection
            bindAllNodes={bindAllNodes}
            nodesState={nodesState}
            nodeRows={nodeRows}
            isSaving={saveMutation.isPending}
            isRetrying={isNodesRetrying}
            onRetry={() => {
              void refetchFailedPackageNodeQueries(
                isEdit
                  ? { serversQuery, inboundsQuery, boundNodesQuery }
                  : { serversQuery, inboundsQuery }
              )
            }}
            onToggleBindAll={(checked) => {
              if (!nodesState.isReady || saveMutation.isPending) return
              setBindAllNodes(checked)
              setNodesDirty(true)
            }}
            onSelectAll={() => {
              if (!nodesState.isReady || saveMutation.isPending) return
              setNodeRows((prev) =>
                prev.map((r) => ({
                  ...r,
                  selected: true,
                  enabled: isPkgBindAll ? true : r.enabled,
                }))
              )
              setNodesDirty(true)
            }}
            onClearAll={() => {
              if (!nodesState.isReady || saveMutation.isPending) return
              setNodeRows((prev) => prev.map((r) => ({ ...r, selected: false })))
              setNodesDirty(true)
            }}
            onToggleRow={(inboundId, checked) => {
              if (!nodesState.isReady || saveMutation.isPending) return
              setNodeRows((prev) =>
                togglePackageNodeRow(prev, inboundId, checked, isPkgBindAll)
              )
              setNodesDirty(true)
            }}
            onUpdateMultiplier={(inboundId, value) => {
              if (!nodesState.isReady || saveMutation.isPending) return
              setNodeRows((prev) =>
                prev.map((item) =>
                  item.inbound_id === inboundId
                    ? { ...item, multiplier_override: value }
                    : item
                )
              )
              setNodesDirty(true)
            }}
          />

          <PackageFormFooter
            name={name}
            canSave={dialogCanSave}
            isSaving={saveMutation.isPending}
            onClose={() => onOpenChange(false)}
            onSave={handleSaveClick}
          />
        </DialogContent>
      </Dialog>

      {/* Confirm binding ALL nodes when none checked */}
      <AlertDialog open={confirmAllNodesOpen} onOpenChange={setConfirmAllNodesOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle className='flex items-center gap-2'>
              <AlertTriangle className='size-5 text-amber-500' />
              确认关联全部节点
            </AlertDialogTitle>
            <AlertDialogDescription>
              未勾选特定节点将默认关联【全部节点】（含后续新增入站），确认继续吗？
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>返回勾选</AlertDialogCancel>
            <AlertDialogAction
              disabled={!dialogCanSave}
              onClick={() => {
                if (!dialogCanSave) return
                setBindAllNodes(true)
                setNodesDirty(true)
                setConfirmAllNodesOpen(false)
                saveMutation.mutate(true)
              }}
            >
              确认继续（全部节点）
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
