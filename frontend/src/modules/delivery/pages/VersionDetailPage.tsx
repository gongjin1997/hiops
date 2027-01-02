// 产品版本详情（页面设计「产品版本」，对象详情模式）：左栏只读版本摘要，右栏按页签查看服务与依赖、参数定义、脚本登记、制品与版本差异。
import { useState } from 'react'
import { hueOf } from '@/lib/kind'
import { VersionField } from '../sections/VersionField'
import { softwareCatalog } from '@/domain/RepositoryFiles/catalog'
import { useAction } from '@/lib/query/action'
import { usePermissions } from '@/lib/auth'
import { projectLink } from '@/domain/Project/projectEntry'
import { planHref, serviceHref } from '@/lib/env/product'
import { VersionServices } from '../sections/VersionServices'
import { useNavigate, useSearchParams, useParams } from '@/lib/router'

import { usePageCrumbs } from '@/lib/page/meta'
import { msg } from '@/i18n'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  registerVersionArtifacts,
  useVersionPage,
  useProductVersion,
  useVersionDiff,
  type ArtifactEntry,
  type ParamDefinition,
  type VersionFile,
} from '../api'
import { parameterDisplay } from '../parameterDisplay'
import { VersionScriptDiff } from '../sections/VersionScriptDiff'
import L from '../versionScriptDiff.json'
import { VersionScripts } from '../sections/VersionScripts'
import { labelOf } from '@/lib/status'
import s from '../delivery.module.css'
import {
  Bytes,
  type Column,
  CopyText,
  DataTable,
  Digits,
  EmptyState,
  ErrorState,
  ForbiddenState,
  Loading,
  NotFound,
  Mono,
  Notice,
  ObjectSummary,
  PageLoading,
  Panel,
  Person,
  SectionTitle,
  Button,
  SplitPanel,
  Status,
  StatusDot,
  Tag,
  Time,
} from '@/kit'

const D = msg.delivery
const V = D.versions

function RegisterArtifacts({ env, versionId }: { env: string; versionId: string }) {
  const action = useAction(() => registerVersionArtifacts(env, versionId), {
    invalidate: [softwareCatalog(env)],
    success: ({ items, total }) =>
      D.artifacts.registeredArtifacts(total, items.filter((item) => item.reused).length),
  })
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <span className="min-w-0 flex-1 text-muted-foreground">{D.artifacts.help}</span>
      <Button variant="outline" loading={action.isPending} onClick={() => action.mutate()}>
        {D.artifacts.registerArtifacts}
      </Button>
    </div>
  )
}

export function VersionDetailPage() {
  const env = useRequiredEnvId()
  const { id, tab = 'services' } = useParams<{ id: string; tab?: string }>()
  const [search] = useSearchParams()
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const service = search.get('service') || undefined
  const [selectedId, setCompareId] = useState<string | undefined>(undefined)

  const ver = useProductVersion(id)
  const options = useVersionPage(env, '', '', { enabled: tab === 'diff' })
  const compareId = tab === 'diff' && !options.error && selectedId !== id ? selectedId : undefined
  const diff = useVersionDiff(compareId, id)

  usePageCrumbs([ver.data && { label: ver.data.version }])

  if (ver.isLoading) return <PageLoading split />
  if (ver.error || !ver.data) {
    return <ErrorState error={ver.error} onRetry={() => void ver.refetch()} />
  }

  if (!['services', 'checks', 'instances', 'params', 'scripts', 'artifacts', 'diff'].includes(tab))
    return <NotFound />
  if (ver.data.id !== id)
    return (
      <ErrorState error={new Error(D.catalog.versionChanged)} onRetry={() => void ver.refetch()} />
    )
  const pv = ver.data
  const base = envHref(env, `delivery/versions/${enc(pv.id)}`)

  // 详情右栏的表没有列设置，列要在 1280 宽（右栏约 720）下全部放得下：列按页面设计「产品版本」取，宽度收紧
  const paramCols: Column<ParamDefinition>[] = [
    { key: 'key', title: V.paramCols.key, width: 152, render: (_, r) => <Mono>{r.key}</Mono> },
    {
      key: 'scope',
      title: V.paramCols.scope,
      width: 104,
      render: (_, r) =>
        r.scope === 'service' && r.service
          ? [r.service, r.targetKind && V.mode[r.targetKind]].filter(Boolean).join(' · ')
          : labelOf(V.paramScope, r.scope, 'delivery.paramScope'),
    },
    {
      key: 'type',
      title: V.paramCols.type,
      width: 112,
      render: (_, r) => labelOf(V.paramType, r.type, 'delivery.paramType'),
    },
    {
      key: 'req',
      title: V.paramCols.required,
      width: 64,
      render: (_, r) => (r.required ? msg.common.yes : msg.common.no),
    },
    {
      key: 'def',
      title: V.paramCols.default,
      width: 96,
      render: (_, r) => {
        const { sensitive, hasValue, value } = parameterDisplay(r)
        if (sensitive) return hasValue ? D.params.sensitive : D.params.notSet
        return value ? <Mono>{value}</Mono> : msg.common.empty
      },
    },
    { key: 'desc', title: V.paramCols.description, width: 160, dataIndex: 'description' },
  ]

  const hasImages = pv.artifacts?.some((item) => item.image_digest)
  const artifactCols: Column<ArtifactEntry>[] = [
    { key: 'name', title: V.artifactCols.name, dataIndex: 'name' },
    {
      key: 'svc',
      title: V.artifactCols.service,
      dataIndex: 'service_name',
      width: 96,
      maxWidth: 144,
    },
    {
      key: 'type',
      title: V.artifactCols.type,
      width: 80,
      render: (_, r) => (
        <Tag hue={hueOf('artifact', r.type)}>
          {labelOf(V.artifactType, r.type, 'delivery.artifactType')}
        </Tag>
      ),
    },
    {
      key: 'ver',
      title: V.artifactCols.version,
      width: 84,
      maxWidth: 120,
      render: (_, r) => <Digits>{r.version}</Digits>,
    },
    {
      key: 'sha',
      title: V.artifactCols.digest,
      width: hasImages ? 182 : 120,
      render: (_, r) => (
        <div className="flex flex-col gap-1">
          <span className="flex items-center gap-1">
            {hasImages && V.artifactCols.file}
            <CopyText value={r.checksum_sha256} head={5} tail={3} />
          </span>
          {r.image_digest && (
            <span className="flex items-center gap-1">
              {V.artifactCols.image}
              <CopyText value={r.image_digest} head={10} tail={3} />
            </span>
          )}
        </div>
      ),
    },
    {
      key: 'sz',
      title: V.artifactCols.size,
      width: 108,
      align: 'right',
      render: (_, r) => <Bytes value={r.size} />,
    },
  ]

  const fileCols: Column<VersionFile>[] = [
    { key: 'svc', title: V.fileCols.service, dataIndex: 'serviceName', width: 112 },
    {
      key: 'kind',
      title: V.fileCols.kind,
      width: 96,
      render: (_, r) => (
        <Tag hue={hueOf('artifact', r.kind)}>
          {labelOf(V.fileKind, r.kind, 'delivery.fileKind')}
        </Tag>
      ),
    },
    { key: 'path', title: V.fileCols.path, render: (_, r) => <Mono>{r.relPath}</Mono> },
    {
      key: 'sha',
      title: V.fileCols.digest,
      width: 120,
      render: (_, r) => <CopyText value={r.sha256} head={5} tail={3} />,
    },
    {
      key: 'sz',
      title: V.fileCols.size,
      width: 108,
      align: 'right',
      render: (_, r) => <Bytes value={r.sizeBytes} />,
    },
  ]

  const comparable = options.data?.items.some((v) => v.id !== pv.id) || options.data?.nextCursor
  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={
              <>
                {pv.name || pv.product} <Digits>{pv.version}</Digits>
              </>
            }
            actions={
              !perms.error && (
                <>
                  {!pv.disabledAt && projectLink(env, perms, { versionId: pv.id })}
                  {perms.has('delivery.param:read') && (
                    <Button variant="outline" onClick={() => navigate(planHref(env, pv.id))}>
                      {D.sections.planning}
                    </Button>
                  )}
                </>
              )
            }
            meta={
              <div className="flex flex-wrap items-center gap-2">
                {pv.disabledAt && <Tag>{V.disabledTag}</Tag>}
                <StatusDot tone={pv.signedVerified ? 'success' : 'neutral'}>
                  {pv.signedVerified ? V.signed : V.unsigned}
                </StatusDot>
              </div>
            }
            facts={[
              ...(pv.name ? [{ label: V.facts.product, value: pv.product }] : []),
              {
                label: V.facts.digest,
                value: <CopyText value={pv.manifestSha256} head={8} tail={4} />,
              },
              {
                label: V.facts.upgradeFrom,
                value: (pv.upgradeFrom ?? []).join(', ') || msg.common.empty,
              },
              { label: V.facts.creator, value: <Person name={pv.createdBy} /> },
              { label: V.facts.createdAt, value: <Time value={pv.createdAt} /> },
            ]}
          />
          {pv.disabledAt && (
            <div className={s.sidePad}>
              <Notice type="warning">{V.disabledNotice(pv.disabledBy ?? '')}</Notice>
            </div>
          )}
        </>
      }
    >
      <Panel
        variant="plain"
        tabs={{
          active: tab,
          items: [
            {
              key: 'services',
              label: V.tabs.services,
              to: `${base}/services`,
              count: pv.services?.length,
            },
            {
              key: 'checks',
              label: D.catalog.tabs.checks,
              to: serviceHref(env, pv.id, 'checks', service),
            },
            {
              key: 'instances',
              label: D.catalog.tabs.instances,
              to: serviceHref(env, pv.id, 'instances', service),
            },
            {
              key: 'params',
              label: V.tabs.params,
              to: `${base}/params`,
              count: pv.parameters?.length,
            },
            {
              key: 'scripts',
              label: V.tabs.scripts,
              to: `${base}/scripts`,
              count: pv.scripts?.length,
            },
            {
              key: 'artifacts',
              label: V.tabs.artifacts,
              to: `${base}/artifacts`,
              count: pv.artifacts?.length,
            },
            { key: 'diff', label: V.tabs.diff, to: `${base}/diff` },
          ],
        }}
      >
        {(tab === 'services' || tab === 'checks' || tab === 'instances') && (
          <VersionServices
            key={JSON.stringify([env, pv.id, tab, service])}
            env={env}
            version={pv}
            view={tab}
            service={service}
          />
        )}
        {tab === 'params' && (
          <DataTable<ParamDefinition>
            variant="inset"
            columns={paramCols}
            data={pv.parameters ?? []}
            rowKey={(r) => `${r.scope}:${r.service ?? ''}:${r.targetKind ?? ''}:${r.key}`}
            query={ver}
            empty={{ title: D.params.empty }}
          />
        )}
        {tab === 'scripts' && (
          <VersionScripts env={env} versionId={pv.id} manifest={pv.scripts ?? []} />
        )}
        {tab === 'artifacts' && (
          <div className="flex flex-col gap-4">
            {!perms.error &&
              perms.has('ops.software:write') &&
              pv.artifacts?.some((a) => a.type === 'package' || a.type === 'release') && (
                <RegisterArtifacts key={JSON.stringify([env, pv.id])} env={env} versionId={pv.id} />
              )}
            <DataTable<ArtifactEntry>
              variant="inset"
              columns={artifactCols}
              flexMinWidth={132}
              data={pv.artifacts ?? []}
              rowKey={(r) => r.id}
              query={ver}
              empty={{ title: msg.common.empty }}
            />
            <SectionTitle>{V.filesTitle}</SectionTitle>
            <DataTable<VersionFile>
              variant="inset"
              columns={fileCols}
              data={pv.files ?? []}
              rowKey={(r) => r.id || `${r.serviceName}:${r.kind}`}
              query={ver}
              empty={{ title: V.filesEmpty }}
            />
          </div>
        )}
        {tab === 'diff' && (
          <div className="flex flex-col gap-4">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-semibold">{V.diffWith}</span>
              <div className="w-64 max-w-full">
                <VersionField
                  key={pv.id}
                  env={env}
                  aria-label={V.diffWith}
                  placeholder={V.diffPick}
                  first={options.data}
                  exclude={pv.id}
                  value={compareId}
                  onChange={setCompareId}
                  disabled={!comparable}
                  loading={options.isLoading}
                />
              </div>
              {compareId && <span className="text-13 text-muted-foreground">{L.direction}</span>}
            </div>
            {options.isLoading ? (
              <Loading />
            ) : options.error ? (
              <ErrorState error={options.error} onRetry={() => void options.refetch()} />
            ) : !comparable ? (
              <EmptyState title={L.noSource} />
            ) : !compareId ? (
              <EmptyState title={V.diffPick} description={V.diffHint} />
            ) : diff.isLoading ? (
              <Loading />
            ) : isApiError(diff.error) && diff.error.status === 403 ? (
              <ForbiddenState />
            ) : diff.error || !diff.data ? (
              <ErrorState
                title={L.failed}
                error={
                  isApiError(diff.error) && diff.error.status === 500
                    ? diff.error
                    : new Error(L.invalid)
                }
                onRetry={() => void diff.refetch()}
              />
            ) : diff.data.fromVersionId !== compareId || diff.data.toVersionId !== id ? (
              <ErrorState
                title={L.failed}
                error={new Error(L.mismatch)}
                onRetry={() => void diff.refetch()}
              />
            ) : (
              <div className="flex flex-col gap-4">
                <SectionTitle>{V.diffSections.services}</SectionTitle>
                <DataTable
                  variant="inset"
                  columns={[
                    { key: 'k', title: V.diffCols.key, dataIndex: 'serviceName' },
                    {
                      key: 'a',
                      title: V.diffCols.action,
                      width: 110,
                      render: (_, r) => <Status domain="diffAction" value={r.action} />,
                    },
                    {
                      key: 'c',
                      title: V.diffCols.category,
                      width: 160,
                      render: (_, r) =>
                        (r.categories ?? []).join(msg.common.listSep) || msg.common.empty,
                    },
                    {
                      key: 'd',
                      title: V.diffCols.detail,
                      render: (_, r) =>
                        (r.reasons ?? []).join(msg.common.listSep) || msg.common.empty,
                    },
                  ]}
                  data={(diff.data.services ?? []).filter((x) => x.action !== 'unchanged')}
                  rowKey={(r) => r.serviceName}
                  query={diff}
                  empty={{ title: L.sameServices }}
                />
                <SectionTitle>{V.diffSections.artifacts}</SectionTitle>
                <DataTable
                  variant="inset"
                  columns={[
                    { key: 'k', title: V.diffCols.key, dataIndex: 'key' },
                    { key: 's', title: V.diffCols.service, dataIndex: 'service' },
                    {
                      key: 'a',
                      title: V.diffCols.action,
                      width: 110,
                      render: (_, r) => <Status domain="diffAction" value={r.action} />,
                    },
                    { key: 'd', title: V.diffCols.detail, dataIndex: 'detail' },
                  ]}
                  data={(diff.data.artifacts ?? []).filter((x) => x.action !== 'unchanged')}
                  rowKey={(r) => `${r.service ?? ''}:${r.key}`}
                  query={diff}
                  empty={{ title: L.sameArtifacts }}
                />
                <SectionTitle>{V.diffSections.scripts}</SectionTitle>
                <VersionScriptDiff scripts={diff.data.scripts} />
                <SectionTitle>{V.diffSections.parameters}</SectionTitle>
                <DataTable
                  variant="inset"
                  columns={[
                    { key: 'k', title: V.diffCols.key, render: (_, r) => <Mono>{r.key}</Mono> },
                    { key: 's', title: V.diffCols.service, dataIndex: 'service' },
                    {
                      key: 'a',
                      title: V.diffCols.action,
                      width: 110,
                      render: (_, r) => <Status domain="diffAction" value={r.action} />,
                    },
                    { key: 'd', title: V.diffCols.detail, dataIndex: 'detail' },
                  ]}
                  data={(diff.data.parameters ?? []).filter((x) => x.action !== 'unchanged')}
                  rowKey={(r) => `${r.service ?? ''}:${r.key}`}
                  query={diff}
                  empty={{ title: L.sameParams }}
                />
              </div>
            )}
          </div>
        )}
      </Panel>
    </SplitPanel>
  )
}
