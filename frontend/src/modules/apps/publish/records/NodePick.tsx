import { useState } from 'react'
import { msg } from '@/i18n'
import { Checkbox, CheckboxGroup, Notice, Select } from '@/kit'
import { validSegment } from '@/lib/request/identifiers'
import { MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import type { ReleaseNodeTask } from '../api'
import { nodeName } from '../nodeSelection/tasks'
import L from '../catalog/messages.json'

const R = msg.release.releases

function exclusionNotice(nodes: ReleaseNodeTask[]) {
  const blocked = nodes.flatMap((n) =>
    n.releaseBlockedReason ? [R.blockedNode(nodeName(n), n.releaseBlockedReason)] : [],
  )
  return blocked.length
    ? R.excluded(blocked.slice(0, 3).join(msg.common.listSep), blocked.length)
    : ''
}

// 同一制品版本可能有多次发布，每次指定的配置不同，只能按原发布编号分组。
export function chooseNodes(nodes: ReleaseNodeTask[], retry: boolean) {
  const available = nodes.filter((n) => !n.releaseBlockedReason)
  if (!available.length) throw new Error(R.noAvailable + exclusionNotice(nodes))
  const previous = new Map<string, ReleaseNodeTask[]>()
  if (!retry)
    for (const node of available) {
      const id = node.rollbackReleaseId
      if (!validSegment(id)) throw new Error(L.invalid)
      const group = previous.get(id)
      if (group) group.push(node)
      else previous.set(id, [node])
    }
  const groups = Array.from(previous, ([id, items]) => ({
    value: id,
    ids: items.map((n) => n.nodeId),
    label: R.rollbackGroup(
      items[0].rollbackVersion || msg.common.empty,
      id,
      nodeName(items[0]),
      items.length,
    ),
  }))
  return { groups, initial: groups.length > 1 ? [] : available.map((n) => n.nodeId) }
}

export function NodePick({
  nodes,
  selection,
  onChange,
}: {
  nodes: ReleaseNodeTask[]
  selection: ReturnType<typeof chooseNodes>
  onChange: (ids: string[]) => void
}) {
  const { groups, initial } = selection
  const [group, setGroup] = useState(groups.length === 1 ? groups[0].value : '')
  const [value, setValue] = useState(initial)
  const active = groups.find((o) => o.value === group)
  const allowed = active?.ids ?? initial
  const shown =
    groups.length > 1
      ? nodes.filter((n) => !!n.releaseBlockedReason || n.rollbackReleaseId === group)
      : nodes
  const selected = new Set(value)
  const maintenance = nodes.filter((n) => n.maintenance && selected.has(n.nodeId)).map(nodeName)
  const excluded = exclusionNotice(nodes)
  const update = (next: string[]) => {
    setValue(next)
    onChange(next)
  }
  return (
    <div className="flex min-w-0 flex-col gap-2">
      {groups.length > 1 ? (
        <>
          <Notice type="info">{R.rollbackDifferent}</Notice>
          <Select
            aria-label={R.rollbackSource}
            placeholder={R.rollbackChoose}
            options={groups}
            searchable
            value={group}
            onChange={(id) => {
              setGroup(id)
              update(groups.find((o) => o.value === id)?.ids ?? [])
            }}
          />
        </>
      ) : (
        active && (
          <div className="break-words">
            {R.rollbackSource} · {active.label}
          </div>
        )
      )}
      <MaintenanceNotice names={maintenance} />
      {excluded && <Notice type="info">{excluded}</Notice>}
      {nodes.length > 1 && !!allowed.length && (
        <>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium">{R.pickNodes}</span>
            <Checkbox
              checked={value.length === allowed.length}
              indeterminate={value.length > 0 && value.length < allowed.length}
              onChange={(all) => update(all ? allowed : [])}
            >
              {R.pickNodesAll(value.length, allowed.length)}
            </Checkbox>
          </div>
          <div className="max-h-[15rem] overflow-auto">
            <CheckboxGroup
              options={shown.map((n) => ({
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
