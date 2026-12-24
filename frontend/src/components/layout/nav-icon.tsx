import type { LucideIcon } from 'lucide-react'

interface NavIconProps {
  icon: LucideIcon
  to: string
  className?: string
}

export function NavIcon({ icon: Icon, className }: NavIconProps) {
  return <Icon className={className} />
}
