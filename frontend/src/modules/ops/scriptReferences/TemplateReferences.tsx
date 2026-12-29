import { CopyText, type Column, Hint, Tag } from '@/kit'
import { msg } from '@/i18n'
import type { ScriptDetail } from '../scriptDetails/Details'
import { identity } from '../scriptDetails/page'
import { rowKey, parsePage, type Reference } from './references'
import L from './messages.json'

const C = msg.common
const columns: Column<Reference>[] = [
  {
    key: 'template',
    title: L.template,
    render: (_, r) => (
      <div className="flex flex-col gap-1">
        <strong>{r.templateName || C.empty}</strong>
        <Hint>{r.templateId}</Hint>
      </div>
    ),
  },
  { key: 'version', title: L.version, width: 116, dataIndex: 'templateVersion' },
  {
    key: 'kinds',
    title: L.kinds,
    width: 320,
    render: (_, r) => (
      <div className="flex flex-wrap items-center gap-1">
        {r.kinds.map((k) => (
          <Tag key={k}>{L[k]}</Tag>
        ))}
      </div>
    ),
  },
]

export const templateReferences = {
  path: 'template-references',
  permission: 'deploy.template:read',
  labels: L,
  columns,
  rowKey,
  select: identity,
  parse: (raw, script, history) => parsePage(raw, script.id, history),
  heading: (script) => (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <strong>{script.name}</strong>
      <div className="flex flex-wrap items-center gap-1">
        <Hint>{L.scriptId}</Hint>
        <CopyText value={script.id} />
      </div>
    </div>
  ),
} satisfies ScriptDetail<NonNullable<ReturnType<typeof identity>>, Reference>
