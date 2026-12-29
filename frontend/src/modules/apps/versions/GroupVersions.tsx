import { useQueries } from '@tanstack/react-query'

import type { DeployTemplate, RunGroupMember } from '../api'
import { groupPreview } from '../groupGraph'
import { GroupDiagram } from '../sections/GroupDiagram'
import { templateOptions } from './requests'
import L from './messages.json'
import { Hint, Loading } from '@/kit'

/** 每个模板版本只读一次，预览、参数和启动条件共用同一份成员绑定。 */
export function useGroupPreview(env: string, members: RunGroupMember[]) {
  const pair = (id: string, version?: string) => JSON.stringify([id, version])
  const queries = new Map<string, ReturnType<typeof templateOptions>>()
  for (const { templateId: id, templateVersion: version } of members) {
    if (id && version) queries.set(pair(id, version), templateOptions(env, id, { version }))
  }
  const details = useQueries({ queries: Array.from(queries.values()) })
  const byVersion = new Map<string, DeployTemplate>()
  for (const { data, error } of details) {
    if (data && !error) byVersion.set(pair(data.id, data.version), data)
  }
  const bound = members.map((m) => ({
    ...m,
    template: byVersion.get(pair(m.templateId, m.templateVersion)),
  }))
  const columns = groupPreview(bound)
  return {
    members: bound,
    columns,
    loading: details.some((item) => item.isFetching),
    missing: bound.some((m) => !m.template),
    runnable: columns.length > 0 && columns.every((col) => !col.error),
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
