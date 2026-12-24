// 资产模型（DESIGN.md「工具栏与筛选」、页面设计「资产模型」）：列表与环境内的模型维护。
import { useMemo, useState } from 'react'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { useMedia } from '@/lib/compat/useMedia'
import { useMe, useNavigation } from '@/lib/auth'
import { useEnvironments, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useModels, type AssetModel } from '../api'
import { access, normalize, subjectKey, writable, type Operation } from '../model/contract'
import { ModelDialog } from '../model/ModelDialog'
import L from '../model/messages.json'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  Mono,
  Notice,
  PageState,
  RowActions,
  Time,
  TIME_WIDTH,
} from '@/kit'

const M = msg.assets.models

export function ModelsPage() {
  const env = useRequiredEnvId()
  const me = useMe()
  const subject = subjectKey(me.data)
  const nav = useNavigation(env)
  const targets = useEnvironments()
  const target = targets.data?.find((entry) => entry.id === env)
  const { read, write } = access(env, nav.data)
  if (me.isLoading || nav.isLoading || targets.isLoading) return null
  if (!subject || me.error || !read || nav.error) return <PageState kind="forbidden" />
  if (targets.error)
    return (
      <PageState
        kind="error"
        actions={
          <Button variant="outline" onClick={() => void targets.refetch()}>
            {msg.common.retry}
          </Button>
        }
      />
    )
  if (!target) return <PageState kind="envGone" />
  const appId = target.appId
  const canWrite = write && typeof appId === 'string' && !!appId.trim()
  return (
    <ConfirmProvider key={JSON.stringify([env, appId, subject, canWrite])}>
      <Models env={env} appId={appId} subject={subject} canWrite={canWrite} />
    </ConfirmProvider>
  )
}

function Models({
  env,
  appId,
  subject,
  canWrite,
}: {
  env: string
  appId: string
  subject: string
  canWrite: boolean
}) {
  const list = useListState()
  const query = useModels(env)
  const compact = useMedia('(max-width: 575px)')
  const [operation, setOperation] = useState<Operation>()
  const refresh = () => void query.refetch()
  const { rows, invalid } = useMemo(() => {
    const k = list.q.trim().toLowerCase()
    const items = Array.isArray(query.data) ? query.data : []
    const ids = new Set<string>()
    const duplicates = new Set<string>()
    for (const item of items) {
      if (ids.has(item?.id)) duplicates.add(item?.id)
      ids.add(item?.id)
    }
    const models = items
      .map(normalize)
      .filter((r): r is AssetModel => r !== undefined && !duplicates.has(r.id))
    return {
      rows: models.filter(
        (r) => !k || r.name.toLowerCase().includes(k) || r.code.toLowerCase().includes(k),
      ),
      invalid: models.length !== items.length || (!!query.data && !Array.isArray(query.data)),
    }
  }, [query.data, list.q])

  const blocked = !!operation || query.isFetching || !!query.error
  const disabledReason = operation ? L.busy : msg.common.loading
  const cols: Column<AssetModel>[] = [
    { key: 'name', title: M.cols.name, dataIndex: 'name', ellipsis: true },
    { key: 'code', title: M.cols.code, width: 180, render: (_, r) => <Mono>{r.code}</Mono> },
    {
      key: 'grp',
      title: M.cols.group,
      width: 140,
      render: (_, r) => r.groupName || msg.common.empty,
    },
    {
      key: 'desc',
      title: M.cols.description,
      dataIndex: 'description',
      ellipsis: true,
      render: (v) => v || msg.common.empty,
    },
    {
      key: 'upd',
      title: M.cols.updated,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  if (canWrite)
    cols.push({
      key: 'ops',
      title: M.cols.actions,
      width: compact ? 112 : 140,
      render: (_, row) =>
        writable(row, env, appId) ? (
          <RowActions
            actions={[
              {
                key: 'edit',
                label: M.edit,
                disabled: blocked,
                disabledReason,
                onClick: () => setOperation({ kind: 'edit', row }),
              },
              {
                key: 'del',
                label: M.remove,
                danger: true,
                disabled: blocked,
                disabledReason,
                onClick: () => setOperation({ kind: 'delete', row }),
              },
            ]}
          />
        ) : (
          L.protected
        ),
    })

  return (
    <>
      <DataTable<AssetModel>
        id="assets.models"
        columns={cols}
        data={query.data && !query.error ? rows : undefined}
        rowKey={(r) => r.id}
        query={query}
        empty={list.q.trim() ? { title: M.noMatch } : { title: M.empty, description: M.emptyDesc }}
        toolbar={{
          search: {
            value: list.q,
            onChange: list.setQ,
            placeholder: M.search,
            width: compact ? 200 : undefined,
          },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: compact ? undefined : query.dataUpdatedAt,
          onRefresh: compact ? undefined : refresh,
          refreshing: query.isFetching,
          actions: canWrite && !query.error && (
            <Button disabled={blocked} onClick={() => setOperation({ kind: 'create' })}>
              <Plus aria-hidden />
              {M.add}
            </Button>
          ),
        }}
        notice={invalid && <Notice type="error">{L.invalid}</Notice>}
      />
      {canWrite && operation && (
        <ModelDialog
          env={env}
          appId={appId}
          subject={subject}
          operation={operation}
          onClose={() => setOperation(undefined)}
        />
      )}
    </>
  )
}
