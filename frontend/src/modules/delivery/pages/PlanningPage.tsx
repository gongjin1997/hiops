// 跨版本提前准备与工程内编辑共用同一套表单。
import { msg } from '@/i18n'
import { hueOf } from '@/lib/kind'
import { useCursorPager, useListState } from '@/lib/list'
import { useVersionImport } from '../sections/useVersionImport'
import { planHref } from '@/lib/env/product'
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
  Toolbar,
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
      width: 96,
      render: (_, r) => (
        <Tag hue={hueOf('param', r.category)}>
          {labelOf(P.historyCategory, r.category, 'delivery.paramCategory')}
        </Tag>
      ),
    },
    {
      key: 'sc',
      title: P.historyCols.scope,
      width: 148,
      maxWidth: 300,
      ellipsis: true,
      render: (_, r) => {
        const text = r.product + ' / ' + (r.serviceName || P.tabs.environment)
        return <span title={text}>{text}</span>
      },
    },
    {
      key: 'k',
      phone: 'title',
      title: P.historyCols.key,
      render: (_, r) => <Mono>{r.paramKey}</Mono>,
    },
    {
      key: 'act',
      title: P.historyCols.action,
      width: 72,
      render: (_, r) => labelOf(P.historyAction, r.action, 'delivery.paramAction'),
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
      width: 96,
      render: (_, r) => r.actorName || r.actorId || msg.common.empty,
    },
  ]

  return (
    <DataTable<ParamHistoryEntry>
      id="delivery.paramHistory"
      toolbar={{
        search: { value: list.q, onChange: list.setQ, placeholder: P.historySearch },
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
      flexMinWidth={144}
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
  const history = tab === 'history'
  const versions = useVersionPage(env, '', '', { enabled: !history, versionId: id })
  const page = versions.data
  // 没指定版本时先打开最近引入、还在用的那个，进来就看得到规划，不用先选一次
  const selected = id
    ? page?.items.find((v) => v.id === id)
    : (page?.items.find((v) => !v.disabledAt) ?? page?.items[0])
  const choices = !history && (!!id || !!page?.items.length)
  const D = msg.delivery.sitePlan
  const go = (next: string) => navigate(planHref(env, id || selected?.id, next))
  const head = (
    <div className="flex flex-wrap items-center gap-3">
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
      <PlanningTabs tab={tab} history onChange={go} />
    </div>
  )
  // 有规划内容时这一行由工作区画，和刷新、重新部署排在一起
  const working = !history && (!!selected || !versions.isSuccess)
  return (
    <Panel padding="none" {...panel}>
      {!working && <Toolbar lead={head} />}
      {history ? (
        <ParamHistory env={env} />
      ) : !selected && versions.isSuccess ? (
        id ? (
          <EmptyState
            title={D.unavailable}
            action={<Button onClick={() => setQuery({})}>{D.reselect}</Button>}
          />
        ) : (
          <EmptyState
            title={P.noVersionTitle}
            description={importer.button ? P.noVersionDesc : msg.delivery.create.askAdmin}
            action={importer.button}
          />
        )
      ) : (
        <PlanWorkspace
          env={env}
          tab={tab}
          onTab={go}
          head={head}
          selected={selected}
          versions={versions}
        />
      )}
      {importer.dialog}
    </Panel>
  )
}
