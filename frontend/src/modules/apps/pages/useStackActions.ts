import { useLayoutEffect, useRef } from 'react'
import { configChangeKeys } from '@/lib/query/config'
import type { ResolutionInput, StackRecord } from '@/api/schema'
import { msg } from '@/i18n'
import { useConfirm } from '@/kit'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { appsKeys, executeStackAction, type StackAction } from '../api'

const S = msg.apps.stacks
type Row = Pick<StackRecord, 'id' | 'executionRunId' | 'name' | 'status' | 'canRetry'>
type Request = { id: string; action: StackAction; body?: ResolutionInput }

export const retryLabel = (row: Row) =>
  row.status === 'succeeded_with_warnings' ? S.retryWarned : S.retry

/** 列表和详情共用执行操作。切换环境、撤权或刷新后执行条件变化时，撤销旧的确认。 */
export function useStackActions(env: string, rows: readonly Row[] | undefined) {
  const { env: current } = useCurrentEnvironment()
  const prod = productionConfirmMeta(current, env)
  const confirm = useConfirm()
  const act = useAction(
    ({ id, action, body }: Request) => executeStackAction(env, id, action, body),
    {
      invalidate: (result, { id }) => [
        ...(result.configChanges?.changed ? configChangeKeys(env) : []),
        appsKeys.records(env),
        appsKeys.stack(env, id),
        appsKeys.stackLogs(env, id),
      ],
    },
  )
  const pending = useRef<{ row: Row; controller: AbortController } | null>(null)
  useLayoutEffect(
    () => () => {
      pending.current?.controller.abort()
      pending.current = null
    },
    [env, prod.confirmEnvironment, prod.isProd],
  )
  useLayoutEffect(() => {
    const active = pending.current
    if (!active) return
    const fresh = rows?.find((row) => row.id === active.row.id)
    if (
      !fresh ||
      fresh.executionRunId !== active.row.executionRunId ||
      fresh.name !== active.row.name ||
      fresh.status !== active.row.status ||
      fresh.canRetry !== active.row.canRetry
    ) {
      active.controller.abort()
      pending.current = null
    }
  }, [rows])

  async function ask(row: Row, options: Parameters<typeof confirm>[0]) {
    pending.current?.controller.abort()
    const controller = new AbortController()
    pending.current = { row, controller }
    try {
      await confirm({ ...options, signal: controller.signal })
    } finally {
      if (pending.current?.controller === controller) pending.current = null
    }
  }

  function retry(row: Row) {
    const id = row.id
    if (!prod.isProd) return act.mutate({ id, action: 'retry' })
    void ask(row, {
      title: S.prodRetryTitle(row.name),
      content: S.prodRetryBody,
      okText: retryLabel(row),
      ...prod.confirmProps,
      onOk: () =>
        act.mutateAsync({
          id,
          action: 'retry',
          body: { confirmEnvironment: prod.confirmEnvironment },
        }),
    })
  }

  function cancel(row: Row) {
    void ask(row, {
      title: S.cancelTitle(row.name),
      content: S.cancelBody,
      okText: S.cancel,
      danger: true,
      onOk: () => act.mutateAsync({ id: row.id, action: 'cancel' }),
    })
  }

  return {
    isPending: act.isPending,
    retry,
    cancel,
    mutate: act.mutate,
    mutateAsync: act.mutateAsync,
  }
}
