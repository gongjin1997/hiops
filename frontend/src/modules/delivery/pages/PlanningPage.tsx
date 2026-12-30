// 跨版本提前准备与工程内编辑共用同一套表单。
import { msg } from '@/i18n'
import { hueOf } from '@/lib/kind'
import { useCursorPager, useListState } from '@/lib/list'
import { useVersionImport } from '../sections/useVersionImport'
import { planHref, projectCreateHref } from '@/lib/env/product'
import { usePermissions } from '@/lib/auth'
import { VersionField } from '../sections/VersionField'
import { useRequiredEnvId } from '@/lib/env'
import { useSectionPanel } from '@/lib/env/useSectionPanel'
import { useNavigate, useSearchParams } from '@/lib/router'
import { labelOf } from '@/lib/status'
import {
  Button,
  EmptyState,
  type Column,
  DataTable,
  Mono,
  Panel,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { useVersionPage, useDeliveryParamHistory, type ParamHistoryEntry } from '../api'
import { revisionLabel } from '../specFields'
import R from '../planMessages.json'
import { PlanWorkspace, PlanningTabs } from '../sections/PlanWorkspace'

const P = msg.delivery.params
const encryptedValue = <Tag>{P.sensitive}</Tag>
function historyValue(row: ParamHistoryEntry, value?: string) {
  if (!value) return msg.common.empty
  if (row.sensitive) return encryptedValue
  const label =
    row.category === 'spec' && row.paramKey === R.resourceKey ? revisionLabel(value) : value
  return (
    <span title={label}>
      <Mono>{label ?? msg.common.empty}</Mono>
    </span>
  )
}

function ParamHistory({ env }: { env: string }) {
  const list = useListState({ filterKeys: ['category'] })
  const category = list.filters.category
  const history = useDeliveryParamHistory(env, {
    category,
    q: list.q || undefined,
    before: list.before || undefined,
  })
  const pager = useCursorPager(list, history.data?.nextCursor)
  // 默认列在 1280 宽下放得下（DESIGN.md「表格」）：参数名占剩余宽度，变更前后的值定宽省略，悬停看全文
  const historyCols: Column<ParamHistoryEntry>[] = [
    {
      key: 'at',
      title: P.historyCols.at,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'cat',
      title: P.historyCols.category,
      width: 104,
      render: (_, r) => (
        <Tag hue={hueOf('param', r.category)}>
          {labelOf(P.historyCategory, r.category, 'delivery.paramCategory')}
        </Tag>
      ),
    },
    {
      key: 'sc',
      title: P.historyCols.scope,
      width: 116,
      maxWidth: 200,
      render: (_, r) =>
        r.serviceName ||
        (r.scope === 'environment' ? P.tabs.environment : r.scope || msg.common.empty),
    },
    { key: 'k', title: P.historyCols.key, render: (_, r) => <Mono>{r.paramKey}</Mono> },
    {
      key: 'act',
      title: P.historyCols.action,
      width: 72,
      render: (_, r) => (
        <Tag hue={hueOf('change', r.action)}>
          {labelOf(P.historyAction, r.action, 'delivery.paramAction')}
        </Tag>
      ),
    },
    {
      key: 'old',
      title: P.historyCols.oldValue,
      width: 120,
      maxWidth: 300,
      ellipsis: true,
      render: (_, r) => historyValue(r, r.oldValue),
    },
    {
      key: 'new',
      title: P.historyCols.newValue,
      width: 120,
      maxWidth: 300,
      ellipsis: true,
      render: (_, r) => historyValue(r, r.newValue),
    },
    {
      key: 'actor',
      title: P.historyCols.actor,
      width: 104,
      render: (_, r) => r.actorName || r.actorId || msg.common.empty,
    },
  ]

  return (
    <DataTable<ParamHistoryEntry>
      id="delivery.paramHistory"
      toolbar={{
        search: { value: list.q, onChange: list.setQ, placeholder: P.search },
        filters: [
          {
            key: 'cat',
            label: P.historyCols.category,
            value: category,
            onChange: (v) => list.setFilter('category', v),
            options: [
              { value: 'site_plan', label: P.historyCategory.site_plan },
              { value: 'spec', label: P.historyCategory.spec },
            ],
          },
        ],
        filtered: list.filtered,
        onReset: list.reset,
        updatedAt: history.dataUpdatedAt,
        onRefresh: () => void history.refetch(),
        refreshing: history.isFetching,
      }}
      variant="bare"
      columns={historyCols}
      data={history.data?.items}
      rowKey={(r) => r.id}
      query={history}
      cursor={pager}
      empty={{ title: P.historyEmpty, description: P.historyEmptyDesc }}
    />
  )
}

export function PlanningPage({ tab = 'plan' }: { tab?: string }) {
  const env = useRequiredEnvId()
  return <Planning key={env} env={env} tab={tab} />
}

function Planning({ env, tab }: { env: string; tab: string }) {
  const [query, setQuery] = useSearchParams()
  const importer = useVersionImport(env, { onImported: (versionId) => setQuery({ versionId }) })
  const id = query.get('versionId') ?? ''
  const panel = useSectionPanel(env, 'delivery.projects', 'planning')
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const history = tab === 'history'
  const versions = useVersionPage(env, '', '', { enabled: !history, versionId: id })
  const page = versions.data
  const selected = id
    ? page?.items.find((v) => v.id === id)
    : page?.items.length === 1 && !page.nextCursor
      ? page.items[0]
      : undefined
  const choices = !history && (!!id || !!page?.items.length)
  const D = msg.delivery.sitePlan
  return (
    <Panel padding="none" {...panel}>
      <div className="flex flex-wrap items-center gap-3 px-4 pt-3">
        {choices && (
          <div className="w-60 max-w-full">
            <VersionField
              env={env}
              aria-label={P.version}
              placeholder={P.version}
              value={selected?.id}
              current={selected}
              first={!id ? page : undefined}
              loading={versions.isLoading}
              onChange={(versionId) => setQuery(versionId ? { versionId } : {})}
            />
          </div>
        )}
        <PlanningTabs
          tab={tab}
          history
          onChange={(next) => navigate(planHref(env, id || selected?.id, next))}
        />
        {!history &&
          selected &&
          !selected.disabledAt &&
          !versions.error &&
          !perms.error &&
          perms.has('delivery.project:write') && (
            <Button
              className="ml-auto"
              onClick={() => navigate(projectCreateHref(env, selected.id))}
            >
              {msg.delivery.create.deployVersion}
            </Button>
          )}
      </div>
      {history ? (
        <ParamHistory env={env} />
      ) : !selected && versions.isSuccess ? (
        id ? (
          <EmptyState
            title={D.unavailable}
            action={<Button onClick={() => setQuery({})}>{D.reselect}</Button>}
          />
        ) : choices ? (
          <EmptyState title={P.selectVersion} />
        ) : (
          <EmptyState
            title={P.noVersionTitle}
            description={importer.button ? P.noVersionDesc : msg.delivery.create.askAdmin}
            action={importer.button}
          />
        )
      ) : (
        <PlanWorkspace env={env} tab={tab} selected={selected} versions={versions} />
      )}
      {importer.dialog}
    </Panel>
  )
}
