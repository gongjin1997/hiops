import { msg } from '@/i18n'
import V from '../versions/messages.json'
import type { useGroupVersions } from './requests'
import { Select } from '@/kit'

/** 运行组版本下拉；只有一个版本时不出现。 */
export function GroupVersionSelect({
  list,
  value,
  onChange,
}: {
  list: ReturnType<typeof useGroupVersions>
  value: string
  onChange: (version: string) => void
}) {
  const items = list.data?.items ?? []
  if (items.length < 2) return null
  return (
    <Select
      aria-label={msg.apps.templates.execVersion}
      className="min-w-[10rem] max-w-[14rem] tabular-nums"
      value={value}
      onChange={onChange}
      options={items.map((v) => ({
        value: v.version,
        label: v.version + (v.current ? ' · ' + V.current : ''),
      }))}
    />
  )
}
