import { Columns3Cog, GripVertical, Rows3 } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { Checkbox, RadioGroup } from '../controls/toggles'
import { IconButton } from '../display/icon-button'
import { columnLabel, type ResolvedColumns } from './columns'
import { DENSITIES, type Density } from './prefs'

const DENSITY_LABEL: Record<Density, string> = {
  compact: msg.common.densityCompact,
  default: msg.common.densityStandard,
  loose: msg.common.densityLoose,
}

/** 行高：紧凑、标准、宽松，选了立即生效。 */
export function DensityMenu({
  value,
  onChange,
}: {
  value: Density
  onChange: (d: Density) => void
}) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <IconButton label={msg.common.rowHeight} icon={<Rows3 aria-hidden />} />
      </PopoverTrigger>
      <PopoverContent align="end" className="w-36 p-3">
        <RadioGroup
          vertical
          aria-label={msg.common.rowHeight}
          value={value}
          onChange={onChange}
          options={DENSITIES.map((d) => ({ value: d, label: DENSITY_LABEL[d] }))}
        />
      </PopoverContent>
    </Popover>
  )
}

/** 列设置：勾选要显示的列；拖动或按 Alt+↑/↓ 调整顺序。 */
export function ColumnMenu<T>({
  resolved,
  onToggle,
  onMove,
  onReset,
}: {
  resolved: ResolvedColumns<T>
  onToggle: (key: string, shown: boolean) => void
  onMove: (order: string[]) => void
  onReset: () => void
}) {
  const [dragging, setDragging] = React.useState<string>()
  const hint = React.useId()
  const movable = resolved.ordered.filter((c) => resolved.adjustable(c.key))
  const order = movable.map((c) => c.key)
  const shown = movable.filter((c) => resolved.isVisible(c.key)).length
  const move = (key: string, to: number) => {
    const from = order.indexOf(key)
    if (from < 0 || to < 0 || to >= order.length || from === to) return
    const next = [...order]
    next.splice(from, 1)
    next.splice(to, 0, key)
    onMove(next)
  }
  return (
    <Popover>
      <PopoverTrigger asChild>
        <IconButton label={msg.common.columnSettings} icon={<Columns3Cog aria-hidden />} />
      </PopoverTrigger>
      <PopoverContent align="end" className="flex max-h-[70vh] w-64 flex-col p-0">
        <div className="flex items-center justify-between gap-2 border-b px-3 py-2 text-13">
          <span className="tabular-nums text-muted-foreground">
            {msg.common.columnsShown(shown, movable.length)}
          </span>
          <Button variant="link" onClick={onReset} className="text-13">
            {msg.common.restoreDefault}
          </Button>
        </div>
        <ul
          aria-label={msg.common.columnSettings}
          aria-describedby={hint}
          className="min-h-0 flex-1 overflow-auto p-1.5"
        >
          {resolved.ordered.map((c) => {
            const can = resolved.adjustable(c.key)
            return (
              <li
                key={c.key}
                draggable={can}
                onDragStart={(e) => {
                  if (!can) return
                  e.dataTransfer.effectAllowed = 'move'
                  setDragging(c.key)
                }}
                onDragOver={(e) => can && dragging && e.preventDefault()}
                onDrop={(e) => {
                  e.preventDefault()
                  if (can && dragging) move(dragging, order.indexOf(c.key))
                  setDragging(undefined)
                }}
                onDragEnd={() => setDragging(undefined)}
                onKeyDown={(e) => {
                  if (!can || !e.altKey || (e.key !== 'ArrowUp' && e.key !== 'ArrowDown')) return
                  e.preventDefault()
                  move(c.key, order.indexOf(c.key) + (e.key === 'ArrowUp' ? -1 : 1))
                }}
                className={cn(
                  'flex min-h-8 items-center gap-2 rounded px-1.5 hover:bg-accent/60',
                  dragging === c.key && 'opacity-50',
                )}
              >
                <GripVertical
                  aria-hidden
                  className={cn(
                    'size-3.5 shrink-0 text-muted-foreground',
                    can ? 'cursor-grab' : 'invisible',
                  )}
                />
                <Checkbox
                  checked={resolved.isVisible(c.key)}
                  disabled={!can}
                  onChange={(on) => onToggle(c.key, on)}
                  className="flex-1"
                >
                  {columnLabel(c)}
                </Checkbox>
                {!can && (
                  <span className="text-xs text-muted-foreground">{msg.common.columnFixed}</span>
                )}
              </li>
            )
          })}
        </ul>
        <p id={hint} className="border-t px-3 py-2 text-xs text-muted-foreground">
          {msg.common.columnMoveHint}
        </p>
      </PopoverContent>
    </Popover>
  )
}
