import { only, pageRows, printable, record, text } from '../scriptDetails/page'
import L from './messages.json'

const positions = ['step', 'command', 'check'] as const
type Kind = (typeof positions)[number]
export type Reference = {
  templateId: string
  templateName: string
  templateVersion: string
  kinds: Kind[]
}
export const rowKey = (r: Reference) => JSON.stringify([r.templateId, r.templateVersion])

function reference(raw: unknown): Reference {
  if (!record(raw) || !only(raw, ['templateId', 'templateName', 'templateVersion', 'kinds']))
    throw new Error(L.invalid)
  const { templateId, templateName, templateVersion, kinds } = raw
  if (
    !text(templateId) ||
    !printable(templateName) ||
    !text(templateVersion) ||
    templateVersion === '.' ||
    templateVersion === '..' ||
    Array.from(templateVersion).length > 64 ||
    /[\\/?#]/.test(templateVersion) ||
    !Array.isArray(kinds) ||
    !kinds.length ||
    kinds.length > positions.length
  )
    throw new Error(L.invalid)
  const known = positions.filter((k) => kinds.includes(k))
  if (known.length !== kinds.length || known.some((k, i) => kinds[i] !== k))
    throw new Error(L.invalid)
  return { templateId, templateName: templateName.trim(), templateVersion, kinds: known }
}

export function parsePage(raw: unknown, scriptId: string, history: string[]) {
  if (!record(raw) || raw.scriptId !== scriptId) throw new Error(L.changed)
  return pageRows(raw, [], history, reference, rowKey, L)
}
