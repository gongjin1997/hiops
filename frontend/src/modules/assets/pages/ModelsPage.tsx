// 资产模型（页面设计「资产模型」，列表模式）：平台记录哪几类资产、每类有哪些字段、互相怎么连。
import { useState } from 'react'
import { msg } from '@/i18n'
import {
  type Column,
  DataTable,
  DescriptionList,
  Drawer,
  KindIcon,
  LOADED,
  Mono,
  NameLink,
  SectionTitle,
} from '@/kit'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { type AssetModel, useModels } from '../api'
import { modelInfo } from '../definitions/modelInfo'

const M = msg.assets.models
type ModelField = AssetModel['fields'][number]

function ModelName({ model, onOpen }: { model: AssetModel; onOpen: (code: string) => void }) {
  return (
    <NameLink
      icon={<KindIcon kind={modelInfo[model.code].kind} />}
      onClick={() => onOpen(model.code)}
    >
      {model.name}
    </NameLink>
  )
}

export function ModelsPage() {
  const env = useRequiredEnvId()
  const query = useModels(env)
  const [viewing, setViewing] = useState<string>()
  const shown = query.data?.find((m) => m.code === viewing)
  const columns: Column<AssetModel>[] = [
    {
      key: 'name',
      title: M.cols.name,
      width: 180,
      render: (_, r) => <ModelName model={r} onOpen={setViewing} />,
    },
    { key: 'code', title: M.cols.code, width: 140, render: (_, r) => <Mono>{r.code}</Mono> },
    { key: 'count', title: M.cols.count, width: 88, align: 'right', render: (_, r) => r.count },
    {
      key: 'desc',
      optional: true,
      title: M.cols.description,
      ellipsis: true,
      render: (_, r) => r.description,
    },
  ]
  return (
    <>
      <DataTable<AssetModel>
        id="assets.models"
        columns={columns}
        data={query.data}
        rowKey={(r) => r.code}
        query={query}
        empty={{ title: M.empty }}
        toolbar={{
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
        }}
      />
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

const fieldColumns: Column<ModelField>[] = [
  { key: 'name', title: M.fieldCols.name, width: 140, render: (_, r) => r.name },
  { key: 'key', title: M.fieldCols.key, width: 180, render: (_, r) => <Mono>{r.key}</Mono> },
  {
    key: 'description',
    optional: true,
    title: M.cols.description,
    render: (_, r) => (
      <span className="whitespace-normal">{r.description || msg.common.empty}</span>
    ),
  },
]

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
  onOpen: (code: string) => void
  onClose: () => void
}) {
  return (
    <Drawer open size={720} title={model.name} onClose={onClose}>
      <div className="flex flex-col gap-8">
        <DescriptionList
          columns={2}
          items={[
            { label: M.cols.code, value: <Mono>{model.code}</Mono> },
            {
              label: M.cols.count,
              value: (
                <NameLink to={envHref(env, modelInfo[model.code].page)}>
                  {M.count(model.count)}
                </NameLink>
              ),
            },
            { label: M.cols.description, value: model.description, span: 'all' },
          ]}
        />
        {model.relations.length > 0 && (
          <section className="flex flex-col gap-4">
            <SectionTitle>{M.relations}</SectionTitle>
            <ul className="flex flex-col gap-2">
              {model.relations.map((r) => {
                const other = all.find((m) => m.code === r.model)
                return (
                  other && (
                    <li key={r.model} className="flex min-w-0 items-center gap-2 text-sm">
                      <span className="text-muted-foreground">{r.name}</span>
                      <ModelName model={other} onOpen={onOpen} />
                    </li>
                  )
                )
              })}
            </ul>
          </section>
        )}
        <section className="flex flex-col gap-4">
          <SectionTitle>{M.fields}</SectionTitle>
          <DataTable<ModelField>
            variant="inset"
            noFoot
            rowKey={(r) => r.key}
            columns={fieldColumns}
            data={model.fields}
            query={LOADED}
            empty={{ title: msg.common.empty }}
          />
        </section>
      </div>
    </Drawer>
  )
}
