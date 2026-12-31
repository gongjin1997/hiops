// 主机能做哪些操作。列表的操作列、主机详情和勾选以后的批量操作用同一份：
// 服务端整批成功或整批不动，有一台不行时原因留在确认框里。
import { type ReactNode, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { type BatchAction, Field, type RowActionDef, Textarea, toast, useConfirm } from '@/kit'
import { usePermissions } from '@/lib/auth'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import {
  assetKeys,
  deleteHosts,
  type Host,
  HOST_BATCH_MAX,
  type HostLifecycle,
  returnHostUse,
  setHostsLifecycle,
} from '../api'
import { EnrollDrawer } from '../sections/EnrollDrawer'
import { AssignModal } from './AssignModal'
import { HostDrawer } from './HostDrawer'
import { UseModal } from './UseModal'

const H = msg.assets.hosts
const U = msg.assets.hostDetail.usage
const names = (hosts: Host[]) => H.names(hosts.map((h) => h.hostName))

type Open =
  | { type: 'add' }
  | { type: 'edit' | 'use'; host: Host }
  | { type: 'enroll'; host?: Host }
  | { type: 'assign'; hosts: Host[] }

/** 每种改动能用在哪些主机上，确认框怎么写。 */
const moves = {
  active: { label: H.setActive, title: H.activeTitle, body: H.activeBody, danger: false },
  maintenance: {
    label: H.setMaintenance,
    title: H.maintenanceTitle,
    body: H.maintenanceBody,
    danger: false,
  },
  retired: { label: H.retire, title: H.retireTitle, body: H.retireBody, danger: true },
} satisfies Partial<Record<HostLifecycle, unknown>>
type Move = keyof typeof moves
const canMove = (h: Host, to: Move) =>
  h.lifecycleStatus !== to && (to !== 'maintenance' || h.lifecycleStatus !== 'retired')

export function useHostActions(env: string, onDone?: (ids: string[]) => void) {
  const client = useQueryClient()
  const confirm = useConfirm()
  const perms = usePermissions(env)
  const { env: environment } = useCurrentEnvironment()
  const canWrite = perms.has('cmdb.asset:write')
  const canUse = perms.has('cmdb.use:write')
  const canEnroll = perms.all('node.agent:read', 'node.agent:write')
  const [open, setOpen] = useState<Open>()
  const close = () => setOpen(undefined)
  const enroll = (host?: Host) => setOpen({ type: 'enroll', host })

  const run = async (hosts: Host[], write: () => Promise<string>) => {
    try {
      void toast.success(await write())
      onDone?.(hosts.map((h) => h.id))
    } finally {
      // 被拒时也重读：多半是别人先改了
      void client.invalidateQueries({ queryKey: assetKeys.all(env) })
    }
  }

  // 一台、非生产是普通确认；多台要输入环境名称，生产环境的一台输入主机名（DESIGN.md「危险操作与生产确认」）
  const typed = (hosts: Host[]) => {
    const { isProd, confirmProps } = productionConfirmMeta(environment, env)
    return {
      productionLabel: confirmProps.productionLabel,
      ...(hosts.length > 1
        ? { typeToConfirm: environment?.name || env, typeKind: 'environment' as const }
        : isProd && { typeToConfirm: hosts[0].hostName }),
    }
  }
  const fits = (hosts: Host[]) => {
    if (hosts.length > HOST_BATCH_MAX) void toast.warning(H.tooMany(HOST_BATCH_MAX))
    return hosts.length <= HOST_BATCH_MAX
  }
  const list = (hosts: Host[], picked: number) =>
    (hosts.length > 1 || picked > hosts.length) && (
      <p>
        {names(hosts)}
        {picked > hosts.length && H.skipped(picked - hosts.length)}
      </p>
    )

  const move = (picked: Host[], to: Move) => {
    const hosts = picked.filter((h) => canMove(h, to))
    if (!hosts.length || !fits(hosts)) return
    const { label, title, body, danger } = moves[to]
    let reason = ''
    void confirm({
      title: title(hosts.length, hosts[0].hostName),
      content: (
        <div className="flex flex-col gap-3">
          <p>{body}</p>
          {list(hosts, picked.length)}
          <Field label={H.reason}>
            <Textarea
              rows={2}
              maxLength={500}
              placeholder={H.reasonPlaceholder}
              onChange={(e) => {
                reason = e.target.value.trim()
              }}
            />
          </Field>
        </div>
      ),
      okText: label,
      ...(danger ? { danger, ...typed(hosts) } : { warning: true }),
      onOk: () =>
        run(hosts, async () => H.moved((await setHostsLifecycle(env, hosts, to, reason)).changed)),
    })
  }

  const remove = (hosts: Host[]) => {
    if (!fits(hosts)) return
    void confirm({
      title: H.deleteTitle(hosts.length, hosts[0].hostName),
      content: (
        <div className="flex flex-col gap-3">
          <p>{H.deleteBody}</p>
          {list(hosts, hosts.length)}
        </div>
      ),
      okText: msg.common.delete,
      danger: true,
      ...typed(hosts),
      onOk: () => run(hosts, async () => H.deleted((await deleteHosts(env, hosts)).changed)),
    })
  }

  const giveBack = (host: Host, use: NonNullable<Host['activeUse']>) => {
    let note = ''
    let stale = false
    void confirm({
      title: U.giveBackTitle(host.hostName),
      content: (
        <div className="flex flex-col gap-3">
          <p>{U.giveBackBody(use.userName, use.purpose)}</p>
          <Field label={U.note}>
            <Textarea
              rows={2}
              maxLength={500}
              onChange={(e) => {
                note = e.target.value.trim()
              }}
            />
          </Field>
        </div>
      ),
      okText: U.giveBack,
      warning: true,
      onOk: () =>
        run([host], async () => {
          if (stale) throw new Error(U.changed)
          try {
            await returnHostUse(env, host.id, use.id, note)
          } catch (error) {
            if (!isApiError(error) || ![404, 409].includes(error.status)) throw error
            stale = true
            throw new Error(U.changed)
          }
          return U.returned
        }),
    })
  }

  const of = (host: Host): RowActionDef[] => {
    const retired = host.lifecycleStatus === 'retired'
    const use = host.activeUse
    const blocked = use ? { disabled: true as const, disabledReason: U.returnFirst } : {}
    const step = (to: Move): RowActionDef | false =>
      canMove(host, to) && {
        key: to,
        ...(to === 'retired' && blocked),
        label: retired ? H.restore : moves[to].label,
        danger: moves[to].danger,
        onClick: () => move([host], to),
      }
    const list: (RowActionDef | false)[] = [
      // 没接入的主机什么都做不了，接入排在最前
      canEnroll &&
        !retired &&
        !host.nodeId && { key: 'enroll', label: H.enrollOne, onClick: () => enroll(host) },
      canWrite &&
        !retired && {
          key: 'edit',
          label: msg.common.edit,
          onClick: () => setOpen({ type: 'edit', host }),
        },
      canUse &&
        !retired &&
        (use
          ? { key: 'return', label: U.giveBack, onClick: () => giveBack(host, use) }
          : { key: 'use', label: U.register, onClick: () => setOpen({ type: 'use', host }) }),
      canWrite && step('active'),
      canWrite && step('maintenance'),
      canWrite && step('retired'),
      canWrite && {
        ...blocked,
        key: 'delete',
        label: msg.common.delete,
        danger: true,
        onClick: () => remove([host]),
      },
    ]
    return list.filter((a) => a !== false)
  }

  const batch = (picked: Host[]): BatchAction[] => {
    const available = picked.filter((h) => h.lifecycleStatus !== 'retired')
    const blocked = picked.some((h) => !!h.activeUse)
    const list: (BatchAction | false)[] = [
      available.length > 0 && {
        key: 'assign',
        label: H.assign.action,
        onClick: () => {
          if (fits(available)) setOpen({ type: 'assign', hosts: available })
        },
      },
      ...(Object.keys(moves) as Move[]).map(
        (to) =>
          picked.some((h) => canMove(h, to)) && {
            key: to,
            disabled: to === 'retired' && blocked,
            label: moves[to].label,
            onClick: () => move(picked, to),
          },
      ),
      {
        key: 'delete',
        label: msg.common.delete,
        danger: true,
        disabled: blocked,
        onClick: () => remove(picked),
      },
    ]
    return list.filter((a) => a !== false)
  }

  let dialog: ReactNode = null
  const allowed = {
    use: canUse,
    enroll: canEnroll,
    add: canWrite,
    edit: canWrite,
    assign: canWrite,
  }
  if (open && !allowed[open.type]) {
    // 权限被收回时，开着的表单一起撤掉
    setOpen(undefined)
  } else if (open?.type === 'enroll') {
    const { host } = open
    dialog = (
      <EnrollDrawer
        env={env}
        open
        prefill={host && { name: host.hostName, address: host.address }}
        onClose={close}
      />
    )
  } else if (open?.type === 'use') {
    dialog = <UseModal env={env} host={open.host} onClose={close} />
  } else if (open?.type === 'assign') {
    dialog = (
      <AssignModal
        env={env}
        hosts={open.hosts}
        onClose={close}
        onDone={() => onDone?.(open.hosts.map((h) => h.id))}
      />
    )
  } else if (open) {
    dialog = (
      <HostDrawer
        env={env}
        host={open.type === 'edit' ? open.host : undefined}
        onEnroll={canEnroll ? enroll : undefined}
        onClose={close}
      />
    )
  }
  return {
    canWrite,
    canEnroll,
    canAct: canWrite || canUse || canEnroll,
    add: () => setOpen({ type: 'add' }),
    enroll: () => enroll(),
    of,
    batch,
    dialog,
  }
}
