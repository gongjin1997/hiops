// 配置项详情（页面设计「配置中心」，对象详情模式）：左栏对象摘要；右栏上面是当前内容和操作，
// 下面的修订历史铺满余下的高度，可与当前内容对比。编辑是盖在详情上的对话框（config/items/{id}/edit，DESIGN.md「弹出层」）。
// 敏感值列表和修订里都不显示；有“查看配置明文”权限的人可以在这里看，每次都记审计。
import { useState } from 'react'
import type { ConfigItemRevision } from '@/api/schema'
import { msg } from '@/i18n'
import { DiffViewer } from '@/domain/Code/Code'
import { envHref } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import { configChangeKeys, configScopeName } from '@/lib/query/config'
import { isApiError } from '@/lib/request/errors'
import { useNavigate, useParams } from '@/lib/router'
import { configApi, useConfigItem, useConfigItemHistory } from '../api'
import { useDeleteConfirm, useEnvAccess } from '../util'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  ErrorState,
  FormModal,
  LongValue,
  Mono,
  ObjectGone,
  ObjectSummary,
  PageLoading,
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
  const { env } = useEnvAccess()
  return <Detail key={JSON.stringify([env, id])} id={id} />
}

function Detail({ id }: { id: string }) {
  const { env, can } = useEnvAccess()
  const canWrite = can('config.item:write')
  const navigate = useNavigate()
  const open = useOpenOverlay()
  const confirmDelete = useDeleteConfirm()
  const query = useConfigItem(env, id)
  const item = query.data
  const [page, setPage] = useState({ page: 1, pageSize: 20 })
  const history = useConfigItemHistory(env, id, page.page, page.pageSize)
  const [compare, setCompare] = useState<{ current: number; row: ConfigItemRevision }>()
  // 明文只对看的那一个修订有效，配置项一改就收起
  const [secret, setSecret] = useState<{ revision: number; value: string }>()
  usePageCrumbs([item && { label: item.key }])

  const remove = useAction(() => configApi.deleteItem(env, id), {
    success: T.items.deleted,
    invalidate: configChangeKeys(env),
    errorToast: false,
    onSuccess: () => navigate(envHref(env, 'config/items'), { replace: true }),
  })
  const reveal = useAction(() => configApi.revealItem(env, id), {
    onSuccess: (result) => {
      if (item?.revision === result.revision) setSecret(result)
      else void query.refetch()
    },
  })

  if (isApiError(query.error) && query.error.status === 404)
    return <ObjectGone what={D.gone} listLabel={D.backList} listTo={envHref(env, 'config/items')} />
  if (query.error) return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  if (!item) return <PageLoading />

  const shown =
    can('config.item:reveal') && secret?.revision === item.revision ? secret.value : undefined
  const compared = !item.sensitive && compare?.current === item.revision ? compare.row : undefined
  const revColumns: Column<ConfigItemRevision>[] = [
    {
      key: 'rev',
      title: D.revisionCol,
      width: 104,
      render: (_, r) => (
        <div className="flex items-center gap-2">
          <span className="font-medium tabular-nums">{D.revision(r.revision)}</span>
          {r.revision === item.revision && <Tag>{D.current}</Tag>}
        </div>
      ),
    },
    // 键和标签很少改，每行都一样时不重复写；真改过的才列出来
    ...((history.data?.items ?? []).some((r) => r.key !== item.key)
      ? [
          {
            key: 'key',
            title: T.items.cols.key,
            width: 160,
            render: (_: unknown, r: ConfigItemRevision) => r.key,
          },
        ]
      : []),
    ...((history.data?.items ?? []).some((r) => configScopeName(r) !== configScopeName(item))
      ? [
          {
            key: 'label',
            title: T.items.cols.group,
            width: 120,
            render: (_: unknown, r: ConfigItemRevision) => configScopeName(r),
          },
        ]
      : []),
    {
      key: 'value',
      title: T.items.cols.value,
      render: (_, r) =>
        r.sensitive || item.sensitive ? (
          <Tag>{T.items.encrypted}</Tag>
        ) : (
          <span title={r.value}>
            <Mono>{r.value || msg.common.empty}</Mono>
          </span>
        ),
    },
    {
      key: 'actor',
      title: T.items.cols.updatedBy,
      width: 104,
      maxWidth: 160,
      render: (_, r) => <Person name={formatActorName(r.updatedBy)} />,
    },
    {
      key: 'at',
      title: T.items.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: T.items.cols.actions,
      width: 96,
      render: (_, r) =>
        r.revision === item.revision ? null : (
          <RowActions
            actions={[
              {
                key: 'compare',
                label: D.compare,
                onClick: () => setCompare({ current: item.revision, row: r }),
                disabled: r.sensitive || item.sensitive,
                disabledReason: D.secretInRevision,
              },
            ]}
          />
        ),
    },
  ]

  // 值：明文可复制，长的先显示 4 行、可以展开
  const text = item.sensitive ? shown : item.value
  const value = (
    <span className="flex min-w-0 flex-wrap items-center gap-2">
      {text ? <LongValue text={text} /> : item.sensitive ? T.items.encrypted : msg.common.empty}
      {item.sensitive && can('config.item:reveal') && (
        <Button
          variant="link"
          loading={reveal.isPending}
          onClick={() => (shown === undefined ? reveal.mutate() : setSecret(undefined))}
        >
          {shown === undefined ? D.reveal : D.hide}
        </Button>
      )}
    </span>
  )

  return (
    <>
      <SplitPanel
        side={
          <ObjectSummary
            name={<Mono>{item.key}</Mono>}
            meta={item.sensitive ? <Tag>{T.items.encrypted}</Tag> : <Tag>{T.items.plain}</Tag>}
            facts={[
              { label: T.items.cols.group, value: configScopeName(item) },
              {
                label: T.items.cols.updatedBy,
                value: formatActorName(item.updatedBy) || msg.common.empty,
              },
              { label: T.items.cols.updatedAt, value: <Time value={item.updatedAt} /> },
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
          columns={revColumns}
          rowKey={(r) => String(r.revision)}
          data={history.data?.items}
          query={history}
          total={history.data?.total}
          page={page.page}
          pageSize={page.pageSize}
          onPageChange={(next, size) => setPage({ page: next, pageSize: size })}
          empty={{ title: D.noRevisions }}
          ariaLabel={D.revisions}
        />
      </SplitPanel>
      <FormModal
        open={!!compared}
        title={compared ? D.comparing(compared.revision) : ''}
        onClose={() => setCompare(undefined)}
        onSubmit={() => setCompare(undefined)}
        readOnly
        width={800}
      >
        {compared && <DiffViewer before={compared.value} after={item.value} language="text" />}
      </FormModal>
    </>
  )
}
