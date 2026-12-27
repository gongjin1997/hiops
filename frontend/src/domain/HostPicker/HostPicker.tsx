// 主机选择（DESIGN.md「输入与选择」）：已选的主机排成标签，点“选择主机”打开抽屉（PickerDrawer）。
// 数据来自本环境的主机资产，和资产管理的主机列表共用一份缓存。
import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { Button, Mono, Tag } from '@/kit'
import { hostListQuery } from '@/lib/query/hosts'
import { itemsOf } from '@/lib/request/client'
import { ChannelTags } from './ChannelTags'
import { PickerDrawer } from './PickerDrawer'
import {
  hostAgentState,
  indexHosts,
  maintainingHosts,
  type PickerHost,
  type ValueKey,
} from './hosts'
import { MaintenanceNotice } from './Maintenance'

const T = msg.assets.hostPicker

/** 本环境的主机资产（与资产管理的主机列表共用缓存）。 */
function useEnvHosts(env: string, enabled: boolean, valueKey: ValueKey) {
  const hosts = useQuery({
    ...hostListQuery<PickerHost>(env),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })
  const byKey = useMemo(() => indexHosts(hosts.data ?? [], valueKey), [hosts.data, valueKey])
  return { hosts, byKey }
}

/** 清单最多列出这么多台，其余只写数量 */
const SHOWN = 8

/**
 * 已选目标主机的清单（整页表单的摘要栏用）：主机名、IP 和接入状态。
 * 顶上一行写“共 N 台，M 台在线”；有离线或找不到的主机时用警示色，执行前就能看见。
 */
export function TargetHostList({
  env,
  value,
  valueKey = 'id',
}: {
  env: string
  value: string[]
  valueKey?: ValueKey
}) {
  const { byKey } = useEnvHosts(env, value.length > 0, valueKey)
  if (value.length === 0) return <span className="text-13 text-muted-foreground">{T.noTarget}</span>
  const rows = value.map((v) => ({ key: v, host: byKey.get(v) }))
  const maintaining = maintainingHosts(byKey, value).length
  const online = rows.filter((r) => r.host && hostAgentState(r.host) === 'online').length
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <span
        className={
          online < rows.length || maintaining > 0
            ? 'text-13 text-warning'
            : 'text-13 text-muted-foreground'
        }
      >
        {T.targetSummary(rows.length, online)}
        {maintaining > 0 && T.maintenanceCount(maintaining)}
      </span>
      {rows.slice(0, SHOWN).map(({ key, host }) => (
        <div key={key} className="flex min-w-0 items-center gap-2 text-13">
          <span className="min-w-0 truncate font-semibold">{host?.hostName ?? key}</span>
          {host?.address && <Mono>{host.address}</Mono>}
          <span className="ml-auto flex-none">
            {host ? (
              <ChannelTags host={host} />
            ) : (
              <span className="text-muted-foreground">
                {host === null ? T.duplicate : T.unknownHost}
              </span>
            )}
          </span>
        </div>
      ))}
      {rows.length > SHOWN && (
        <span className="text-muted-foreground">{T.moreHosts(rows.length - SHOWN)}</span>
      )}
    </div>
  )
}

export interface HostPickerProps {
  env: string
  /** 已选主机：按 valueKey 取主机的编号或主机名 */
  value?: string[]
  onChange?: (value: string[]) => void
  /** 值用主机编号（默认）还是主机名（作业按节点名称找主机，用主机名） */
  valueKey?: ValueKey
  /** 只能选有 hiops-agent 通道的主机（运维作业经 hiops-agent 执行） */
  requireAgent?: boolean
  disabled?: boolean
  /** 表单校验失败时的状态 */
  status?: 'error'
  /** 直接放进 Form.Item 时由它传入 */
  'aria-invalid'?: boolean
}

const VISIBLE_TAGS = 8
const NONE: string[] = []

export function HostPicker({
  env,
  value = NONE,
  onChange = () => undefined,
  valueKey = 'id',
  requireAgent,
  disabled,
  status,
  'aria-invalid': invalid,
}: HostPickerProps) {
  const [open, setOpen] = useState(false)
  const { hosts, byKey } = useEnvHosts(env, true, valueKey)
  const maintenance = maintainingHosts(byKey, value)
  const shown = value.slice(0, VISIBLE_TAGS)
  const rest = value.length - shown.length

  return (
    <div className="flex min-h-8 flex-wrap items-center gap-2">
      {shown.map((v) => {
        const h = byKey.get(v)
        return (
          <Tag
            key={v}
            title={h?.address}
            removeLabel={T.removeOne(h?.hostName ?? v)}
            onRemove={disabled ? undefined : () => onChange(value.filter((x) => x !== v))}
          >
            {h?.hostName ?? v}
          </Tag>
        )
      })}
      {rest > 0 && <span className="text-muted-foreground">{T.moreCount(rest)}</span>}
      <Button
        variant={status === 'error' || invalid ? 'destructive-outline' : 'outline'}
        onClick={() => setOpen(true)}
        disabled={disabled}
      >
        {value.length ? T.change : T.choose}
      </Button>
      {value.length > 1 && !disabled && (
        <Button variant="ghost" onClick={() => onChange([])}>
          {T.clearAll}
        </Button>
      )}
      {maintenance.length > 0 && (
        <div className="min-w-0 basis-full">
          <MaintenanceNotice names={maintenance} />
        </div>
      )}
      {open && (
        <PickerDrawer
          key={env}
          env={env}
          hosts={hosts.data ?? []}
          byKey={byKey}
          query={hosts}
          initial={value}
          valueKey={valueKey}
          requireAgent={requireAgent}
          onCancel={() => setOpen(false)}
          onConfirm={(v) => {
            onChange(v)
            setOpen(false)
          }}
        />
      )}
    </div>
  )
}
