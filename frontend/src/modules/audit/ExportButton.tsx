import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Button, Tooltip } from '@/kit'
import { Download } from 'lucide-react'
import { isApiError } from '@/lib/request/errors'
import type { Query } from '@/lib/request/client'
import { current, type Scope } from './api'
import { collect, download } from './export'
import L from './messages.json'

type Props = {
  scope: Scope
  query: Query
  first?: string
  setStatus: (text: string) => void
  saved: (text: string) => void
  revoke: () => void
  disabled: boolean
}

export function ExportButton({ scope, query, first, setStatus, saved, revoke, disabled }: Props) {
  const client = useQueryClient()
  const request = useRef<AbortController | null>(null)
  const [busy, setBusy] = useState(false)
  useLayoutEffect(
    () => () => {
      request.current?.abort()
      request.current = null
    },
    [],
  )
  const run = async () => {
    if (request.current || disabled || !first || !current(client, scope)) return
    const work = new AbortController()
    request.current = work
    const active = () => request.current === work && !work.signal.aborted && current(client, scope)
    setBusy(true)
    setStatus(L.progress.replace('{n}', '0'))
    try {
      const result = await collect(
        client,
        scope,
        query,
        work.signal,
        (n) => {
          if (active()) setStatus(L.progress.replace('{n}', String(n)))
        },
        first,
      )
      if (!active()) return
      download(result.csv)
      saved(L.saved.replace('{n}', String(result.count)))
    } catch (error) {
      if (!active()) return
      if (
        (isApiError(error) && [401, 403, 404].includes(error.status)) ||
        (error instanceof Error && error.message === L.denied)
      )
        revoke()
      else setStatus(L.failed)
    } finally {
      if (request.current === work) {
        request.current = null
        setBusy(false)
      }
    }
  }
  if (busy)
    return (
      <Button
        variant="outline"
        onClick={() => {
          request.current?.abort()
          request.current = null
          setBusy(false)
          setStatus(L.cancelled)
        }}
      >
        {L.cancel}
      </Button>
    )
  return (
    <Tooltip content={L.exportHint}>
      <Button variant="outline" disabled={disabled || !first} onClick={() => void run()}>
        <Download aria-hidden />
        {L.export}
      </Button>
    </Tooltip>
  )
}
