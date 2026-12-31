// 集成配置（页面设计「集成配置」，对象详情模式）只在有外部连接的分区显示状态点。
import { useParams } from '@/lib/router'

import { isApiError, errorRequestId } from '@/lib/request/errors'
import { notify as N } from '../integrationMessages.json'
import { useNotificationChannels } from '../useNotificationChannels'
import { summaryStatus } from '../notifications'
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
import { PlatformRegistrySection } from '../sections/RegistrySections'
import { ObjectStores } from '../fileStores/ObjectStores'
import {
  ErrorState,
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
  const sec = section === 'notify' ? section : SECTIONS.find((key) => key === section)
  return sec ? <IntegrationDetails sec={sec} /> : <NotFound />
}

function IntegrationDetails({ sec }: { sec: IntegrationSection | 'notify' }) {
  const status = useIntegrationsStatus()
  const statusDenied = isApiError(status.error) && status.error.status === 403
  const model = useNotificationChannels(statusDenied)
  const notify = sec === 'notify'
  const denied = model.denied
  const visible = !denied && !!model.list
  usePageCrumbs([notify ? visible && { label: N.title } : { label: T[sec] }])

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
      variant="link"
      onClick={() => {
        if (statusFailed && !model.error) void status.refetch()
        else void model.refresh()
      }}
      loading={model.refreshing || status.isFetching}
    >
      {msg.common.retry}
    </Button>
  )
  const requestId = errorRequestId(model.error)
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
            <div className="px-3 pb-3 max-md:pt-3">
              <Notice type="error" action={retry}>
                {statusFailed ? msg.admin.integrations.statusUnavailable : N.unavailable}
              </Notice>
            </div>
          )}
        </>
      }
    >
      {notify &&
        (denied ? (
          <ForbiddenState description={N.denied} />
        ) : model.list ? (
          <NotificationSection model={model} list={model.list} statusError={!!status.error} />
        ) : model.error ? (
          <ErrorState
            error={model.error}
            description={
              <>
                {N.unavailable} {requestId && <CopyText value={requestId} />}
              </>
            }
            onRetry={() => void model.refresh()}
          />
        ) : (
          <div className={s.section} aria-busy aria-label={msg.common.loading}>
            <Loading rows={5} />
          </div>
        ))}
      {sec === 'storage' && <ObjectStores />}
      {sec === 'registry' && <PlatformRegistrySection />}
      {sec === 'upstreams' && <IntegrationsUpstreamsSection />}
      {sec === 'sso' && <IntegrationsSSOSection />}
      {sec === 'security' && <IntegrationsSecuritySection />}
      {sec === 'runtime' && <IntegrationsRuntimeSection />}
    </SplitPanel>
  )
}
