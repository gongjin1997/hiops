import { useMemo } from 'react'
import {
  HexGrid,
  HexLegend,
  hexSizeFor,
  type HexGroup,
  type HexGridProps,
} from '@/domain/Hex/HexGrid'
import { msg } from '@/i18n'
import { Button } from '@/kit'
import { labelOf } from '@/lib/status'
import type { PrecheckItem } from '../api'
import type { PlanRow } from '../util'

const status = msg.status.check
const labels = {
  ...status,
  ok: status.passed,
  warn: status.warning,
  err: status.failed,
  idle: status.unchecked,
}
function state(value: string) {
  switch (value) {
    case 'passed':
      return 'ok'
    case 'failed':
    case 'error':
      return 'err'
    case 'warning':
      return 'warn'
    case 'waived':
    case 'skipped':
    case 'unconfigured':
    case 'pending':
    case 'running':
      return value
    default:
      return 'idle'
  }
}

// 执行阶段的豁免仍可能有真实检查结果。只读本项检查状态。
export function checkState(row: PlanRow) {
  return row.action === 'skip' || row.action === 'remove' ? 'idle' : state(row.checkStatus)
}

type Props = Pick<HexGridProps, 'ariaLabel' | 'selected' | 'onSelect' | 'onOpen'> & {
  items: (PlanRow | PrecheckItem)[]
  hidden: string[]
  onHidden: (values: string[]) => void
}

// 预检按检查类别看，调测按服务看。只有切换到蜂窝才构建分组。
export function CheckGrid({ items, hidden, onHidden, ...grid }: Props) {
  const { groups, counts } = useMemo(() => {
    const map = new Map<string, HexGroup>()
    const counts: Record<string, number> = {}
    for (const it of items) {
      const pre = 'category' in it
      const key = pre ? it.category : it.serviceName
      const name = pre
        ? labelOf(msg.delivery.precheck.category, key, 'delivery.precheckCategory')
        : key
      const group = map.get(key) ?? { key, name, items: [] }
      const st = pre ? state(it.status === 'pending' ? 'unchecked' : it.status) : checkState(it)
      group.items.push({
        id: it.id,
        state: st,
        name: pre ? it.targetHost || it.serviceName || it.checkName : it.target || it.serviceName,
        why: pre
          ? it.message
          : it.action === 'skip' || it.action === 'remove'
            ? it.actionLabel
            : labels[st],
      })
      counts[st] = (counts[st] ?? 0) + 1
      map.set(key, group)
    }
    return { groups: [...map.values()], counts }
  }, [items])
  const common = { mode: 'check' as const, labels, hidden }
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <HexLegend
          {...common}
          counts={counts}
          states={Object.keys(counts)}
          onToggle={(key) =>
            onHidden(hidden.includes(key) ? hidden.filter((x) => x !== key) : [...hidden, key])
          }
        />
        {!!grid.selected?.size && (
          <Button variant="outline" size="sm" onClick={() => grid.onSelect?.(new Set())}>
            {msg.common.clearSelection} ({grid.selected.size})
          </Button>
        )}
      </div>
      <HexGrid
        {...common}
        {...grid}
        groups={groups}
        size={hexSizeFor(items.length)}
        unit={msg.common.defaultUnit}
        hint={grid.onSelect ? msg.common.hexHint : undefined}
      />
      <span className="text-13 text-muted-foreground">
        {msg.common.total(String(items.length))}
      </span>
    </div>
  )
}
