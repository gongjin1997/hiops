import { useState, type ReactNode } from 'react'
import { Link } from '@/lib/router'

import { Info } from 'lucide-react'
import { msg } from '@/i18n'
import { useNavigation } from '@/lib/auth'
import { envHref, useCurrentEnvironment } from '@/lib/env'
import { useMedia } from '@/lib/compat/useMedia'
import { isApiError } from '@/lib/request/errors'
import { useRecentDeployments } from './recentDeployments'
import M from './deploymentMessages.json'
import {
  DataTable,
  ForbiddenState,
  NameLink,
  Panel,
  RefreshButton,
  StatusDot,
  Time,
  TIME_WIDTH,
  Tooltip,
  UpdatedAt,
} from '@/kit'

const P = msg.home.projects
const cols = msg.apps.stacks.cols
type Props = {
  env: string
  actor: string
  canDelivery: boolean
  prepare: ReactNode
  refresh?: ReactNode
  children: ReactNode
}

export function RecentCard(props: Props) {
  const { env, actor, canDelivery, children } = props
  const nav = useNavigation(env)
  const authorized =
    actor &&
    !nav.error &&
    nav.data?.environmentId === env &&
    nav.data.permissions.includes('deploy.record:read')
  const all = canDelivery && (
    <>
      {props.refresh}
      <Link
        to={envHref(env, 'delivery/projects')}
        className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
      >
        {P.viewAll}
      </Link>
    </>
  )
  if (!authorized)
    return (
      <Panel padding="none" title={P.title} extra={all}>
        {children}
      </Panel>
    )
  return <WithDeployments key={JSON.stringify([env, actor])} {...props} all={all} />
}

function WithDeployments({
  env,
  actor,
  canDelivery,
  children,
  prepare,
  all,
}: Props & { all: ReactNode }) {
  const [tab, setTab] = useState('projects')
  const narrow = useMedia('(max-width: 1359px)')
  const active = !canDelivery || tab === 'deployments'
  const current = useCurrentEnvironment()
  const query = useRecentDeployments(
    env,
    actor,
    active && !current.loading && current.env?.id === env,
  )
  const denied = isApiError(query.error) && [401, 403].includes(query.error.status)
  const extra = active
    ? !denied && (
        <>
          <Tooltip content={M.scope}>
            <span className="text-13 text-muted-foreground" tabIndex={0} aria-label={M.scope}>
              <Info size={14} aria-hidden />
            </span>
          </Tooltip>
          {!query.error && <UpdatedAt at={query.dataUpdatedAt} />}
          <RefreshButton onRefresh={() => void query.refetch()} refreshing={query.isFetching} />
          <Link
            to={envHref(env, 'apps/records')}
            className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
          >
            {M.list}
          </Link>
        </>
      )
    : all
  return (
    <Panel
      padding="none"
      aria-label={M.recent}
      title={canDelivery ? undefined : M.title}
      extra={canDelivery ? undefined : extra}
      tabs={
        canDelivery
          ? {
              items: [
                { key: 'projects', label: P.title },
                { key: 'deployments', label: M.title },
              ],
              active: tab,
              onChange: setTab,
              extra,
            }
          : undefined
      }
    >
      {!active ? (
        children
      ) : denied ? (
        <ForbiddenState />
      ) : (
        <DataTable
          variant="bare"
          noFoot
          ariaLabel={M.title}
          rowKey={(r) => r.key}
          query={query}
          data={query.error ? undefined : query.data?.rows}
          columns={[
            {
              key: 'name',
              title: cols.name,
              // 1280 宽下左栏内宽 623，收窄前四列以完整保留开始时间并消除横向滚动；1366 及以上首列弹性占满余宽
              ...(narrow ? { width: 128 } : {}),
              render: (_, r) => <NameLink to={r.to}>{r.title}</NameLink>,
            },
            { key: 'kind', title: M.kind, width: narrow ? 96 : 104, dataIndex: 'kind' },
            {
              key: 'service',
              title: cols.service,
              width: narrow ? 92 : 116,
              ellipsis: true,
              dataIndex: 'service',
            },
            {
              key: 'status',
              title: cols.status,
              width: narrow ? 100 : 116,
              render: (_, r) => <StatusDot tone={r.tone}>{r.label}</StatusDot>,
            },
            {
              key: 'start',
              title: M.started,
              width: TIME_WIDTH,
              render: (_, r) => <Time value={r.at} />,
            },
          ]}
          empty={{
            compact: true,
            title: query.data?.hasDeployments ? M.missing : M.empty,
            description: query.data?.hasDeployments ? M.scope : undefined,
            action: query.data?.hasDeployments === false && prepare,
          }}
        />
      )}
    </Panel>
  )
}
