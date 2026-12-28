import { useQueries } from '@tanstack/react-query'

import type { RunGroupMember } from '../api'
import { groupPreview } from '../groupGraph'
import { GroupDiagram } from '../sections/GroupDiagram'
import { runnable, templateOptions } from './requests'
import L from './messages.json'
import { Hint, Loading } from '@/kit'

const pair = (id: string, version?: string) => JSON.stringify([id, version])

/** 各成员固定的模板版本，相同的只读一次。 */
export function useMemberTemplates(env: string, members: RunGroupMember[]) {
  const pairs = Array.from(
    new Map(
      members
        .filter((m) => m.templateId && m.templateVersion)
        .map((m) => [pair(m.templateId, m.templateVersion), m]),
    ).values(),
  )
  const details = useQueries({
    queries: pairs.map((m) => templateOptions(env, m.templateId, { version: m.templateVersion })),
  })
  return {
    records: details.flatMap((item) => (item.data && !item.error ? [item.data] : [])),
    loading: details.some((item) => item.isFetching),
    missing: details.some((item) => !item.data || !!item.error),
  }
}

export function useGroupPreview(env: string, members: RunGroupMember[]) {
  const { records, loading, missing } = useMemberTemplates(env, members)
  return {
    columns: groupPreview(members, records),
    loading,
    missing,
    runnable: members.length > 0 && !missing && records.every((t) => runnable(t.steps)),
    // 每个成员对应读到的模板（与编排图同一份），运行组启动时据此合并参数。
    members: members.map((m) => ({
      key: m.key,
      template: records.find((t) => t.id === m.templateId && t.version === m.templateVersion),
    })),
  }
}

export function StoredGroup({ env, members }: { env: string; members: RunGroupMember[] }) {
  const { columns, loading } = useGroupPreview(env, members)
  return (
    <>
      <Hint>{L.groupRule}</Hint>
      {loading ? <Loading /> : <GroupDiagram columns={columns} />}
    </>
  )
}
