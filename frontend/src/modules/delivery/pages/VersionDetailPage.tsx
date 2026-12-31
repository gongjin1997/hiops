// 产品版本详情（页面设计「产品版本」，对象详情模式）：左栏只读版本摘要，右栏按页签查看服务与依赖、参数定义、脚本登记、制品与版本差异。
import { useState } from 'react'
import { hueOf } from '@/lib/kind'
import { useNavigate, useParams } from '@/lib/router'

import { usePageCrumbs } from '@/lib/page/meta'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  useEnvVersions,
  useProductVersion,
  useVersionDiff,
  type ArtifactEntry,
  type ParamDefinition,
  type ServiceSpec,
  type VersionFile,
} from '../api'
import { newProjectHref } from '../util'
import { parameterDisplay } from '../parameterDisplay'
import { VersionScriptDiff } from '../sections/VersionScriptDiff'
import L from '../versionScriptDiff.json'
import { VersionScripts } from '../sections/VersionScripts'
import { labelOf } from '@/lib/status'
import s from '../delivery.module.css'
import {
  Button,
  Bytes,
  type Column,
  CopyText,
  DataTable,
  EmptyState,
  ErrorState,
  ForbiddenState,
  Loading,
  PageLoading,
  Mono,
  Notice,
  ObjectSummary,
  Panel,
  Person,
  SectionTitle,
  Select,
  SplitPanel,
  Status,
  StatusDot,
  Tag,
  Time,
} from '@/kit'

const D = msg.delivery
const V = D.versions

export function VersionDetailPage() {
  const env = useRequiredEnvId()
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const { id, tab = 'services' } = useParams<{ id: string; tab?: string }>()
  const [selectedId, setCompareId] = useState<string | undefined>(undefined)

  const ver = useProductVersion(id)
  const allVersions = useEnvVersions(env, tab === 'diff')
  const compareId =
    tab === 'diff' &&
    !allVersions.error &&
    selectedId !== id &&
    allVersions.data?.some((v) => v.id === selectedId)
      ? selectedId
      : undefined
  const diff = useVersionDiff(compareId, id)

  usePageCrumbs([ver.data && { label: ver.data.version }])

  if (ver.isLoading) {
    return <PageLoading split />
  }
  if (ver.error || !ver.data) {
    return <ErrorState error={ver.error} onRetry={() => void ver.refetch()} />
  }

  const pv = ver.data
  const base = envHref(env, `delivery/versions/${enc(pv.id)}`)

  // 详情右栏的表没有列设置，列要在 1280 宽（右栏约 720）下全部放得下：列按页面设计「产品版本」取，宽度收紧
  const serviceCols: Column<ServiceSpec>[] = [
    { key: 'name', title: V.serviceCols.name, dataIndex: 'name' },
    {
      key: 'tier',
      phone: 'corner',
      title: V.serviceCols.tier,
      width: 64,
      render: (_, r) => <Tag hue={hueOf('tier', r.tier)}>{r.tier}</Tag>,
    },
    {
      key: 'deps',
      title: V.serviceCols.depends,
      width: 160,
      render: (_, r) => ((r.dependsOn ?? []).length ? r.dependsOn?.join(', ') : msg.common.empty),
    },
    {
      key: 'mode',
      title: V.serviceCols.mode,
      width: 88,
      render: (_, r) => labelOf(V.mode, r.deployMode, 'delivery.deployMode'),
    },
    {
      key: 'tpl',
      title: V.serviceCols.template,
      width: 152,
      render: (_, r) => (r.templateRef ? <Mono>{r.templateRef}</Mono> : msg.common.empty),
    },
    {
      key: 'art',
      title: V.serviceCols.artifacts,
      width: 64,
      align: 'right',
      render: (_, r) => String((r.artifactRefs ?? []).length),
    },
  ]

  const paramCols: Column<ParamDefinition>[] = [
    { key: 'key', title: V.paramCols.key, width: 152, render: (_, r) => <Mono>{r.key}</Mono> },
    {
      key: 'scope',
      title: V.paramCols.scope,
      width: 104,
      render: (_, r) =>
        r.scope === 'service' && r.service ? (
          <Mono>{r.service}</Mono>
        ) : (
          labelOf(V.paramScope, r.scope, 'delivery.paramScope')
        ),
    },
    {
      key: 'type',
      title: V.paramCols.type,
      width: 112,
      render: (_, r) => <Tag>{labelOf(V.paramType, r.type, 'delivery.paramType')}</Tag>,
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
    {
      key: 'desc',
      optional: true,
      title: V.paramCols.description,
      width: 160,
      dataIndex: 'description',
    },
  ]

  const artifactCols: Column<ArtifactEntry>[] = [
    { key: 'name', title: V.artifactCols.name, dataIndex: 'name' },
    { key: 'svc', title: V.artifactCols.service, dataIndex: 'service_name', width: 112 },
    {
      key: 'type',
      title: V.artifactCols.type,
      width: 88,
      render: (_, r) => (
        <Tag hue={hueOf('artifact', r.type)}>
          {labelOf(V.artifactType, r.type, 'delivery.artifactType')}
        </Tag>
      ),
    },
    {
      key: 'ver',
      title: V.artifactCols.version,
      width: 88,
      render: (_, r) => <Mono>{r.version}</Mono>,
    },
    {
      key: 'sha',
      title: V.artifactCols.digest,
      width: 120,
      render: (_, r) => <CopyText value={r.checksum_sha256} />,
    },
    {
      key: 'sz',
      title: V.artifactCols.size,
      width: 80,
      align: 'right',
      render: (_, r) => <Bytes value={r.size} />,
    },
    {
      key: 'tr',
      title: V.artifactCols.transferred,
      width: 72,
      render: (_, r) => (r.transferred ? msg.common.yes : msg.common.no),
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
      render: (_, r) => <CopyText value={r.sha256} />,
    },
    {
      key: 'sz',
      title: V.fileCols.size,
      width: 80,
      align: 'right',
      render: (_, r) => <Bytes value={r.sizeBytes} />,
    },
  ]

  const otherVersions = allVersions.isSuccess ? allVersions.data.filter((x) => x.id !== pv.id) : []

  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={<Mono>{pv.version}</Mono>}
            meta={
              <div className="flex flex-wrap items-center gap-2">
                <Tag>{pv.product}</Tag>
                {pv.disabledAt && <Tag>{V.disabledTag}</Tag>}
                <StatusDot tone={pv.signedVerified ? 'success' : 'neutral'}>
                  {pv.signedVerified ? V.signed : V.unsigned}
                </StatusDot>
              </div>
            }
            facts={[
              {
                label: V.facts.digest,
                value: <CopyText value={pv.manifestSha256} />,
              },
              {
                label: V.facts.upgradeFrom,
                value: (pv.upgradeFrom ?? []).join(', ') || msg.common.empty,
              },
              { label: V.facts.creator, value: <Person name={pv.createdBy} /> },
              { label: V.facts.createdAt, value: <Time value={pv.createdAt} /> },
            ]}
            actions={
              !pv.disabledAt &&
              !perms.error &&
              perms.has('delivery.project:write') && (
                <Button onClick={() => navigate(newProjectHref(env, pv.id))}>
                  {D.list.newProject}
                </Button>
              )
            }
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
        {tab === 'services' && (
          <DataTable<ServiceSpec>
            variant="inset"
            columns={serviceCols}
            data={pv.services ?? []}
            rowKey={(r) => r.name}
            query={ver}
            empty={{ title: D.scene.noServices }}
          />
        )}
        {tab === 'params' && (
          <DataTable<ParamDefinition>
            variant="inset"
            columns={paramCols}
            data={pv.parameters ?? []}
            rowKey={(r) => `${r.scope}:${r.service ?? ''}:${r.key}`}
            query={ver}
            empty={{ title: D.params.empty }}
          />
        )}
        {tab === 'scripts' && (
          <VersionScripts env={env} versionId={pv.id} manifest={pv.scripts ?? []} />
        )}
        {tab === 'artifacts' && (
          <div className="flex flex-col gap-4">
            <DataTable<ArtifactEntry>
              variant="inset"
              columns={artifactCols}
              data={pv.artifacts ?? []}
              rowKey={(r) => r.id || `${r.service_name}:${r.name}`}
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
              <Select
                className="min-w-[16rem]"
                aria-label={V.diffWith}
                placeholder={V.diffPick}
                value={compareId}
                onChange={setCompareId}
                options={otherVersions.map((x) => ({
                  value: x.id,
                  label: `${x.product} · ${x.version}`,
                }))}
              />
              {compareId && <span className="text-13 text-muted-foreground">{L.direction}</span>}
            </div>
            {allVersions.isLoading ? (
              <Loading />
            ) : allVersions.error ? (
              <ErrorState error={allVersions.error} onRetry={() => void allVersions.refetch()} />
            ) : !otherVersions.length ? (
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
                      phone: 'corner',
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
                      phone: 'corner',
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
                      phone: 'corner',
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
