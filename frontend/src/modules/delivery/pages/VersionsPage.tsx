// 产品版本（页面设计「产品版本」，列表模式）：不可变产品版本库，支持从交付源目录引入产品。
import { useVersionImport } from '../sections/useVersionImport'
import { msg } from '@/i18n'
import { useRequiredEnvId } from '@/lib/env'
import { useNavigate, useSearchParams } from '@/lib/router'
import { canCreateProject } from '@/domain/Project/projectEntry'
import { usePermissions } from '@/lib/auth'
import { projectCreateHref, serviceHref } from '@/lib/env/product'
import { formatNumber } from '@/lib/format'
import { useListState, useCursorPager } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import {
  deliveryKeys,
  setVersionDisabled,
  useVersionPage,
  type ProductVersionListItem,
} from '../api'
import { VersionDeployment } from '../sections/VersionDeployment'
import L from '../versionDeployment.json'
import {
  type Column,
  DataTable,
  Hint,
  Mono,
  NameLink,
  Notice,
  Person,
  RowActions,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const V = msg.delivery.versions

export function VersionsPage() {
  const env = useRequiredEnvId()
  return <VersionList key={env} env={env} />
}

function VersionList({ env }: { env: string }) {
  const list = useListState()
  const [search] = useSearchParams()
  const requested = search.get('view')
  const view = requested === 'checks' || requested === 'instances' ? requested : undefined
  const service = search.get('service') || undefined
  const navigate = useNavigate()
  const canStart = canCreateProject(usePermissions(env))
  const importer = useVersionImport(env, { onImported: (id) => navigate(serviceHref(env, id)) })
  const query = useVersionPage(env, list.q, list.before)
  const pager = useCursorPager(list, query.data?.nextCursor)

  const confirm = useConfirm()
  const toggle = useAction(
    (v: { id: string; disabled: boolean }) => setVersionDisabled(v.id, v.disabled),
    {
      invalidate: (_, v) => [deliveryKeys.envVersions(env), deliveryKeys.version(v.id)],
      success: (_, v) => (v.disabled ? V.disabledDone : V.enabledDone),
    },
  )

  // 1280 宽下默认的列放得下（DESIGN.md「表格」）：可升级来源、引入人默认隐藏，需要时在列设置里打开
  const cols: Column<ProductVersionListItem>[] = [
    {
      key: 'ver',
      title: V.cols.version,
      render: (_, r) => (
        <span title={r.name ? `${r.version} ${r.name}` : r.version}>
          <NameLink to={serviceHref(env, r.id, view, service)}>
            <Mono>{r.version}</Mono>
          </NameLink>
          {r.name && (
            <>
              {' '}
              <Hint>{r.name}</Hint>
            </>
          )}
          {r.disabledAt && (
            <>
              {' '}
              <Tag>{V.disabledTag}</Tag>
            </>
          )}
        </span>
      ),
    },
    { key: 'prod', title: V.cols.product, dataIndex: 'product', width: 140 },
    {
      key: 'sig',
      title: V.cols.signature,
      width: 96,
      render: (_, r) => (
        <StatusDot tone={r.signedVerified ? 'success' : 'neutral'}>
          {r.signedVerified ? V.signed : V.unsigned}
        </StatusDot>
      ),
    },
    {
      key: 'svc',
      title: V.cols.services,
      width: 80,
      align: 'right',
      render: (_, r) => <span className="tabular-nums">{formatNumber(r.serviceCount)}</span>,
    },
    {
      key: 'deployment',
      phone: 'corner',
      title: L.title,
      width: 160,
      render: (_, row) => <VersionDeployment row={row} />,
    },
    {
      key: 'up',
      title: V.cols.upgradeFrom,
      width: 160,
      showFrom: 1360,
      render: (_, r) =>
        (r.upgradeFrom ?? []).length > 0 ? (
          <Mono>{r.upgradeFrom?.join(', ')}</Mono>
        ) : (
          msg.common.empty
        ),
    },
    {
      key: 'by',
      title: V.cols.creator,
      width: 120,
      showFrom: 1160,
      render: (_, r) => <Person name={r.createdBy} />,
    },
    {
      key: 'at',
      title: V.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    ...(importer.canManage || canStart
      ? [
          {
            key: 'ops',
            title: V.cols.actions,
            width: 144,
            render: (_: unknown, r: ProductVersionListItem) => (
              <RowActions
                actions={[
                  canStart &&
                    !r.disabledAt && {
                      key: 'project',
                      label: msg.delivery.create.deployVersion,
                      to: projectCreateHref(env, r.id),
                    },
                  importer.canManage &&
                    (r.disabledAt
                      ? {
                          key: 'enable',
                          label: V.enable,
                          onClick: () => toggle.mutate({ id: r.id, disabled: false }),
                        }
                      : {
                          key: 'disable',
                          label: V.disable,
                          onClick: () =>
                            void confirm({
                              title: V.disableTitle(`${r.product} ${r.version}`),
                              content: V.disableConfirm,
                              okText: V.disable,
                              onOk: () => toggle.mutateAsync({ id: r.id, disabled: true }),
                            }),
                        }),
                ]}
              />
            ),
          } satisfies Column<ProductVersionListItem>,
        ]
      : []),
  ]

  return (
    <>
      {view && (
        <Notice>{msg.delivery.catalog.selectVersion(msg.delivery.catalog.tabs[view])}</Notice>
      )}
      <DataTable<ProductVersionListItem>
        id="delivery.versions"
        columns={cols}
        data={query.isError ? undefined : query.data?.items}
        cursor={pager}
        noFoot={!query.isSuccess}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: V.noMatch } : { title: V.empty, description: V.emptyDesc }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: V.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          create: importer.create,
        }}
      />
      {importer.dialog}
    </>
  )
}
