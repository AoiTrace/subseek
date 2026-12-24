import { ChevronDown, Plus, Sparkles, Upload } from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'

interface AddNodeMenuProps {
  onOpenInboundWizard: () => void
  onOpenManualImport: () => void
}

export function AddNodeMenu({
  onOpenInboundWizard,
  onOpenManualImport,
}: AddNodeMenuProps) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button size='sm'>
          <Plus className='mr-1 size-4' />
          添加节点
          <ChevronDown className='ml-1 size-3.5' />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align='end' className='w-64'>
        <DropdownMenuItem onClick={onOpenInboundWizard} className='flex-col items-start gap-0.5 py-2'>
          <div className='flex items-center font-medium'>
            <Sparkles className='text-primary mr-2 size-4' />
            创建受管 Xray 入站节点
          </div>
          <span className='text-muted-foreground pl-6 text-xs'>
            呼出三步入站向导，保存后自动同步进节点列表
          </span>
        </DropdownMenuItem>
        <DropdownMenuItem onClick={onOpenManualImport} className='flex-col items-start gap-0.5 py-2'>
          <div className='flex items-center font-medium'>
            <Upload className='mr-2 size-4' />
            导入外部 / 手动节点
          </div>
          <span className='text-muted-foreground pl-6 text-xs'>
            展开手动 URI / Clash YAML 或订阅链接导入面板
          </span>
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
