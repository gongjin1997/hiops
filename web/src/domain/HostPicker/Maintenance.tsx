import { msg } from '@/i18n'
import { Notice } from '@/kit'

const T = msg.assets.hostPicker

export function maintenanceNames(
  rows: { id: string; name: string; maintenance?: boolean }[] | undefined,
  ids: string[] = [],
) {
  const selected = new Set(ids)
  return (rows ?? [])
    .filter((row) => row.maintenance && selected.has(row.id))
    .map((row) => row.name)
}

export function MaintenanceNotice({ names }: { names: string[] }) {
  if (!names.length) return null
  return (
    <Notice type="warning">
      {T.maintenanceNotice(names.slice(0, 3).join(msg.common.listSep), names.length)}
    </Notice>
  )
}
