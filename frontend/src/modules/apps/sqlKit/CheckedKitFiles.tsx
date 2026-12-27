import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { KitFiles, type KitSelection } from '../sections/StepCandidates'
import { currentSqlScope } from '../sqlFiles/candidates'
import M from '../stepMessages.json'
import { blocked, receipt } from './verify'
import L from './messages.json'
import { Notice } from '@/kit'

function failure(error: unknown) {
  if (!isApiError(error)) return L.failed
  switch (error.status) {
    case 400:
      switch (error.details.field) {
        case 'versionId':
          return L.version
        case 'relPath':
          return L.path
        case 'sha256':
          return L.digest
        default:
          return L.invalid
      }
    case 403:
      return L.denied
    case 404:
      return L.gone
    case 409:
      return L.changed
    default:
      return L.failed
  }
}

export function CheckedKitFiles({
  env,
  scope,
  selected,
  select,
}: {
  env: string
  scope: string
  selected?: KitSelection
  select: (choice?: KitSelection) => void
}) {
  const client = useQueryClient()
  const request = useRef<AbortController | null>(null)
  const [pending, setPending] = useState('')
  const [error, setError] = useState('')
  useLayoutEffect(() => () => request.current?.abort(), [])

  async function check(choice?: KitSelection) {
    request.current?.abort()
    select(undefined)
    setPending('')
    setError('')
    if (
      !choice ||
      !choice.version ||
      blocked(choice.item) ||
      currentSqlScope(client, env) !== scope
    )
      return
    const controller = new AbortController()
    request.current = controller
    const { signal } = controller
    const current = () => !signal.aborted && currentSqlScope(client, env) === scope
    const { relPath, sha256 } = choice.item
    setPending(relPath)
    try {
      // 每次点选单独核验，结果只用于本次确认，不进入查询缓存或模板配置。
      const result = await api.get<unknown>(envApi(env, '/deploy/sql-files/kitting-check'), {
        query: { versionId: choice.version, relPath, sha256 },
        signal,
        expectedStatus: 200,
        headers: { 'Cache-Control': 'no-store' },
        get skipAuthRedirect() {
          return !current()
        },
      })
      if (!current()) return
      const verified = receipt(result, choice)
      if (verified) select(verified)
      else setError(L.mismatch)
    } catch (e) {
      if (current()) setError(failure(e))
    } finally {
      if (current()) setPending('')
    }
  }

  return (
    <div className="flex flex-col gap-2">
      <KitFiles
        env={env}
        selected={selected}
        select={(v) => void check(v)}
        validation={{ scope, pending, blocked, note: L.note }}
      />
      {pending ? (
        <Notice>{L.waiting}</Notice>
      ) : error ? (
        <Notice type="error">{error}</Notice>
      ) : (
        selected && (
          <Notice>
            {L.checked} · {selected.item.relPath} · {selected.item.sizeBytes} {M.bytes}
          </Notice>
        )
      )}
    </div>
  )
}
