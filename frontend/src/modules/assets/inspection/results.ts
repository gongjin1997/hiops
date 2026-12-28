import { msg } from '@/i18n'
import type { Row } from './useInspection'

const I = msg.assets.nodes.inspection

export const GROUPS = ['ok', 'offline', 'access', 'file'] as const
export type Group = (typeof GROUPS)[number]

/** 一台主机归在哪类；没查完、文件没核对上的不归类，不能当成正常。 */
export function groupOf({ outcome, file }: Row): Group | undefined {
  switch (outcome) {
    case 'online':
      if (file === 'unchecked') return undefined
      return file && file !== 'match' ? 'file' : 'ok'
    case 'offline':
      return 'offline'
    case 'none':
    case 'disabled':
    case 'gone':
      return 'access'
  }
}

/** 这台主机接下来怎么办；正常的没有。 */
export function tip(row: Row): string | undefined {
  if (row.reason) return row.reason
  if (row.outcome === 'online') return row.file && row.file !== 'match' ? I.tips.file : undefined
  return row.outcome in I.tips ? I.tips[row.outcome as keyof typeof I.tips] : undefined
}
