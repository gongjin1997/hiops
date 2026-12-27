// 运行组详情抽屉（页面设计「运行分组」）：版本下拉、所选版本的编排图和版本表。历史版本只读，可以在“启动执行”里选它。
import { useState } from 'react'

import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import type { RunGroup } from '../api'
import { StoredGroup } from '../versions/GroupVersions'
import V from '../versions/messages.json'
import { useGroupAt, useGroupVersions, type GroupVersion } from './requests'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  FormSection,
  Loading,
  Mono,
  Notice,
  Person,
  Select,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.apps.templates
const C = T.groupVersionCols

export function GroupDetail({ env, group }: { env: string; group: RunGroup }) {
  const versions = useGroupVersions(env, group.id)
  const [version, setVersion] = useState(group.version)
  const history = !!version && version !== group.version
  const at = useGroupAt(env, group.id, history ? version : undefined)
  const members = history ? at.data?.members : group.members
  const items = versions.data?.items ?? []
  const columns: Column<GroupVersion>[] = [
    {
      key: 'version',
      title: C.version,
      width: 112,
      render: (_, r) => (
        <div className="flex items-center gap-2">
          <Mono>{r.version}</Mono>
          {r.current && <Tag>{V.current}</Tag>}
        </div>
      ),
    },
    {
      key: 'description',
      title: C.description,
      width: 116,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'members',
      title: C.members,
      width: 72,
      align: 'right',
      render: (_, r) => r.memberCount,
    },
    { key: 'count', title: C.count, width: 80, align: 'right', render: (_, r) => r.deployCount },
    {
      key: 'by',
      title: C.by,
      width: TIME_WIDTH,
      render: (_, r) => (
        <div className="flex flex-col gap-1">
          <Person name={formatActorName(r.updatedBy)} />
          <Time value={r.updatedAt} />
        </div>
      ),
    },
    {
      key: 'ops',
      title: C.actions,
      width: 68,
      render: (_, r) => (
        <Button
          variant="link"
          disabled={r.version === version}
          onClick={() => setVersion(r.version)}
        >
          {T.view}
        </Button>
      ),
    },
  ]
  return (
    <div className="flex flex-col gap-4">
      {items.length > 1 && (
        <Select
          aria-label={T.execVersion}
          className="min-w-[10rem] max-w-[14rem] tabular-nums"
          value={version}
          onChange={setVersion}
          options={items.map((v) => ({
            value: v.version,
            label: v.version + (v.current ? ' · ' + V.current : ''),
          }))}
        />
      )}
      {history && <Notice>{T.groupHistory(version)}</Notice>}
      {at.error ? (
        <ErrorState error={at.error} onRetry={() => void at.refetch()} />
      ) : members ? (
        <StoredGroup key={version} env={env} members={members} />
      ) : (
        <Loading />
      )}
      <FormSection>{T.groupVersions}</FormSection>
      <DataTable<GroupVersion>
        variant="inset"
        columns={columns}
        data={versions.data?.items}
        query={versions}
        rowKey={(r) => r.version}
        empty={{ title: T.groupVersionsEmpty }}
      />
    </div>
  )
}
