// 集成配置（页面设计「集成配置」，对象详情模式）只在有外部连接的分区显示状态点。
// 不另设“状态总览”：状态直接挂在导航上，测试连接和结果在各分区里；旧地址 overview 转到对象存储。
import { Navigate, useLocation, useParams } from '@/lib/router'

import { isApiError } from '@/lib/request/errors'
import { notify as N } from '../integrationMessages.json'
import { useNotificationChannels } from '../useNotificationChannels'
import { errorNumber, summaryStatus } from '../notifications'
import { NotificationSection } from '../sections/NotificationSection'
import s from '../admin.module.css'
import { msg } from '@/i18n'
import { statusOf as libStatusOf } from '@/lib/status'
import { usePageCrumbs } from '@/lib/page/meta'
import { useIntegrationsStatus } from '../api'
import {
  IntegrationsSSOSection,
  IntegrationsUpstreamsSection,
} from '../sections/IntegrationsPlatformSection'
import {
  IntegrationsRuntimeSection,
  IntegrationsSecuritySection,
} from '../sections/IntegrationsSecurityRuntimeSection'
import {
  IntegrationsRegistrySection,
  IntegrationsStorageSection,
} from '../sections/IntegrationsStorageSection'
import {
  BlockState,
  Button,
  CopyText,
  ForbiddenState,
  Loading,
  NotFound,
  Notice,
  SectionNav,
  SplitPanel,
} from '@/kit'

const T = msg.admin.integrations.tabs
const SECTIONS = ['storage', 'registry', 'upstreams', 'sso', 'security', 'runtime'] as const
type IntegrationSection = (typeof SECTIONS)[number]
const base = '/console/admin/integrations'

export function IntegrationsPage() {
  const { section = 'storage' } = useParams()
  const status = useIntegrationsStatus()
  const { state } = useLocation()
  const statusDenied = isApiError(status.error) && status.error.status === 403
  const model = useNotificationChannels(statusDenied)
  const notify = section === 'notify'
  const denied = model.denied
  const visible = !denied && !!model.list
  const known = SECTIONS.includes(section as IntegrationSection)
  const sec = section as IntegrationSection

  usePageCrumbs([known ? { label: T[sec] } : notify && visible && { label: N.title }])

  if (section === 'overview') return <Navigate to={`${base}/storage`} replace />
  if (notify && model.unavailable && !denied)
    return <Navigate to={`${base}/storage`} replace state={{ notifyClosed: true }} />
  if (!known && !notify) return <NotFound />

  const statusOf = (key: IntegrationSection) => {
    if (status.error || key === 'security' || key === 'runtime') return
    const value = status.data?.integrations?.[key]?.status
    return value ? libStatusOf('integration', value) : undefined
  }
  const item = (key: IntegrationSection) => ({
    key,
    label: T[key],
    to: `${base}/${key}`,
    status: statusOf(key),
  })

  const summary =
    model.list && !model.error && !status.error && !model.refreshing && !status.isFetching
      ? summaryStatus(
          status.data?.integrations?.notify?.status,
          model.list.items,
          !!model.attempt && (model.attempt.busy || model.attempt.result?.status !== 'succeeded'),
        )
      : undefined
  const notificationItems = visible
    ? [
        {
          key: 'notify',
          label: N.title,
          to: `${base}/notify`,
          status: summary ? libStatusOf('integration', summary) : undefined,
        },
      ]
    : []
  const statusFailed = !notify && !!status.error && !statusDenied
  const retry = (
    <Button
      variant="outline"
      size="sm"
      onClick={() => {
        if (statusFailed && !model.error) void status.refetch()
        else void model.refresh()
      }}
      loading={model.refreshing || status.isFetching}
    >
      {msg.common.retry}
    </Button>
  )
  const requestId = errorNumber(model.error)
  return (
    <SplitPanel
      side={
        <>
          <SectionNav
            label={msg.shell.nav['admin.integrations']}
            active={sec}
            groups={[
              {
                items: [item('storage'), item('registry'), item('upstreams')],
              },
              { items: [item('sso'), ...notificationItems, item('security'), item('runtime')] },
            ]}
          />
          {(statusFailed || (!notify && !denied && !!model.error)) && (
            <Notice type="error" action={retry}>
              {statusFailed ? msg.admin.integrations.statusUnavailable : N.unavailable}
            </Notice>
          )}
        </>
      }
    >
      {sec === 'storage' && state?.notifyClosed && <Notice>{N.closed}</Notice>}
      {notify &&
        (denied ? (
          <ForbiddenState description={N.denied} />
        ) : model.list ? (
          <NotificationSection model={model} list={model.list} statusError={!!status.error} />
        ) : model.error ? (
          <BlockState
            title={msg.common.errors.readFailed}
            description={
              <>
                {N.unavailable} {requestId && <CopyText value={requestId} />}
              </>
            }
            action={retry}
          />
        ) : (
          <div className={s.section} aria-busy aria-label={msg.common.loading}>
            <Loading rows={5} />
          </div>
        ))}
      {sec === 'storage' && <IntegrationsStorageSection />}
      {sec === 'registry' && <IntegrationsRegistrySection />}
      {sec === 'upstreams' && <IntegrationsUpstreamsSection />}
      {sec === 'sso' && <IntegrationsSSOSection />}
      {sec === 'security' && <IntegrationsSecuritySection />}
      {sec === 'runtime' && <IntegrationsRuntimeSection />}
    </SplitPanel>
  )
}
