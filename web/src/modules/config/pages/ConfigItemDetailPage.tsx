// 配置项详情（docs/design/页面设计.md 7.10，P3）：左栏对象摘要；右栏上面是当前内容和操作，
// 下面的修订历史铺满余下的高度，可与当前内容对比。编辑是盖在详情上的对话框（config/items/{id}/edit，DESIGN.md 5.14）。
// 敏感值只写不读：详情与修订都只显示设置状态。
import { useMemo, useState } from 'react'
import { useNavigate, useParams } from '@/lib/router'
import { msg } from '@/i18n'
import { DiffViewer } from '@/domain/Code/Code'
import { envHref } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction, errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import {
  configApi,
  configKeys,
  useConfigItemHistory,
  useConfigItems,
  useConfigLabels,
  type ConfigItemRevision,
} from '../api'
import M from '../itemFormMessages.json'
import { useDeleteConfirm, useEnvAccess } from '../util'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  DescriptionList,
  FormModal,
  LongValue,
  Mono,
  ObjectGone,
  ObjectSummary,
  PageLoading,
  PageState,
  PaneSection,
  Person,
  RowActions,
  SectionTitle,
  SplitPanel,
  Tag,
  Time,
  TIME_WIDTH,
  useOpenOverlay,
} from '@/kit'

const T = msg.config
const D = T.itemDetail

export function ConfigItemDetailPage() {
  const { id = '' } = useParams()
  const { env, can } = useEnvAccess()
  const canWrite = can('config.item:write')
  return (
    <ConfirmProvider key={`${env}:${id}:${canWrite}`}>
      <ConfigItemDetailContent id={id} env={env} canWrite={canWrite} />
    </ConfirmProvider>
  )
}

function ConfigItemDetailContent({
  id,
  env,
  canWrite,
}: {
  id: string
  env: string
  canWrite: boolean
}) {
  const navigate = useNavigate()
  const open = useOpenOverlay()
  const items = useConfigItems(env)
  const labels = useConfigLabels(env)
  const history = useConfigItemHistory(env, id)
  const item = useMemo(
    () => (items.isError ? undefined : items.data?.items.find((it) => it.id === id)),
    [items.data, items.isError, id],
  )
  const [compare, setCompare] = useState<ConfigItemRevision | null>(null)
  const confirmDelete = useDeleteConfirm()
  usePageCrumbs([item && { label: item.key }])

  const remove = useAction(() => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: [configKeys.items(env)],
    errorToast: false,
    onSuccess: () => navigate(envHref(env, 'config/items'), { replace: true }),
  })

  if (items.isLoading) return <PageLoading />
  if (items.error) {
    if (isApiError(items.error) && [401, 403].includes(items.error.status))
      return <PageState kind="forbidden" />
    return (
      <PageState
        kind="error"
        description={errorText(items.error)}
        actions={
          <Button variant="outline" onClick={() => void items.refetch()}>
            {msg.common.retry}
          </Button>
        }
      />
    )
  }
  if (!item)
    return <ObjectGone what={D.gone} listLabel={D.backList} listTo={envHref(env, 'config/items')} />

  const label =
    item.labelId && item.labelId !== 'default'
      ? ((labels.data?.items ?? []).find((l) => l.id === item.labelId)?.name ?? M.unknownLabel)
      : T.items.defaultGroup
  // 最新的修订就是当前内容：标“当前”，不能和自己对比
  const latest = Math.max(0, ...(history.data?.items ?? []).map((r) => r.revision))
  const revColumns: Column<ConfigItemRevision>[] = [
    {
      key: 'rev',
      title: D.revisionCol,
      width: 112,
      render: (_, r) => (
        <div className="flex items-center gap-2">
          <span className="font-mono font-semibold">{D.revision(r.revision)}</span>
          {r.revision === latest && <Tag>{D.current}</Tag>}
        </div>
      ),
    },
    {
      key: 'value',
      title: T.items.cols.value,
      render: (_, r) =>
        item.sensitive || r.body.sensitive ? (
          <span className="text-muted-foreground">{D.secretInRevision}</span>
        ) : (
          <span title={r.body.value}>
            <Mono>{r.body.value || msg.common.empty}</Mono>
          </span>
        ),
    },
    {
      key: 'actor',
      title: T.items.cols.updatedBy,
      width: 140,
      render: (_, r) => <Person name={formatActorName(r.actor)} />,
    },
    {
      key: 'at',
      title: T.items.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'ops',
      title: T.items.cols.actions,
      width: 96,
      render: (_, r) =>
        r.revision === latest ? null : (
          <RowActions
            actions={[
              {
                key: 'compare',
                label: D.compare,
                onClick: () => setCompare(r),
                disabled: !!r.body.sensitive || item.sensitive,
                disabledReason: D.secretInRevision,
              },
            ]}
          />
        ),
    },
  ]

  // 值：明文可复制，长的先显示 4 行、可以展开；敏感值只写设置状态
  const value =
    item.sensitive || !item.value ? (
      <span className="text-muted-foreground">
        {item.sensitive && item.hasValue ? T.items.hasValue : T.items.noValue}
      </span>
    ) : (
      <LongValue text={item.value} />
    )

  return (
    <>
      <SplitPanel
        side={
          <ObjectSummary
            name={<Mono>{item.key}</Mono>}
            meta={item.sensitive ? <Tag>{T.items.encrypted}</Tag> : <Tag>{T.items.plain}</Tag>}
            facts={[
              { label: D.facts.group, value: label },
              {
                label: D.facts.updatedBy,
                value: formatActorName(item.updatedBy) || msg.common.empty,
              },
              { label: D.facts.updatedAt, value: <Time value={item.updatedAt} /> },
            ]}
          />
        }
      >
        <PaneSection>
          <SectionTitle
            extra={
              <>
                {canWrite && (
                  <Button
                    variant="outline"
                    onClick={() =>
                      open(envHref(env, `config/items/${encodeURIComponent(item.id)}/edit`))
                    }
                  >
                    {D.edit}
                  </Button>
                )}
                {canWrite && (
                  <Button
                    variant="destructive-outline"
                    onClick={() =>
                      void confirmDelete({
                        title: T.items.deleteTitle(item.key),
                        content: T.items.deleteBody,
                        name: item.key,
                        okText: D.delete,
                        onOk: () => remove.mutateAsync(),
                      })
                    }
                  >
                    {D.delete}
                  </Button>
                )}
              </>
            }
          >
            {D.value}
          </SectionTitle>
          <DescriptionList
            columns={1}
            items={[
              { key: 'value', label: T.items.cols.value, value },
              {
                key: 'description',
                label: T.itemForm.description,
                value: item.description || msg.common.empty,
              },
            ]}
          />
          <SectionTitle>{D.revisions}</SectionTitle>
        </PaneSection>
        {/* 修订历史铺满右栏剩下的高度 */}
        <DataTable<ConfigItemRevision>
          variant="bare"
          noFoot
          columns={revColumns}
          rowKey={(r) => String(r.revision)}
          data={history.data?.items}
          query={history}
          empty={{ title: D.noRevisions }}
          ariaLabel={D.revisions}
        />
      </SplitPanel>
      <FormModal
        open={!!compare}
        title={compare ? D.comparing(compare.revision) : ''}
        onClose={() => setCompare(null)}
        onSubmit={() => setCompare(null)}
        readOnly
        width={800}
      >
        {compare && (
          <DiffViewer before={compare.body.value ?? ''} after={item.value} language="text" />
        )}
      </FormModal>
    </>
  )
}
