// 巡检一批批地发，一批最多 32 台。离开页面、停止都会丢掉还没回来的那一批。
import { useEffect, useRef, useState } from 'react'
import type { HostFinding, InspectFile, Inspection } from '@/api/schema'
import { envApi } from '@/lib/env'
import { errorText } from '@/lib/query/action'
import type { Host } from '@/lib/query/hosts'
import { api } from '@/lib/request/client'

const BATCH = 32

/** 服务端的结论，加上页面自己的进度：没轮到、检查中、这一批没有读到。 */
export type Outcome = HostFinding['status'] | 'pending' | 'working' | 'failed'

export interface Row {
  host: Host
  outcome: Outcome
  file?: HostFinding['fileStatus']
  reason?: string
  at?: string
}

export interface Run {
  file?: InspectFile
  rows: Row[]
  busy: boolean
  stopped?: boolean
  error?: string
}

const ended = (run: Run, extra: Partial<Run>): Run => ({
  ...run,
  busy: false,
  rows: run.rows.map((r) => (r.outcome === 'working' ? { host: r.host, outcome: 'failed' } : r)),
  ...extra,
})

export function useInspection(env: string) {
  const [run, setRun] = useState<Run>()
  const active = useRef<AbortController>(undefined)
  useEffect(() => () => active.current?.abort(), [])

  async function check(ids: string[], file?: InspectFile) {
    const { signal } = (active.current = new AbortController())
    const update = (change: (run: Run) => Run) => {
      if (!signal.aborted) setRun((run) => run && change(run))
    }
    try {
      for (let i = 0; i < ids.length && !signal.aborted; i += BATCH) {
        const hostIds = ids.slice(i, i + BATCH)
        update((run) => ({
          ...run,
          rows: run.rows.map((r) =>
            hostIds.includes(r.host.id) ? { host: r.host, outcome: 'working' } : r,
          ),
        }))
        const got = await api.post<Inspection>(
          envApi(env, '/nodes/inspect'),
          { hostIds, file },
          { signal },
        )
        const found = new Map(got.items.map((f) => [f.hostId, f]))
        update((run) => ({
          ...run,
          rows: run.rows.map((r) => {
            const f = found.get(r.host.id)
            return f
              ? {
                  host: r.host,
                  outcome: f.status,
                  file: f.fileStatus,
                  reason: f.reason,
                  at: got.inspectedAt,
                }
              : r
          }),
        }))
      }
      update((run) => ended(run, {}))
    } catch (error) {
      update((run) => ended(run, { error: errorText(error) }))
    }
  }

  return {
    run,
    start: (hosts: Host[], file?: InspectFile) => {
      setRun({ file, busy: true, rows: hosts.map((host) => ({ host, outcome: 'pending' })) })
      void check(
        hosts.map((h) => h.id),
        file,
      )
    },
    recheck: (id: string) => {
      setRun((run) => run && { ...run, busy: true, stopped: false, error: undefined })
      void check([id], run?.file)
    },
    stop: () => {
      active.current?.abort()
      setRun((run) => run && ended(run, { stopped: true }))
    },
  }
}
