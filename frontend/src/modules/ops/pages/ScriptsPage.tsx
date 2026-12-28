// 脚本仓库（页面设计「脚本仓库」，列表模式）：管理 Shell/Python 运维脚本（使用 CodeEditor，R1 允许范围），保存即按摘要登记并支持停用与跳转执行。
import { useMemo, useState } from 'react'
import { skipToken, useQuery } from '@tanstack/react-query'
import { hueOf } from '@/lib/kind'
import { useNavigate } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { authKeys, useNavigation, type Me } from '@/lib/auth'
import { envHref, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useListState, localPage } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { labelOf, statusOptions } from '@/lib/status'
import { opsKeys, revokeOpsScript, type OpsScript } from '../api'
import { ScriptDetail } from '../scriptParams/ScriptDetail'
import { ScriptEditor } from '../scriptParams/ScriptEditor'
import { useRegistry } from '../scriptParams/registry'
import { useNodeStatus } from '../scriptStatus/NodeStatus'
import { useTemplateReferences } from '../scriptReferences/TemplateReferences'
import L from '../scriptParams/messages.json'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  Mono,
  NameLink,
  Notice,
  RowActions,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const S = msg.ops.scripts
const SCRIPT_STATUS_OPTIONS = statusOptions('script', [
  'draft',
  'unconfirmed',
  'pending_approval',
  'approved',
  'revoked',
])

export function ScriptsPage() {
  const env = useRequiredEnvId()
  const nav = useNavigation(env)
  const current = useCurrentEnvironment()
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const app = current.env?.appId
  const actor = me.data?.user.id
  if (nav.isLoading || current.loading) return <Notice>{msg.common.loading}</Notice>
  if (
    nav.error ||
    me.error ||
    !app ||
    !actor ||
    nav.data?.environmentId !== env ||
    !nav.data.permissions.includes('ops.record:read')
  )
    return <Notice type="warning">{L.denied}</Notice>
  const canWrite = nav.data.permissions.includes('ops.script:write')
  return (
    <Registry
      key={JSON.stringify([env, app, actor, canWrite])}
      env={env}
      app={app}
      actor={actor}
      subject={me.data?.user.subjectType}
      canReadNodes={nav.data.permissions.includes('node.agent:read')}
      canReadTemplates={nav.data.permissions.includes('deploy.template:read')}
      canWrite={canWrite}
      canExec={nav.data.permissions.includes('ops.command:execute')}
    />
  )
}

function Registry({
  env,
  app,
  actor,
  canWrite,
  canExec,
  subject,
  canReadNodes,
  canReadTemplates,
}: {
  subject?: string
  canReadNodes: boolean
  canReadTemplates: boolean
  env: string
  app: string
  actor: string
  canWrite: boolean
  canExec: boolean
}) {
  const navigate = useNavigate()
  const confirm = useConfirm()
  const list = useListState({ filterKeys: ['status'] })
  const query = useRegistry(env, app, actor)
  const nodes = useNodeStatus({ env, app, actor, subject }, canReadNodes, query)
  const references = useTemplateReferences({ env, app, actor, subject }, canReadTemplates, query)
  const [editing, setEditing] = useState<OpsScript | 'new' | null>(null)
  const [viewing, setViewing] = useState<string>()
  const viewed = query.isError ? undefined : query.data?.find((r) => r.id === viewing)

  const revoke = useAction((id: string) => revokeOpsScript(env, id), {
    invalidate: [opsKeys.scripts(env)],
    success: S.revoked,
  })

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase()
    return (query.data ?? []).filter((r) => {
      if (list.filters.status && r.status !== list.filters.status) return false
      if (!kw) return true
      return (
        r.scriptName.toLowerCase().includes(kw) || (r.scriptDesc ?? '').toLowerCase().includes(kw)
      )
    })
  }, [query.data, list.q, list.filters.status])

  const cols: Column<OpsScript>[] = [
    {
      key: 'name',
      title: S.cols.name,
      render: (_, r) => <NameLink onClick={() => setViewing(r.id)}>{r.scriptName}</NameLink>,
    },
    {
      key: 'type',
      title: S.cols.type,
      width: 92,
      render: (_, r) => (
        <Tag hue={hueOf('script', r.type)}>{labelOf(S.types, r.type, 'ops.scriptType')}</Tag>
      ),
    },
    {
      key: 'sha',
      title: S.cols.digest,
      width: 192,
      render: (_, r) => <CopyText value={r.sha256} />,
    },
    {
      key: 'user',
      title: S.cols.execUser,
      width: 120,
      showFrom: 1160,
      render: (_, r) => (r.executeUser ? <Mono>{r.executeUser}</Mono> : msg.common.empty),
    },
    {
      key: 'st',
      title: S.cols.status,
      width: 104,
      render: (_, r) => <Status domain="script" value={r.status} />,
    },
    {
      key: 'upd',
      title: S.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: S.cols.actions,
      width: 220,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec && r.status === 'approved'
              ? {
                  key: 'run',
                  label: S.run,
                  onClick: () => navigate(envHref(env, `ops/commands?scriptId=${enc(r.id)}`)),
                }
              : false,
            canWrite ? { key: 'edit', label: S.edit, onClick: () => setEditing(r) } : false,
            nodes.action(r),
            references.action(r),
            canWrite && r.status === 'approved'
              ? {
                  key: 'rev',
                  label: S.revoke,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: S.revokeTitle(r.scriptName),
                      content: S.revokeBody,
                      okText: S.revoke,
                      danger: true,
                      onOk: () => revoke.mutateAsync(r.id),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<OpsScript>
        id="ops.scripts"
        columns={cols}
        {...localPage(list, query.isError || !query.data ? undefined : rows)}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: S.noMatch } : { title: S.empty, description: S.emptyDesc }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: S.search },
          filters: [
            {
              key: 'status',
              label: S.status,
              value: list.filters.status,
              onChange: (v) => list.setFilter('status', v),
              options: SCRIPT_STATUS_OPTIONS,
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite ? (
            <Button onClick={() => setEditing('new')}>
              <Plus />
              {S.add}
            </Button>
          ) : undefined,
        }}
      />
      {viewed && <ScriptDetail app={app} script={viewed} close={() => setViewing(undefined)} />}
      {nodes.drawer}
      {references.drawer}
      {canWrite && editing && (
        <ScriptEditor
          key={editing === 'new' ? 'new' : 'edit-' + editing.id}
          env={env}
          app={app}
          initial={editing === 'new' ? undefined : editing}
          latest={query.isError ? undefined : query.data}
          close={() => setEditing(null)}
        />
      )}
    </>
  )
}
