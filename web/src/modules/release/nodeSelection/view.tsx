import { Segmented } from '@/kit'
import { useSearchParams } from '@/lib/router'
import { msg } from '@/i18n'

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
    <Segmented
      size="sm"
      value={hex ? 'hex' : 'table'}
      onChange={(v) => update('view', v === 'hex' ? 'hex' : '')}
      options={[
        { value: 'table', label: msg.assets.hosts.viewTable },
        { value: 'hex', label: msg.assets.hosts.viewHex },
      ]}
    />
  )
  return { hex, hidden, toggle, switcher }
}
