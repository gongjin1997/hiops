// 对象种类字典：平台里的每种对象有固定的图标、颜色和名称，在哪一页都一样。
// 页面写 <KindIcon kind="host" />、<KindTag kind="agent" />，不自己选图标和颜色（DESIGN.md「分类色」）。
import {
  Activity,
  Bot,
  Boxes,
  Building2,
  CircleDashed,
  Filter,
  Globe2,
  Layers,
  type LucideIcon,
  Network,
  Package,
  Server,
  Shapes,
  Shield,
  Unplug,
} from 'lucide-react'
import { msg } from '@/i18n'

export { type Category, hueOf } from './category'
export { type Topic, topicOf } from './topic'

/** 分类色。红、黄、绿、主色留给状态和主操作，这里没有。 */
export type Hue = 'blue' | 'ochre' | 'plum' | 'teal' | 'violet' | 'olive' | 'moss' | 'slate'

/** hue 不写就是中性灰 */
interface KindInfo {
  icon: LucideIcon
  hue?: Hue
}

const kinds = {
  host: { icon: Server, hue: 'blue' },
  // hiops-agent
  agent: { icon: Bot, hue: 'teal' },
  none: { icon: Unplug },
  // 业务拓扑的三级
  business: { icon: Building2, hue: 'slate' },
  set: { icon: Layers, hue: 'plum' },
  module: { icon: Boxes, hue: 'teal' },
  // 资源分组
  enterprise: { icon: Building2, hue: 'slate' },
  region: { icon: Globe2, hue: 'ochre' },
  zone: { icon: Shield, hue: 'moss' },
  // 定义
  process: { icon: Activity, hue: 'olive' },
  group: { icon: Filter, hue: 'plum' },
  model: { icon: Shapes, hue: 'violet' },
  service: { icon: Package, hue: 'ochre' },
  link: { icon: Network, hue: 'slate' },
  other: { icon: CircleDashed },
} satisfies Record<string, KindInfo>

export type Kind = keyof typeof kinds

export const kindOf = (kind: Kind): KindInfo & { label: string } => ({
  ...kinds[kind],
  label: msg.kinds[kind],
})
