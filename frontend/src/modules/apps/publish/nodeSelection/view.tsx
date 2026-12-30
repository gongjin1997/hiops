import { ViewSwitch } from '@/domain/Hex/ViewSwitch'
import { useSearchParams } from '@/lib/router'

export function useGridView(available: boolean, labels: Record<string, string>) {
  const [params, setParams] = useSearchParams()
  const hex = available && params.get('view') === 'hex'
  const hidden = (params.get('hide') ?? '').split(',').filter((k) => Object.hasOwn(labels, k))
  const update = (key: string, value: string) =>
    setParams(
      (old) => {
        const next = new URLSearchParams(old)
        if (value) next.set(key, value)
        else next.delete(key)
        return next
      },
      { replace: true },
    )
  const toggle = (key: string) =>
    update(
      'hide',
      (hidden.includes(key) ? hidden.filter((k) => k !== key) : [...hidden, key]).join(','),
    )
  const switcher = available && (
    <ViewSwitch hex={hex} onChange={(on) => update('view', on ? 'hex' : '')} />
  )
  return { hex, hidden, toggle, switcher }
}
