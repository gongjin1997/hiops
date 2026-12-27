import { useLayoutEffect, useRef } from 'react'
import { useLocation, useNavigate, type Location } from '@/lib/router'
import type { CheckDefinition } from '../api'

// Never offer an operation against an ambiguous ID, even if only one copy
// matches the current page or the visible filters.
export function indexChecks(env: string, items?: CheckDefinition[]) {
  const byId = new Map<string, CheckDefinition | null>()
  for (const row of Array.isArray(items) ? items : []) {
    if (typeof row?.id !== 'string' || !row.id.trim()) continue
    if (byId.has(row.id)) byId.set(row.id, null)
    else if (
      (row.projectId === undefined || row.projectId === env) &&
      typeof row.name === 'string' &&
      row.name.trim()
    ) {
      byId.set(row.id, row)
    }
  }
  return { byId, rows: Array.from(byId.values()).filter((row) => row !== null) }
}

export function checkSelection(search: string) {
  const values = new URLSearchParams(search).getAll('check')
  if (!values.length) return null
  const [id] = values
  return values.length === 1 && id.trim() && !/[\0\r\n]/.test(id) ? id : ''
}

export function checkHref(location: Location, id?: string) {
  const next = new URLSearchParams(location.search)
  if (id === undefined) next.delete('check')
  else next.set('check', id)
  const qs = next.toString()
  return location.pathname + (qs ? '?' + qs : '') + location.hash
}

export function useCheckLink() {
  const location = useLocation()
  const navigate = useNavigate()
  const id = checkSelection(location.search)
  const open = id !== null
  const card = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLElement | null>(null)
  useLayoutEffect(() => {
    if (open) {
      const el = document.activeElement
      trigger.current = el instanceof HTMLElement && card.current?.contains(el) ? el : card.current
    } else if (trigger.current) {
      const back = trigger.current.isConnected ? trigger.current : card.current
      trigger.current = null
      back?.focus({ preventScroll: true })
    }
  }, [open])
  return {
    id,
    card,
    open,
    href: (value: string) => checkHref(location, value),
    close: () => void navigate(checkHref(location), { replace: true, state: location.state }),
  }
}
