import { Boxes, History, ListVideo, Rocket, Server, Settings, type LucideIcon } from 'lucide-react'

/** 菜单里用到的图标。新增菜单时在这里加一行 */
const iconMap: Record<string, LucideIcon> = {
  boxes: Boxes,
  history: History,
  jobs: ListVideo,
  rocket: Rocket,
  server: Server,
  settings: Settings,
}

export function Icon({ name, className }: { name?: string; className?: string }) {
  if (!name) return null
  const C = iconMap[name]
  return C ? <C className={className} /> : null
}
