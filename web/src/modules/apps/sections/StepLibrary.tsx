// 步骤库：按分类列出能加的步骤，上下键在各项之间移动。
import { useRef, type KeyboardEvent, type ReactNode } from 'react'

export interface LibraryItem {
  key: string
  label: ReactNode
  disabled?: boolean
  onClick?: () => void
}
export type LibraryEntry =
  LibraryItem | { type: 'group'; key: string; label: ReactNode; children: LibraryItem[] }

export function StepLibrary({ items }: { items: LibraryEntry[] }) {
  const root = useRef<HTMLDivElement>(null)
  const move = (e: KeyboardEvent) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
    const all = Array.from(
      root.current?.querySelectorAll<HTMLElement>(
        '[role="menuitem"]:not([aria-disabled="true"])',
      ) ?? [],
    )
    const at = all.indexOf(document.activeElement as HTMLElement)
    e.preventDefault()
    all[(at + (e.key === 'ArrowDown' ? 1 : -1) + all.length) % all.length]?.focus()
  }
  const row = (it: LibraryItem) => (
    <div
      key={it.key}
      role="menuitem"
      tabIndex={it.disabled ? -1 : 0}
      aria-disabled={it.disabled || undefined}
      className="cursor-pointer rounded-md px-2.5 py-1.5 text-sm transition-colors hover:bg-accent focus-visible:bg-accent focus-visible:outline-none aria-disabled:cursor-default aria-disabled:text-muted-foreground aria-disabled:hover:bg-transparent"
      onClick={() => !it.disabled && it.onClick?.()}
      onKeyDown={(e) => {
        if (e.target !== e.currentTarget || (e.key !== 'Enter' && e.key !== ' ')) return
        e.preventDefault()
        if (!it.disabled) it.onClick?.()
      }}
    >
      {it.label}
    </div>
  )
  return (
    <div
      ref={root}
      role="menu"
      className="max-h-[min(52vh,32rem)] overflow-y-auto break-words"
      onKeyDown={move}
    >
      {items.map((it) =>
        'children' in it ? (
          <div key={it.key} role="group">
            <div className="px-2.5 pb-1 pt-2 text-xs font-medium text-muted-foreground">
              {it.label}
            </div>
            {it.children.map(row)}
          </div>
        ) : (
          row(it)
        ),
      )}
    </div>
  )
}
