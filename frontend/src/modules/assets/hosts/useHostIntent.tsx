// 点了某台主机的某个操作：打开对应的表单或确认框。
// 打开以后主机又变了（别人改过、已退役、登记变了），表单锁住并说明，不拿旧内容提交。
import type { MasterDataItem } from '@/api/schema'
import { type ReactNode, useEffect, useState } from 'react'
import { ConfirmProvider } from '@/kit'
import type { Host, TopologyNode } from '../api'
import { HostActionModal } from '../hostForms'
import type { HostIntent } from './hostActions'
import { HostDrawer } from './HostDrawer'

function outdated(host: Host, intent: HostIntent, latest: Host | undefined) {
  if (!latest) return true
  if (
    latest.revision !== host.revision ||
    latest.hostName !== host.hostName ||
    latest.address !== host.address ||
    latest.lifecycleStatus !== host.lifecycleStatus
  )
    return true
  const use = latest.activeRequest
  if (intent.kind === 'use' || intent.kind === 'retire') return !!use
  if (intent.kind === 'return' || intent.kind === 'withdraw')
    return (
      use?.id !== intent.record.id ||
      use.revision !== intent.record.revision ||
      use.state !== intent.record.state
    )
  return false
}

export function useHostIntent({
  env,
  hosts,
  readable,
  canWrite,
  master,
  topology,
}: {
  env: string
  /** 最新读到的主机：列表页是整张列表，详情页是这一台 */
  hosts: Host[] | undefined
  /** 最近一次读取有没有成功 */
  readable: boolean
  canWrite: boolean
  master?: MasterDataItem[]
  topology?: TopologyNode[]
}): { start: (host: Host, intent: HostIntent) => void; dialog: ReactNode } {
  const [open, setOpen] = useState<{ host: Host; intent: HostIntent }>()
  useEffect(() => {
    if (!canWrite) setOpen(undefined)
  }, [canWrite])
  const start = (host: Host, intent: HostIntent) => setOpen({ host, intent })
  if (!canWrite || !open) return { start, dialog: null }

  const { host, intent } = open
  const stale =
    !readable ||
    outdated(
      host,
      intent,
      hosts?.find((h) => h.id === host.id),
    )
  const close = () => setOpen(undefined)
  return {
    start,
    dialog: (
      <ConfirmProvider key={JSON.stringify([host.id, intent.kind])}>
        {intent.kind === 'edit' ? (
          <HostDrawer
            env={env}
            host={host}
            master={master}
            topology={topology}
            stale={stale}
            onClose={close}
          />
        ) : (
          <HostActionModal env={env} host={host} action={intent} stale={stale} onClose={close} />
        )}
      </ConfirmProvider>
    ),
  }
}
