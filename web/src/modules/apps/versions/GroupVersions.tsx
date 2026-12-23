import { useEffect } from 'react'
import { useQueries } from '@tanstack/react-query'

import type { RunGroupMember } from '../api'
import { blocked } from '../legacySteps/model'
import { groupPreview } from '../groupGraph'
import { GroupDiagram } from '../sections/GroupDiagram'
import { hasCommon, hasRevision, templateOptions, useAppId, useVersions } from './requests'
import { VersionSelect } from './VersionControls'
import L from './messages.json'
import { ErrorState, Hint, Loading, Notice } from '@/kit'

export function MemberVersion({
  env,
  member,
  onChange,
}: {
  env: string
  member: RunGroupMember
  onChange: (value: string) => void
}) {
  const list = useVersions(env, member.templateId)
  const current = list.data?.currentVersion
  useEffect(() => {
    if (!list.isFetching && !list.error && current && member.templateVersion === undefined)
      onChange(current)
  }, [current, list.isFetching, list.error, member.templateVersion, onChange])
  return (
    <>
      <VersionSelect
        list={list}
        version={member.templateVersion}
        label={L.member + ' ' + member.key}
        onChange={onChange}
      />
      {list.data && !list.data.items.length && <Notice>{L.empty}</Notice>}
      {list.error && <ErrorState error={list.error} onRetry={() => void list.refetch()} />}
    </>
  )
}

// 按模板和指定版号去重。旧组中没有版号的成员只预览当前内容，绝不将预览值写入组。
export function useGroupPreview(env: string, members: RunGroupMember[], stored = false) {
  const app = useAppId(env)
  const ready = members.filter((m) => stored || m.templateVersion !== undefined)
  const pairs = Array.from(
    new Map(ready.map((m) => [JSON.stringify([m.templateId, m.templateVersion]), m])).values(),
  )
  const details = useQueries({
    queries: pairs.map((m) =>
      templateOptions(env, app, m.templateId, { version: m.templateVersion }),
    ),
  })
  const loading = details.some((item) => item.isFetching)
  const records = details.map((item) => (item.error ? undefined : item.data))
  const unpinned = records.flatMap((tpl, i) =>
    tpl && pairs[i].templateVersion === undefined ? [tpl] : [],
  )
  const pinned = records.flatMap((tpl, i) =>
    tpl && pairs[i].templateVersion !== undefined ? [tpl] : [],
  )
  const columns = groupPreview(members, pinned, stored, unpinned)
  const invalid = records.some(
    (t) => !hasRevision(t?.revision) || hasCommon(t?.steps) || blocked(t?.steps ?? []),
  )
  // 每个成员对应读到的模板（与编排图同一份），运行组启动时据此合并参数；成员标识缺省时与服务端一样用 mN。
  const byPair = new Map(
    pairs.map((m, i) => [JSON.stringify([m.templateId, m.templateVersion]), records[i]]),
  )
  const bound = members.map((m, i) => ({
    key: m.key || 'm' + (i + 1),
    template: byPair.get(JSON.stringify([m.templateId, m.templateVersion])),
  }))
  return { columns, loading, invalid, members: bound }
}

export function StoredGroup({ env, members }: { env: string; members: RunGroupMember[] }) {
  const { columns, loading } = useGroupPreview(env, members, true)
  return (
    <>
      <Hint>{L.groupRule}</Hint>
      {loading ? <Loading /> : <GroupDiagram columns={columns} />}
    </>
  )
}
