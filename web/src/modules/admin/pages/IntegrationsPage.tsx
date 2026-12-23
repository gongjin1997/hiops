// 集成配置（docs/design/页面设计.md 7.10，P3）：左栏分组导航承载常驻配置分区和已开放的通知渠道，每项右侧一个状态点（未配置、已配置未测试、测试通过、测试失败）。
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
  IntegrationsSaltSection,
  IntegrationsSSOSection,
  IntegrationsUpstreamsSection,
} from '../sections/IntegrationsPlatformSection'
import {
  IntegrationsRuntimeSection,
  IntegrationsSecuritySection,
} from '../sections/IntegrationsSecurityRuntimeSection'
import {
  IntegrationsDeliverySection,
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
const SECTIONS = [
  'storage',
  'registry',
  'delivery',
  'salt',
  'upstreams',
  'sso',
  'security',
  'runtime',
] as const
type IntegrationSection = (typeof SECTIONS)[number]
const base = '/console/admin/integrations'

// 分区对应的集成状态键；对象存储一个分区管两个连接（平台默认、软件仓库），取更需要处理的那个。
const STATUS_KEYS: Record<IntegrationSection, string[]> = {
  storage: ['storage', 'softwareStorage'],
  registry: ['registry'],
  delivery: ['delivery'],
  salt: ['salt'],
  upstreams: ['upstreams'],
  sso: ['sso'],
  security: ['security'],
  runtime: ['runtime'],
}
const RANK: Record<string, number> = {
  test_failed: 3,
  configured_untested: 2,
  configured_tested: 1,
  unconfigured: 0,
}

export function IntegrationsPage() {
  const { section = 'storage' } = useParams()
  const status = useIntegrationsStatus()
  const { state } = useLocation()
  const model = useNotificationChannels(isApiError(status.error) && status.error.status === 403)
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
    const all = status.data?.integrations
    if (!all) return undefined
    const found = STATUS_KEYS[key].map((k) => all[k]?.status).filter((x): x is string => !!x)
    if (found.length === 0) return undefined
    // 有一个连接测试失败或未测试就按它显示；都没配才算未配置；配了的都通过才算通过。
    const worst = found.reduce((a, b) => ((RANK[b] ?? 0) > (RANK[a] ?? 0) ? b : a))
    return libStatusOf('integration', worst)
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
  const retry = (
    <Button
      variant="outline"
      size="sm"
      onClick={() => void model.refresh()}
      loading={model.refreshing}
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
                items: [
                  item('storage'),
                  item('registry'),
                  item('delivery'),
                  item('salt'),
                  item('upstreams'),
                ],
              },
              { items: [item('sso'), ...notificationItems, item('security'), item('runtime')] },
            ]}
          />
          {!notify && !denied && !!model.error && (
            <Notice type="error" action={retry}>
              {N.unavailable}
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
      {sec === 'delivery' && <IntegrationsDeliverySection />}
      {sec === 'salt' && <IntegrationsSaltSection />}
      {sec === 'upstreams' && <IntegrationsUpstreamsSection />}
      {sec === 'sso' && <IntegrationsSSOSection />}
      {sec === 'security' && <IntegrationsSecuritySection />}
      {sec === 'runtime' && <IntegrationsRuntimeSection />}
    </SplitPanel>
  )
}
