import { usePermissions } from '@/lib/auth'
import { releaseActive } from '@/lib/executions/state'
import { useIntent } from '../../intent'
import { useLayoutEffect, useRef, useState } from 'react'

import { msg } from '@/i18n'
import { Checkbox, CheckboxGroup, Notice, useConfirm } from '@/kit'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { deploymentRecordHref } from '@/lib/executions/links'
import { useAction } from '@/lib/query/action'
import { useNavigate } from '@/lib/router'
import { isTerminal } from '@/lib/status'
import { releaseAction, releaseKeys, type ReleaseNodeTask, type ReleaseRecord } from '../api'
import { appsKeys } from '../../api'
import type { Access } from '../catalog/access'
import L from '../catalog/messages.json'
import { MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import { nodeName } from '../nodeSelection/tasks'
import { readDetail } from './read'

const R = msg.release.releases
type Derive = 'retry' | 'rollback'
type Request = {
  id: string
  action: Derive | 'cancel'
  confirmEnvironment?: string
  nodeIds?: string[]
}

function exclusionNotice(nodes: ReleaseNodeTask[]) {
  const blocked = nodes.flatMap((n) =>
    n.releaseBlockedReason ? [R.blockedNode(nodeName(n), n.releaseBlockedReason)] : [],
  )
  return blocked.length
    ? R.excluded(blocked.slice(0, 3).join(msg.common.listSep), blocked.length)
    : ''
}

function NodePick({
  nodes,
  initial,
  onChange,
}: {
  nodes: ReleaseNodeTask[]
  initial: string[]
  onChange: (ids: string[]) => void
}) {
  const [value, setValue] = useState(initial)
  const selected = new Set(value)
  const maintenance = nodes.filter((n) => n.maintenance && selected.has(n.nodeId)).map(nodeName)
  const excluded = exclusionNotice(nodes)
  const update = (next: string[]) => {
    setValue(next)
    onChange(next)
  }
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <MaintenanceNotice names={maintenance} />
      {excluded && <Notice type="info">{excluded}</Notice>}
      {nodes.length > 1 && (
        <>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium">{R.pickNodes}</span>
            <Checkbox
              checked={value.length === initial.length}
              indeterminate={value.length > 0 && value.length < initial.length}
              onChange={(all) => update(all ? initial : [])}
            >
              {R.pickNodesAll(value.length, initial.length)}
            </Checkbox>
          </div>
          <div className="max-h-[15rem] overflow-auto">
            <CheckboxGroup
              options={nodes.map((n) => ({
                value: n.nodeId,
                label: n.maintenance ? R.maintenanceLabel(nodeName(n)) : nodeName(n),
                disabled: !!n.releaseBlockedReason,
              }))}
              value={value}
              onChange={(ids) => update(ids.map(String))}
            />
          </div>
          {!value.length && <span className="text-destructive">{R.pickNodesRequired}</span>}
        </>
      )}
    </div>
  )
}

// The list and the detail view can both stay open during maintenance changes.
// Fetch a fresh snapshot before offering a retry or rollback in either view.
export function useReleaseActions(access: Access) {
  const { env } = access
  const perms = usePermissions(env)
  const publish = perms.has('release.release:execute')
  const rollback = perms.has('release.release:rollback')
  const { env: current } = useCurrentEnvironment()
  const prod = productionConfirmMeta(current, env)
  const navigate = useNavigate()
  const confirm = useConfirm()
  const session = useRef<AbortController | null>(null)
  useLayoutEffect(() => {
    const controller = new AbortController()
    session.current = controller
    return () => controller.abort()
  }, [access.key])
  const active = () => session.current?.signal.aborted === false && access.current()
  const intent = useIntent()
  const execute = useAction(
    ({ id, action, confirmEnvironment, nodeIds }: Request) => {
      if (!active()) throw new Error(L.denied)
      const body = {
        ...(confirmEnvironment ? { confirmEnvironment } : {}),
        ...(nodeIds ? { nodeIds } : {}),
      }
      return releaseAction(env, id, action, body, intent.key(access.key, id, action, body))
    },
    {
      invalidate: (_, vars) => [releaseKeys.release(env, vars.id), appsKeys.records(env)],
      onSuccess: (res, vars) => {
        intent.reset()
        if (active() && vars.action !== 'cancel' && res?.id && res.id !== vars.id)
          navigate(deploymentRecordHref(env, 'release', res.id))
      },
    },
  )

  const prepare = useAction(async ({ id, action }: { id: string; action: Derive }) => {
    const signal = session.current?.signal
    if (!signal || !active()) throw new Error(L.denied)
    const rel = await readDetail(access, id, signal)
    const retry = action === 'retry'
    if (!isTerminal('release', rel.status)) throw new Error(L.invalid)
    const nodes = rel.nodes
      .filter((n) =>
        retry ? n.status === 'failed' || n.status === 'cancelled' : n.status === 'succeeded',
      )
      .sort((a, b) => nodeName(a).localeCompare(nodeName(b)) || a.nodeId.localeCompare(b.nodeId))
    const initial = nodes.filter((n) => !n.releaseBlockedReason).map((n) => n.nodeId)
    if (!initial.length) throw new Error(R.noAvailable + exclusionNotice(nodes))
    const request = { id, action, confirmEnvironment: prod.confirmEnvironment }
    if (retry && !prod.isProd && nodes.length === 1 && !nodes[0].maintenance) {
      execute.mutate(request)
      return
    }
    let picked = initial
    let pending: Promise<ReleaseRecord> | undefined
    const title = retry
      ? prod.isProd
        ? R.prodRetryTitle(rel.name)
        : R.retryPickTitle(rel.name)
      : prod.isProd
        ? R.prodRollbackTitle(rel.name)
        : R.rollbackTitle(rel.name)
    const body = retry
      ? prod.isProd
        ? R.prodRetryBody
        : R.retryPickBody
      : prod.isProd
        ? R.prodRollbackBody
        : R.rollbackBody
    await confirm({
      title,
      content: (
        <div className="flex flex-col gap-3">
          <div>{body}</div>
          <NodePick
            nodes={nodes}
            initial={initial}
            onChange={(ids) => {
              picked = ids
            }}
          />
        </div>
      ),
      okText: retry ? R.retry : R.rollback,
      danger: !retry,
      ...prod.confirmProps,
      onOk: () => {
        if (!picked.length) throw new Error(R.pickNodesRequired)
        pending ??= execute
          .mutateAsync({
            ...request,
            nodeIds: picked.length === nodes.length ? undefined : picked,
          })
          .finally(() => {
            pending = undefined
          })
        return pending
      },
    })
  })

  const busy = execute.isPending || prepare.isPending
  const cancel = (rel: Pick<ReleaseRecord, 'id' | 'name'>) => {
    if (busy) return
    void confirm({
      title: R.cancelTitle(rel.name),
      content: R.cancelBody,
      okText: R.cancel,
      danger: true,
      onOk: () => execute.mutateAsync({ id: rel.id, action: 'cancel' }),
    })
  }
  const choices = (
    rel: Pick<ReleaseRecord, 'id' | 'name' | 'status' | 'canRetry' | 'canRollback'>,
  ) => {
    const actions: {
      key: string
      label: string
      danger: boolean
      disabled: boolean
      disabledReason: string
      onClick: () => void
    }[] = []
    const offer = (key: Request['action']) =>
      actions.push({
        key,
        label: R[key],
        danger: key !== 'retry',
        disabled: busy,
        disabledReason: msg.apps.stacks.waiting,
        onClick: () => {
          if (busy) return
          if (key === 'cancel') cancel(rel)
          else prepare.mutate({ id: rel.id, action: key })
        },
      })
    if (publish && releaseActive(rel.status)) offer('cancel')
    if (isTerminal('release', rel.status)) {
      if (publish && rel.canRetry) offer('retry')
      if (rollback && rel.canRollback) offer('rollback')
    }
    return actions
  }
  return { publish, rollback, choices }
}
