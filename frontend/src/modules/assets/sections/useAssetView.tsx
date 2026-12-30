import { Hexagon, List } from 'lucide-react'
import { msg } from '@/i18n'
import { Segmented } from '@/kit'
import { useSearchParams } from '@/lib/router'

const H = msg.assets.hosts
const views = [
  {
    value: 'table',
    icon: <List aria-hidden />,
    label: <span className="sr-only">{H.viewTable}</span>,
  },
  {
    value: 'hex',
    icon: <Hexagon aria-hidden />,
    label: <span className="sr-only">{H.viewHex}</span>,
  },
]

// 暂不可用时保留地址中的选择，恢复后回到原视图。
export function useAssetView(available = true) {
  const [params, setParams] = useSearchParams()
  const hex = available && params.get('view') === 'hex'
  const tools = available && (
    <Segmented
      size="sm"
      aria-label={H.view}
      value={hex ? 'hex' : 'table'}
      onChange={(view) => {
        const next = new URLSearchParams(params)
        if (view === 'hex') next.set('view', view)
        else next.delete('view')
        setParams(next, { replace: true })
      }}
      options={views}
    />
  )
  return { hex, tools }
}
