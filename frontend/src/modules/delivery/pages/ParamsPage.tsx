// 跨版本提前准备与工程内编辑共用同一套表单。
import { msg } from '@/i18n'
import { hueOf } from '@/lib/kind'
import { useCursorPager, useListState } from '@/lib/list'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useSearchParams } from '@/lib/router'
import { labelOf } from '@/lib/status'
import { type Column, DataTable, Mono, Panel, Tag, Time, TIME_WIDTH } from '@/kit'
import { useDeliveryParamHistory, type ParamHistoryEntry } from '../api'
import { revisionLabel } from '../specFields'
import R from '../planMessages.json'
import { PlanWorkspace } from '../sections/PlanWorkspace'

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

export function ParamsPage({ tab = 'plan' }: { tab?: string }) {
  const env = useRequiredEnvId()
  const [query, setQuery] = useSearchParams()
  const id = query.get('versionId') ?? ''
  const base = envHref(env, 'delivery/params')
  const link = (part: string) =>
    base + part + (id ? '?' + new URLSearchParams({ versionId: id }).toString() : '')
  return (
    <Panel
      key={env}
      padding="none"
      tabs={{
        active: tab,
        items: [
          { key: 'plan', label: P.tabs.plan, to: link('') },
          { key: 'environment', label: P.tabs.environment, to: link('/environment') },
          { key: 'service', label: P.tabs.service, to: link('/service') },
          { key: 'history', label: P.tabs.history, to: link('/history') },
        ],
      }}
    >
      {tab === 'history' ? (
        <ParamHistory env={env} />
      ) : (
        <PlanWorkspace
          env={env}
          tab={tab}
          selectedVersionId={id}
          setSelectedVersionId={(versionId) => setQuery(versionId ? { versionId } : {})}
        />
      )}
    </Panel>
  )
}
