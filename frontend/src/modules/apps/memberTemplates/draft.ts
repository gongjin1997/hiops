import { hasUnsupportedType } from '../stepInputs'
import { useQueries } from '@tanstack/react-query'
import type { DeployTemplate, RunGroupMember } from '../api'
import { groupPreview } from '../groupGraph'
import { hasRevision, templateOptions, useAppId } from '../versions/requests'

// 模板名和修订只用于本地显示与核验。原运行组契约只接受成员标识、模板编号、版本号和依赖。
export type DraftMember = RunGroupMember & {
  label?: string
  revision?: string
  unavailable?: boolean
}

export function memberPayload({
  key,
  templateId,
  templateVersion,
  dependsOn,
}: DraftMember): RunGroupMember {
  return { key, templateId, templateVersion, dependsOn }
}

// 保存绑定的是版本号，预览复核该版本此刻的修订。已经确认的修订变化时不静默替换草稿。
export function useMemberPreview(env: string, members: DraftMember[]) {
  const app = useAppId(env)
  const pairs = Array.from(
    new Map(
      members
        .filter((m) => m.templateVersion)
        .map((m) => [JSON.stringify([m.templateId, m.templateVersion]), m]),
    ).values(),
  )
  const details = useQueries({
    queries: pairs.map((m) =>
      templateOptions(env, app, m.templateId, { version: m.templateVersion }),
    ),
  })
  const records: DeployTemplate[] = []
  let changed = false
  for (const detail of details) {
    const row = detail.data
    if (!detail.isSuccess || !hasRevision(row?.revision) || hasUnsupportedType(row?.steps)) continue
    // 还没记下修订的是刚打开编辑的已保存成员，由成员字段补上，不算冲突；保存前仍要求修订齐全。
    const conflict = members.some(
      (m) =>
        m.templateId === row.id &&
        m.templateVersion === row.version &&
        m.revision !== undefined &&
        m.revision !== row.revision,
    )
    if (conflict) changed = true
    else records.push(row)
  }
  return {
    columns: groupPreview(members, records, false, []),
    changed,
    loading: details.some((d) => d.isFetching),
    invalid: records.length !== pairs.length || members.some((m) => m.unavailable),
  }
}
