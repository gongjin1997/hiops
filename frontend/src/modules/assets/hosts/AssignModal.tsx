// 批量归类：把勾选的主机放到同一个业务节点、区域或安全域。只改勾上的那几项。
import type { MasterDataItem } from '@/api/schema'
import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { useAction } from '@/lib/query/action'
import { errorContent, Field, FormModal, Select } from '@/kit'
import { assetKeys, assignHosts, type Host, type HostAssignment, type TopologyNode } from '../api'
import { masterPlaces, topologyPlaces } from '../places'

const T = msg.assets.hosts.assign
/** 选项里没有“清空”这个值，用一个不会和编号重复的记号代表 */
const CLEAR = ' clear'

export function AssignModal({
  env,
  hosts,
  master,
  topology,
  onClose,
  onDone,
}: {
  env: string
  hosts: Host[]
  master?: MasterDataItem[]
  topology?: TopologyNode[]
  onClose: () => void
  onDone: () => void
}) {
  const client = useQueryClient()
  const [to, setTo] = useState<Partial<Record<keyof HostAssignment, string>>>({})
  const chosen = Object.entries(to).filter(([, v]) => v)
  const [asked, setAsked] = useState(false)
  const save = useAction(
    () =>
      assignHosts(
        env,
        hosts.map((h) => h.id),
        Object.fromEntries(chosen.map(([k, v]) => [k, v === CLEAR ? '' : v])),
      ),
    {
      errorToast: false,
      success: (r) => T.done(r.changed),
      onSuccess: () => {
        void client.invalidateQueries({ queryKey: assetKeys.all(env) })
        onDone()
        onClose()
      },
    },
  )
  const rows = [
    { key: 'topologyNodeId', label: T.node, options: topologyPlaces(topology), clear: T.clearNode },
    { key: 'regionId', label: T.region, options: masterPlaces(master, 'region'), clear: T.auto },
    {
      key: 'securityZoneId',
      label: T.zone,
      options: masterPlaces(master, 'security_domain'),
      clear: T.auto,
    },
  ] as const
  return (
    <FormModal
      open
      title={T.title(hosts.length)}
      submitText={T.submit}
      submitting={save.isPending}
      dirty={chosen.length > 0}
      onClose={onClose}
      onSubmit={() => {
        setAsked(true)
        if (chosen.length) save.mutate(undefined)
      }}
      error={
        save.error ? errorContent(save.error) : asked && !chosen.length ? T.nothing : undefined
      }
    >
      <p className="mb-4 text-13 text-muted-foreground">
        {T.intro(
          hosts
            .slice(0, 5)
            .map((h) => h.hostName)
            .join(msg.common.listSep),
          hosts.length,
        )}
      </p>
      <div className="flex flex-col gap-4">
        {rows.map((r) => (
          <Field key={r.key} label={r.label}>
            <Select
              clearable
              searchable
              placeholder={T.keep}
              value={to[r.key]}
              onChange={(v) => setTo((prev) => ({ ...prev, [r.key]: v || undefined }))}
              options={[{ value: CLEAR, label: r.clear }, ...r.options]}
            />
          </Field>
        ))}
      </div>
    </FormModal>
  )
}
