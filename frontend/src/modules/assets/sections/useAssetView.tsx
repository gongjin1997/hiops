import { ViewSwitch } from '@/domain/Hex/ViewSwitch'
import { useSearchParams } from '@/lib/router'

// 暂不可用时保留地址中的选择，恢复后回到原视图。
export function useAssetView(available = true) {
  const [params, setParams] = useSearchParams()
  const hex = available && params.get('view') === 'hex'
  const tools = available && (
    <ViewSwitch
      hex={hex}
      onChange={(on) => {
        const next = new URLSearchParams(params)
        if (on) next.set('view', 'hex')
        else next.delete('view')
        setParams(next, { replace: true })
      }}
    />
  )
  return { hex, tools }
}
