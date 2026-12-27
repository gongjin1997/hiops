// 配置项详情（页面设计「配置中心」，对象详情模式）：左栏对象摘要；右栏上面是当前内容和操作，
// 下面的修订历史铺满余下的高度，可与当前内容对比。编辑是盖在详情上的对话框（config/items/{id}/edit，DESIGN.md「弹出层」）。
// 敏感值只写不读：详情与修订都只显示设置状态。
import { useState } from 'react'
import type { ConfigItemRevision } from '@/api/schema'
import { useCursorPager, useDisplayedPage, useListState } from '@/lib/list'
import { useNavigate, useParams } from '@/lib/router'
import { msg } from '@/i18n'
import { DiffViewer } from '@/domain/Code/Code'
import { envHref } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction, errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { configApi, configKeys, useConfigItemHistory, useConfigItem, useConfigLabels } from '../api'
import M from '../itemFormMessages.json'
import { useDeleteConfirm, useEnvAccess } from '../util'
import {
  ActorTime,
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
  const detail = useConfigItem(env, id)
  const labels = useConfigLabels(env)
  const item = detail.isSuccess ? detail.data : undefined
  const list = useListState()
  const history = useConfigItemHistory(env, id, item?.revision, {
    before: list.before || undefined,
    limit: list.pageSize,
  })
  const current = history.isFetching || history.error ? undefined : history.data
  const scope = JSON.stringify([env, id, item?.revision, item?.sensitive, list.pageSize])
  const page = useDisplayedPage(scope, current, history.isFetching && !history.error)
  const pager = useCursorPager(list, current?.nextCursor)
  const paged = !!(list.before || page?.nextCursor)
  // 只存修订号。刷新后改为敏感项、当前内容已换版或读取失败，旧对比不能继续显示。
  const [selection, setSelection] = useState<{ revision: number; against: number } | null>(null)
  const compare =
    selection && item && !item.sensitive && item.revision === selection.against
      ? current?.items.find((r) => r.revision === selection.revision && !r.body.sensitive)
      : undefined
  if (selection && !compare) setSelection(null)
  const confirmDelete = useDeleteConfirm()
  usePageCrumbs([item && { label: item.key }])

  const remove = useAction(() => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: [configKeys.center(env)],
    errorToast: false,
    onSuccess: () => navigate(envHref(env, 'config/items'), { replace: true }),
  })

  if (detail.isLoading) return <PageLoading />
  if (detail.error) {
    if (isApiError(detail.error) && [401, 403].includes(detail.error.status))
      return <PageState kind="forbidden" />
    return (
      <PageState
        kind="error"
        description={errorText(detail.error)}
        actions={
          <Button variant="outline" onClick={() => void detail.refetch()}>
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
  // 翻到旧页后，首行并不是当前修订。
  const latest = item.revision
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
      key: 'label',
      title: D.facts.group,
      width: 128,
      render: (_, { body }) =>
        body.labelId === 'default' ? T.items.defaultGroup : body.labelName || M.unknownLabel,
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
      title: msg.common.updatedByAndTime,
      width: TIME_WIDTH,
      render: (_, r) => <ActorTime actor={r.actor} at={r.createdAt} />,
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
                onClick: () => setSelection({ revision: r.revision, against: latest }),
                disabled: !current || r.body.sensitive || item.sensitive,
                disabledReason: !current ? msg.common.loading : D.secretInRevision,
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
          noFoot={!paged}
          cursor={paged ? { ...pager, hasPrev: !history.isFetching && pager.hasPrev } : undefined}
          columns={revColumns}
          rowKey={(r) => String(r.revision)}
          data={page?.items}
          query={history}
          empty={{ title: D.noRevisions }}
          ariaLabel={D.revisions}
        />
      </SplitPanel>
      <FormModal
        open={!!compare}
        title={compare ? D.comparing(compare.revision) : ''}
        onClose={() => setSelection(null)}
        onSubmit={() => setSelection(null)}
        readOnly
        width={800}
      >
        {compare && <DiffViewer before={compare.body.value} after={item.value} language="text" />}
      </FormModal>
    </>
  )
}
