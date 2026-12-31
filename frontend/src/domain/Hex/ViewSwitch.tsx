import { Hexagon, List } from 'lucide-react'
import { msg } from '@/i18n'
import { Segmented } from '@/kit'

/** 表格和蜂窝两种看法的开关，全站一个样：两个图标，悬停写名字。 */
export function ViewSwitch({ hex, onChange }: { hex: boolean; onChange: (hex: boolean) => void }) {
  const H = msg.assets.hosts
  return (
    <Segmented
      size="sm"
      aria-label={H.view}
      value={hex ? 'hex' : 'table'}
      onChange={(v) => onChange(v === 'hex')}
      options={[
        { value: 'table', icon: <List aria-hidden />, iconOnly: true, label: H.viewTable },
        { value: 'hex', icon: <Hexagon aria-hidden />, iconOnly: true, label: H.viewHex },
      ]}
    />
  )
}
