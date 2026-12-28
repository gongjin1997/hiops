import {
  Archive,
  CircleGauge,
  Clock,
  CodeXml,
  Crosshair,
  FileText,
  Filter,
  FlaskConical,
  Globe,
  HardDrive,
  KeyRound,
  Layers,
  type LucideIcon,
  MapPin,
  Network,
  Rocket,
  Settings2,
  ShieldCheck,
  SlidersHorizontal,
  TrendingUp,
  Undo2,
  Upload,
  Warehouse,
} from 'lucide-react'
import type { Hue } from './index'

/**
 * 主题字典：表单的一节、一张选项卡片在说什么，配固定的图标和颜色。
 * 和对象种类分开：这里说的是“这一块填什么”，不是某个对象。
 */
const topics = {
  basic: { icon: FileText, hue: 'blue' },
  target: { icon: Crosshair, hue: 'teal' },
  belong: { icon: Network, hue: 'slate' },
  params: { icon: SlidersHorizontal, hue: 'olive' },
  condition: { icon: Filter, hue: 'plum' },
  limit: { icon: CircleGauge, hue: 'ochre' },
  auth: { icon: KeyRound, hue: 'violet' },
  schedule: { icon: Clock, hue: 'plum' },
  script: { icon: CodeXml, hue: 'teal' },
  versions: { icon: Layers, hue: 'violet' },
  more: { icon: Settings2, hue: 'moss' },
  upload: { icon: Upload, hue: 'blue' },
  repository: { icon: Warehouse, hue: 'ochre' },
  // 平台设置和账号安全
  storage: { icon: HardDrive, hue: 'teal' },
  outbound: { icon: Globe, hue: 'blue' },
  mfa: { icon: ShieldCheck, hue: 'teal' },
  site: { icon: MapPin, hue: 'blue' },
  retention: { icon: Archive, hue: 'olive' },
  // 交付场景，颜色和分类标签里的一样
  deploy: { icon: Rocket, hue: 'blue' },
  upgrade: { icon: TrendingUp, hue: 'violet' },
  scaleOut: { icon: Layers, hue: 'teal' },
  dialingTest: { icon: FlaskConical, hue: 'olive' },
  rollback: { icon: Undo2, hue: 'ochre' },
} satisfies Record<string, { icon: LucideIcon; hue: Hue }>

export type Topic = keyof typeof topics

export const topicOf = (topic: Topic): { icon: LucideIcon; hue: Hue } => topics[topic]
