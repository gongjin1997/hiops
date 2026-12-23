import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { runBatches } from './batches'
import { check, failure, invalidates, type FileCheck } from './requests'
import type { Access } from './useScope'
import type { Target } from './scope'
import type { Row } from './results'

type Run = {
  targets: Target[]
  file?: FileCheck
  rows: Row[]
  busy: boolean
  error?: string
  stopped?: boolean
}

function row(h: Target, outcome: Row['outcome'], plan?: FileCheck): Row {
  return { ...h, outcome, file: plan && h.master ? 'unchecked' : undefined }
}

function replace(rows: Row[], fresh: Row[]) {
  const results = new Map(fresh.map((item) => [item.id, item]))
  return rows.map((r) => results.get(r.id) ?? r)
}

function interrupted(run: Run, error?: string): Run {
  return {
    ...run,
    busy: false,
    error,
    stopped: !error,
    rows: run.rows.map((r) =>
      r.outcome === 'working' ? { ...r, outcome: error ? 'failed' : 'missing' } : r,
    ),
  }
}

export function useHostInspection({ env, allowed }: Access) {
  const active = useRef<AbortController | null>(null)
  const [run, setRun] = useState<Run>()
  const [error, setError] = useState<string>()
  useLayoutEffect(() => () => active.current?.abort(), [])

  async function execute(plan: Run, targets: Target[]) {
    if (!allowed() || active.current) return
    const controller = new AbortController()
    active.current = controller
    const current = () => !controller.signal.aborted && allowed()
    const context = { env, signal: controller.signal, current }
    const ready = targets.filter((h) => h.binding && !h.blocked)
    const { file } = plan
    setError(undefined)
    setRun({ ...plan, busy: true, stopped: false, error: undefined })
    try {
      // 文件检查只随 Salt 批次提交，服务端在同一次请求内核对应答、归属和文件。
      const groups = file
        ? [ready.filter((h) => !h.master), ready.filter((h) => h.master)]
        : [ready]
      for (const group of groups) {
        await runBatches(
          group,
          current,
          (batch) => {
            const work = batch.map((h) => row(h, 'working', file))
            setRun((prev) => prev && { ...prev, rows: replace(prev.rows, work) })
            return check(context, batch, batch[0].master ? file : undefined)
          },
          (_, results) => setRun((prev) => prev && { ...prev, rows: replace(prev.rows, results) }),
        )
      }
      if (current()) setRun((prev) => prev && { ...prev, busy: false })
    } catch (e) {
      if (!current()) return
      if (invalidates(e)) {
        setRun(undefined)
        setError(failure(e))
      } else {
        setRun((prev) => prev && interrupted(prev, failure(e)))
      }
    } finally {
      if (active.current === controller) active.current = null
    }
  }

  function stop() {
    if (!active.current) return
    active.current.abort()
    active.current = null
    setRun((prev) => prev && interrupted(prev))
  }

  function start(targets: Target[], file?: FileCheck) {
    const rows = targets.map((h) => row(h, h.blocked ? 'unchecked' : 'pending', file))
    void execute({ targets, file, rows, busy: false }, targets)
  }

  function recheck(item: Row) {
    const target = run?.targets.find((h) => h.id === item.id)
    if (!run || run.busy || !target?.binding || target.binding !== item.binding) return
    void execute(run, [target])
  }

  function reset() {
    if (active.current) return
    setRun(undefined)
    setError(undefined)
  }

  const revoke = useCallback(() => {
    active.current?.abort()
    active.current = null
    setRun(undefined)
    setError(undefined)
  }, [])
  return { run, start, recheck, stop, error, reset, revoke }
}
