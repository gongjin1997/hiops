// 资产模型（页面设计「资产模型」，列表模式）：平台记录哪几类资产、每类有哪些字段、互相怎么连。
import { useMemo, useState } from 'react'
import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  DescriptionList,
  Drawer,
  Hint,
  KindIcon,
  Mono,
  NameLink,
  RowActions,
  SectionTitle,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { assetKeys, type AssetModel, deleteModel, useModels } from '../api'
import { ModelEditor } from '../definitions/ModelEditor'
import { modelKind, modelPage } from '../definitions/modelInfo'

const M = msg.assets.models
type ModelField = NonNullable<AssetModel['fields']>[number]

export function ModelsPage() {
  const env = useRequiredEnvId()
  const canWrite = usePermissions(env).has('cmdb.model:write')
  // 换环境或失去权限时重新开始，不留下已经打开的表单
  return (
    <ConfirmProvider key={JSON.stringify([env, canWrite])}>
      <Models env={env} canWrite={canWrite} />
    </ConfirmProvider>
  )
}

function Models({ env, canWrite }: { env: string; canWrite: boolean }) {
  const confirm = useConfirm()
  const list = useListState({ filterKeys: ['group'] })
  const [editing, setEditing] = useState<AssetModel | 'new'>()
  const [viewing, setViewing] = useState<string>()
  const query = useModels(env)
  const remove = useAction((id: string) => deleteModel(env, id), {
    invalidate: [assetKeys.models(env)],
    success: M.removed,
    errorToast: false,
  })
  const groups = useMemo(
    () => [...new Set((query.data ?? []).map((r) => r.groupName).filter(Boolean))],
    [query.data],
  )
  const { group } = list.filters
  const rows = useMemo(() => {
    const k = list.q.trim().toLowerCase()
    return (query.data ?? []).filter(
      (r) =>
        (!group || r.groupName === group) &&
        (!k || r.name.toLowerCase().includes(k) || r.code.toLowerCase().includes(k)),
    )
  }, [query.data, list.q, group])

  const columns: Column<AssetModel>[] = [
    {
      key: 'name',
      title: M.cols.name,
      width: 220,
      render: (_, r) => (
        <span className="flex min-w-0 items-center gap-2">
          <NameLink icon={<KindIcon kind={modelKind(r.code)} />} onClick={() => setViewing(r.id)}>
            {r.name}
          </NameLink>
          {r.builtin && <Tag>{M.builtin}</Tag>}
        </span>
      ),
    },
    { key: 'code', title: M.cols.code, width: 160, render: (_, r) => <Mono>{r.code}</Mono> },
    {
      key: 'grp',
      title: M.cols.group,
      width: 128,
      render: (_, r) => r.groupName || msg.common.empty,
    },
    {
      key: 'instances',
      title: M.cols.instances,
      width: 88,
      align: 'right',
      render: (_, r) => r.instances ?? msg.common.empty,
    },
    {
      key: 'desc',
      title: M.cols.description,
      ellipsis: true,
      render: (_, r) => r.description || msg.common.empty,
    },
    {
      key: 'upd',
      title: M.cols.updated,
      width: TIME_WIDTH,
      showFrom: 1100,
      render: (_, r) => (r.updatedAt ? <Time value={r.updatedAt} /> : msg.common.empty),
    },
  ]
  if (canWrite)
    columns.push({
      key: 'ops',
      title: M.cols.actions,
      width: 112,
      render: (_, r) =>
        r.builtin ? (
          <Hint>{M.protected}</Hint>
        ) : (
          <RowActions
            actions={[
              { key: 'edit', label: M.edit, onClick: () => setEditing(r) },
              {
                key: 'del',
                label: M.remove,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: M.removeTitle(r.name),
                    content: M.removeBody,
                    okText: M.remove,
                    danger: true,
                    onOk: () => remove.mutateAsync(r.id),
                  }),
              },
            ]}
          />
        ),
    })

  const shown = query.data?.find((r) => r.id === viewing)
  return (
    <>
      <DataTable<AssetModel>
        id="assets.models"
        columns={columns}
        data={rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize)}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={list.setPage}
        rowKey={(r) => r.id}
        query={query}
        empty={{ title: M.empty, description: M.emptyDesc }}
        noMatch={list.filtered && { title: M.noMatch, onClear: list.reset }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: M.search },
          filters: [
            {
              key: 'group',
              label: M.group,
              value: group,
              onChange: (v) => list.setFilter('group', v),
              options: groups.map((g) => ({ value: g, label: g })),
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: canWrite && (
            <Button onClick={() => setEditing('new')}>
              <Plus aria-hidden />
              {M.add}
            </Button>
          ),
        }}
      />
      {canWrite && editing && (
        <ModelEditor
          env={env}
          record={editing === 'new' ? undefined : editing}
          groups={groups}
          onClose={() => setEditing(undefined)}
        />
      )}
      {shown && (
        <ModelDrawer
          env={env}
          model={shown}
          all={query.data ?? []}
          onOpen={setViewing}
          onClose={() => setViewing(undefined)}
        />
      )}
    </>
  )
}

function ModelDrawer({
  env,
  model,
  all,
  onOpen,
  onClose,
}: {
  env: string
  model: AssetModel
  all: AssetModel[]
  onOpen: (id: string) => void
  onClose: () => void
}) {
  const query = useModels(env)
  const page = modelPage(model.code)
  const relations = model.relations ?? []
  return (
    <Drawer open size={720} title={model.name} onClose={onClose}>
      <div className="flex flex-col gap-6">
        <DescriptionList
          columns={2}
          items={[
            { label: M.code, value: <Mono>{model.code}</Mono> },
            { label: M.group, value: model.groupName },
            {
              label: M.cols.instances,
              value:
                model.instances == null ? (
                  M.noInstances
                ) : page ? (
                  <NameLink to={envHref(env, page)}>{M.count(model.instances)}</NameLink>
                ) : (
                  M.count(model.instances)
                ),
            },
            { label: M.description, value: model.description },
          ]}
        />
        {relations.length > 0 && (
          <section className="flex flex-col gap-2">
            <SectionTitle>{M.relations}</SectionTitle>
            <ul className="flex flex-col gap-2">
              {relations.map((r) => {
                const other = all.find((m) => m.code === r.model)
                return (
                  <li key={r.model + r.name} className="flex min-w-0 items-center gap-2 text-sm">
                    <span className="text-muted-foreground">{r.name}</span>
                    {other ? (
                      <NameLink
                        icon={<KindIcon kind={modelKind(other.code)} />}
                        onClick={() => onOpen(other.id)}
                      >
                        {other.name}
                      </NameLink>
                    ) : (
                      <Mono>{r.model}</Mono>
                    )}
                  </li>
                )
              })}
            </ul>
          </section>
        )}
        <section className="flex flex-col gap-2">
          <SectionTitle>{M.fields}</SectionTitle>
          <DataTable<ModelField>
            variant="inset"
            noFoot
            rowKey={(r) => r.key}
            columns={[
              { key: 'name', title: M.fieldCols.name, width: 140, render: (_, r) => r.name },
              {
                key: 'key',
                title: M.fieldCols.key,
                width: 180,
                render: (_, r) => <Mono>{r.key}</Mono>,
              },
              {
                key: 'description',
                title: M.description,
                render: (_, r) => (
                  <span className="whitespace-normal">{r.description || msg.common.empty}</span>
                ),
              },
            ]}
            data={model.fields ?? []}
            query={query}
            empty={{ title: M.noFields }}
          />
        </section>
      </div>
    </Drawer>
  )
}
