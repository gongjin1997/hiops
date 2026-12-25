// 主机详情（页面设计「主机资产」，对象详情模式）：左栏是这台主机的摘要、操作和分区导航，右栏是所选分区。
import { useMemo } from 'react'
import { ChevronDown, Pencil } from 'lucide-react'
import { ChannelTags } from '@/domain/HostPicker/ChannelTags'
import { msg } from '@/i18n'
import {
  ActionMenu,
  Button,
  CopyText,
  ErrorState,
  Loading,
  NotFound,
  Notice,
  ObjectGone,
  ObjectSummary,
  Panel,
  PaneSection,
  SectionNav,
  SplitPanel,
  Status,
} from '@/kit'
import { normalizeEnvClass, envHref, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { Navigate, useParams } from '@/lib/router'
import { useHost, useMasterData, useTopology } from '../api'
import { useHostWriteAccess } from '../hostForms'
import M from '../hostMessages.json'
import { History } from '../hosts/detail/History'
import { Overview } from '../hosts/detail/Overview'
import { Processes } from '../hosts/detail/Processes'
import { Runs } from '../hosts/detail/Runs'
import { Services } from '../hosts/detail/Services'
import { Usage } from '../hosts/detail/Usage'
import { hostActions } from '../hosts/hostActions'
import { useHostIntent } from '../hosts/useHostIntent'
import { levelKind } from '../places'

const D = msg.assets.hostDetail
const SECTIONS = ['overview', 'services', 'processes', 'runs', 'usage', 'history'] as const
type Section = (typeof SECTIONS)[number]

export function HostDetailPage() {
  const env = useRequiredEnvId()
  const { id = '' } = useParams()
  // 换主机就重新开始，不把上一台的表单带过来
  return <HostDetail key={JSON.stringify([env, id])} env={env} id={id} />
}

function HostDetail({ env, id }: { env: string; id: string }) {
  const { section = 'overview' } = useParams()
  const { env: environment } = useCurrentEnvironment()
  const query = useHost(env, id)
  const canWrite = useHostWriteAccess(env)
  const topology = useTopology(env)
  const master = useMasterData(env, canWrite)
  const host = query.data
  const known = SECTIONS.includes(section as Section)
  const current = section as Section
  const base = envHref(env, `assets/hosts/${enc(id)}`)

  usePageCrumbs([
    host && { label: host.hostName, to: `${base}/overview` },
    known && { label: D.tabs[current] },
  ])
  const intent = useHostIntent({
    env,
    hosts: host && [host],
    readable: !query.error,
    canWrite,
    master: master.data,
    topology: topology.data,
  })
  const nodeKind = useMemo(
    () => levelKind(topology.data?.find((n) => n.id === host?.topologyNodeId)?.level),
    [topology.data, host?.topologyNodeId],
  )

  // 执行通道并进了概览，旧地址带过去
  if (section === 'channels') return <Navigate to={`${base}/overview`} replace />
  if (!known) return <NotFound />
  if (query.isLoading)
    return (
      <Panel padding="none">
        <PaneSection>
          <Loading />
        </PaneSection>
      </Panel>
    )
  // 重读时网络或服务端出错，已经读到的内容和没提交的表单都留着
  const failed = query.error
  const keep = !!host && isApiError(failed) && (failed.status === 0 || failed.status >= 500)
  if (failed ? isApiError(failed) && failed.status === 404 : host?.id !== id)
    return <ObjectGone what={D.what} listLabel={D.list} listTo={envHref(env, 'assets/hosts')} />
  if (failed && !keep)
    return (
      <Panel padding="none">
        <ErrorState error={failed} onRetry={() => void query.refetch()} />
      </Panel>
    )
  if (!host) return null

  const production =
    normalizeEnvClass(environment?.class) === 'production' ? environment?.name || env : undefined
  const [first, ...more] = canWrite
    ? hostActions(host, (it) => intent.start(host, it), production)
    : []
  const using = host.activeRequest

  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            kind="host"
            name={host.hostName}
            meta={<CopyText value={host.address} />}
            facts={[
              {
                label: D.overview.lifecycle,
                value: <Status domain="hostLifecycle" value={host.lifecycleStatus} />,
              },
              { label: msg.assets.hosts.cols.channel, value: <ChannelTags host={host} /> },
              ...(using
                ? [{ label: D.usage.user, value: using.requesterName || using.requester }]
                : []),
            ]}
            actions={
              first && (
                <>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={first.onClick}
                    disabled={first.disabled}
                  >
                    {first.key === 'edit' && <Pencil aria-hidden />}
                    {first.label}
                  </Button>
                  {more.length > 0 && (
                    <ActionMenu align="start" items={more}>
                      <Button size="sm" variant="outline">
                        {msg.common.more}
                        <ChevronDown aria-hidden />
                      </Button>
                    </ActionMenu>
                  )}
                </>
              )
            }
          />
          <SectionNav
            label={host.hostName}
            active={current}
            groups={[
              { items: SECTIONS.map((k) => ({ key: k, label: D.tabs[k], to: `${base}/${k}` })) },
            ]}
          />
        </>
      }
    >
      {failed && (
        <div className="shrink-0 px-5 pt-5 max-md:px-4">
          <Notice
            type="error"
            action={
              <Button variant="outline" size="sm" onClick={() => void query.refetch()}>
                {M.load}
              </Button>
            }
          >
            {M.readError}
          </Notice>
        </div>
      )}
      {current === 'overview' && <Overview env={env} host={host} nodeKind={nodeKind} />}
      {current === 'services' && <Services env={env} host={host} />}
      {current === 'processes' && <Processes env={env} host={host} />}
      {current === 'runs' && <Runs env={env} host={host} />}
      {current === 'usage' && <Usage env={env} host={host} />}
      {current === 'history' && <History env={env} id={host.id} />}
      {intent.dialog}
    </SplitPanel>
  )
}
