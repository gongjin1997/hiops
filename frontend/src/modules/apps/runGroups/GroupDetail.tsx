// 运行组详情抽屉（页面设计「运行分组」）：版本下拉、所选版本的编排图和版本表。历史版本只读，可以在“启动执行”里选它。
import type { RunGroupVersionRow } from '@/api/schema'
import { useState } from 'react'

import { msg } from '@/i18n'
import { formatActorName } from '@/lib/format'
import type { RunGroup } from '../api'
import { GroupDiagram } from '../sections/GroupDiagram'
import { deploymentGraph } from '../groupGraph'
import M from '../templatePicker/messages.json'
import V from '../versions/messages.json'
import { VersionSelect } from '../versions/VersionControls'
import { useGroupAt, useGroupVersions } from './requests'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  FormSection,
  Hint,
  Loading,
  Mono,
  Notice,
  Person,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.apps.templates
const C = T.groupVersionCols

export function GroupDetail({ env, group }: { env: string; group: RunGroup }) {
  const versions = useGroupVersions(env, group.id)
  const [version, setVersion] = useState(group.version)
  const { history, deployment, query } = useGroupAt(env, group, version)
  const columns: Column<RunGroupVersionRow>[] = [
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
      {(versions.data?.items.length ?? 0) > 1 && (
        <VersionSelect
          list={versions}
          label={T.execVersion}
          version={version}
          onChange={setVersion}
        />
      )}
      {history && <Notice>{T.groupHistory(version)}</Notice>}
      {query.error ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isLoading ? (
        <Loading />
      ) : deployment ? (
        <>
          <Hint>{V.groupRule}</Hint>
          {!!deployment.issues?.length && (
            <Notice type="error">{deployment.issues.join(msg.common.listSep)}</Notice>
          )}
          <GroupDiagram key={version} columns={deploymentGraph(deployment)} />
        </>
      ) : (
        <Notice type="warning">{M.invalidGroup}</Notice>
      )}
      <FormSection topic="versions">{T.groupVersions}</FormSection>
      <DataTable<RunGroupVersionRow>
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
