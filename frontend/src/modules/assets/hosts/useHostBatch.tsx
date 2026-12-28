// 勾选主机以后的操作。服务端整批成功或整批不动；有一台不行时，原因留在确认框里。
import type { MasterDataItem } from '@/api/schema'
import { type ReactNode, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { type Environment, productionConfirmMeta } from '@/lib/env'
import { type BatchAction, toast, useConfirm } from '@/kit'
import {
  assetKeys,
  deleteHosts,
  HOST_BATCH_MAX,
  setHostsLifecycle,
  type Host,
  type HostLifecycle,
  type TopologyNode,
} from '../api'
import { AssignModal } from './AssignModal'

const H = msg.assets.hosts
const B = H.batch

export function useHostBatch({
  env,
  environment,
  picked,
  clear,
  master,
  topology,
}: {
  env: string
  environment: Environment | undefined
  picked: Host[]
  /** 做完以后取消这些主机的勾选 */
  clear: (ids: string[]) => void
  master?: MasterDataItem[]
  topology?: TopologyNode[]
}): { actions: BatchAction[]; dialog: ReactNode } {
  const client = useQueryClient()
  const confirm = useConfirm()
  const [assigning, setAssigning] = useState<Host[]>()

  const fits = (rows: Host[]) => {
    if (rows.length <= HOST_BATCH_MAX) return true
    void toast.warning(B.tooMany(HOST_BATCH_MAX))
    return false
  }

  // 一台、非生产是普通确认；多台要输入环境名称，生产环境的一台输入主机名（DESIGN.md「危险操作与生产确认」）
  const ask = (
    rows: Host[],
    what: {
      title: string
      body: ReactNode
      ok: string
      danger?: boolean
      typed?: boolean
      run: (ids: string[]) => Promise<string>
    },
  ) => {
    if (!rows.length || !fits(rows)) return
    const production = productionConfirmMeta(environment, env)
    const ids = rows.map((h) => h.id)
    const skipped = picked.length - rows.length
    void confirm({
      title: what.title,
      content: (
        <>
          {what.body}
          {rows.length > 1 && <p>{H.deleteNames(rows.map((h) => h.hostName))}</p>}
          {skipped > 0 && <p>{B.skipped(skipped)}</p>}
        </>
      ),
      okText: what.ok,
      ...(what.danger ? { danger: true } : { warning: true }),
      productionLabel: what.typed ? production.confirmProps.productionLabel : undefined,
      ...(what.typed && rows.length > 1
        ? { typeToConfirm: environment?.name || env, typeKind: 'environment' as const }
        : what.typed && production.isProd
          ? { typeToConfirm: rows[0].hostName }
          : {}),
      onOk: async () => {
        const text = await what.run(ids)
        clear(ids)
        void toast.success(text)
        void client.invalidateQueries({ queryKey: assetKeys.all(env) })
      },
    })
  }

  const move = (rows: Host[], to: Exclude<HostLifecycle, 'planned' | 'retired'>) =>
    ask(rows, {
      title: B.lifecycleTitle(rows.length, rows[0]?.hostName, msg.assets.lifecycle[to]),
      body: <p>{to === 'maintenance' ? B.maintenanceBody : B.activeBody}</p>,
      ok: H.lifecycleOk,
      run: async (ids) => B.lifecycleDone((await setHostsLifecycle(env, ids, to, '')).changed),
    })

  const inUse = picked.filter((h) => h.lifecycleStatus !== 'retired')
  const toActive = picked.filter((h) => h.lifecycleStatus !== 'active')
  const toMaintenance = inUse.filter((h) => h.lifecycleStatus !== 'maintenance')

  const actions: BatchAction[] = [
    inUse.length && {
      key: 'assign',
      label: H.assign.action,
      onClick: () => fits(inUse) && setAssigning(inUse),
    },
    toMaintenance.length && {
      key: 'maintenance',
      label: H.setMaintenance,
      onClick: () => move(toMaintenance, 'maintenance'),
    },
    toActive.length && {
      key: 'active',
      label: H.setActive,
      onClick: () => move(toActive, 'active'),
    },
    inUse.length && {
      key: 'retire',
      label: H.retire,
      disabled: !environment,
      onClick: () =>
        ask(inUse, {
          title: H.retireBatchTitle(inUse.length, inUse[0].hostName),
          body: <p>{H.retireBatchBody}</p>,
          ok: H.retireOk,
          typed: true,
          run: async (ids) =>
            H.retiredBatch((await setHostsLifecycle(env, ids, 'retired', '')).changed),
        }),
    },
    {
      key: 'delete',
      label: H.deleteOk,
      danger: true,
      disabled: !environment,
      onClick: () =>
        ask(picked, {
          title: H.deleteTitle(picked.length, picked[0].hostName),
          body: (
            <>
              <p>{H.deleteBody}</p>
              <p>{H.deleteRule}</p>
            </>
          ),
          ok: H.deleteOk,
          danger: true,
          typed: true,
          run: async (ids) => {
            await deleteHosts(env, ids)
            return H.deleted(ids.length)
          },
        }),
    },
  ].filter(Boolean) as BatchAction[]

  return {
    actions,
    dialog: assigning && (
      <AssignModal
        env={env}
        hosts={assigning}
        master={master}
        topology={topology}
        onClose={() => setAssigning(undefined)}
        onDone={() => clear(assigning.map((h) => h.id))}
      />
    ),
  }
}
