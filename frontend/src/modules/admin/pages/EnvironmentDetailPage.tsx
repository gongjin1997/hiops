// 环境详情（页面设计「环境管理」，对象详情模式）：左栏对象面板 + 四组分区导航，右栏按选中分区渲染。
import { useState, type ReactNode } from 'react'
import { useParams } from '@/lib/router'
import { msg } from '@/i18n'
import { useMe, useNavigation, usePermissions } from '@/lib/auth'
import { ENV_CLASS_TONE, normalizeEnvClass, useEnvironments } from '@/lib/env'
import { labelOf } from '@/lib/status'
import { usePageCrumbs } from '@/lib/page/meta'
import { enc } from '@/lib/request/client'
import { useEnvIntegration, useSystemEnvironment, type SystemEnvironment } from '../api'
import {
  EnvApiCallSection,
  EnvDeliveryFilesSection,
  EnvK8sSection,
  clusterStatus,
} from '../sections/EnvApiK8sFilesSection'
import { useFilesAccess, type FilesAccess } from '../deliveryFiles/access'
import Files from '../deliveryFiles/messages.json'
import { useClusterAccess, useClusterQuery, type ClusterAccess } from '../cluster/access'
import { cluster as KC } from '../integrationMessages.json'
import { EnvDatabaseSection, type DatabaseAccess } from '../sections/EnvDatabaseSection'
import D from '../databaseMessages.json'
import { CollectionDirectories } from '../fileStores/CollectionDirectories'
import { CollectionStorage, type StorageAccess } from '../fileStores/CollectionStorage'
import L from '../fileStores/messages.json'
import { EnvEditDrawer } from '../sections/EnvEditDrawer'
import { EnvMembersSection } from '../sections/EnvMembersSection'
import { EnvRegistrySection, EnvStorageSection } from '../sections/EnvRegistryStorageSection'
import { EnvAppsSection } from '../sections/EnvAppsSection'
import { MaintenanceButton } from '../sections/MaintenanceButton'
import { normalizeEnvRole } from '../util'
import s from '../admin.module.css'
import {
  Button,
  DescriptionList,
  Disclosure,
  ErrorState,
  ForbiddenState,
  Loading,
  Mono,
  NotFound,
  Notice,
  ObjectSummary,
  Panel,
  PathText,
  SectionNav,
  SectionTitle,
  SplitPanel,
  StatusTag,
} from '@/kit'

const E = msg.admin.env
const C = msg.admin.common

const SECTIONS = [
  'basic',
  'members',
  'apps',
  'registry',
  'storage',
  'apicall',
  'k8s',
  'files',
] as const

type EnvSection = (typeof SECTIONS)[number]

export function EnvironmentFilesPage() {
  const { id = '' } = useParams()
  const { access, loading, failure } = useFilesAccess(id)
  if (loading)
    return (
      <Panel padding="none">
        <Loading />
      </Panel>
    )
  if (failure)
    return (
      <Panel padding="none">
        <ErrorState error={null} onRetry={() => void failure.refetch()} />
      </Panel>
    )
  if (!access)
    return (
      <Panel padding="none">
        <ForbiddenState description={Files.denied} />
      </Panel>
    )
  return access.platform ? (
    <EnvironmentDetailPage key={access.key} files={access} />
  ) : (
    <MemberFiles key={access.key} access={access} />
  )
}

function MemberFiles({ access }: { access: FilesAccess }) {
  usePageCrumbs([{ label: access.name ?? access.id }, { label: E.sections.files }])
  return (
    <Panel padding="none">
      <EnvDeliveryFilesSection access={access} />
    </Panel>
  )
}

export function EnvironmentClusterPage() {
  const { id = '' } = useParams()
  const { loading, failure, access } = useClusterAccess(id)
  if (loading)
    return (
      <Panel padding="none">
        <Loading />
      </Panel>
    )
  if (failure)
    return (
      <Panel padding="none">
        <ErrorState error={null} onRetry={() => void failure.refetch()} />
      </Panel>
    )
  if (!access)
    return (
      <Panel padding="none">
        <ForbiddenState description={KC.denied} />
      </Panel>
    )
  return <ClusterPage key={access.key} access={access} />
}

function ClusterPage({ access }: { access: ClusterAccess }) {
  const query = useClusterQuery(access)
  if (access.platform) return <EnvironmentDetailPage clusterPage={{ access, query }} />
  return <MemberCluster access={access} query={query} />
}

type ClusterProps = { access: ClusterAccess; query: ReturnType<typeof useClusterQuery> }

function MemberCluster({ access, query }: ClusterProps) {
  usePageCrumbs([{ label: access.name ?? access.id }, { label: E.sections.k8s }])
  return (
    <Panel padding="none">
      <EnvK8sSection access={access} query={query} />
    </Panel>
  )
}

// 入口权限来自目标环境。仅有环境权限的成员不读取平台环境详情或其它管理分区。
export function EnvironmentDatabasePage() {
  const { id = '' } = useParams()
  const nav = useNavigation(id)
  const me = useMe()
  const envs = useEnvironments()
  const perms = nav.data?.permissions ?? []
  const actor = me.data?.user.id
  const env = envs.data?.find((item) => item.id === id)
  if (nav.isLoading || me.isLoading || envs.isLoading)
    return (
      <Panel padding="none">
        <Loading />
      </Panel>
    )
  const failure = [nav, me, envs].find((q) => q.error)
  if (failure)
    return (
      <Panel padding="none">
        <ErrorState
          error={failure.error}
          title={D.readError}
          onRetry={() => void failure.refetch()}
        />
      </Panel>
    )
  if (!actor || !id || nav.data?.environmentId !== id || !perms.includes('env.settings:read')) {
    return (
      <Panel padding="none">
        <ForbiddenState description={D.noPermission} />
      </Panel>
    )
  }
  const access = { actor, write: perms.includes('env.settings:write') }
  const key = JSON.stringify([actor, id, access.write])
  if (perms.includes('system.environment:read'))
    return <EnvironmentDetailPage key={key} database={access} />
  if (!env)
    return (
      <Panel padding="none">
        <ForbiddenState description={D.noPermission} />
      </Panel>
    )
  return (
    <Panel padding="none">
      <EnvDatabaseSection key={key} env={env} access={access} standalone />
    </Panel>
  )
}

// Storage bindings use only the target environment's settings grants. Platform readers retain the original editor.
export function EnvironmentStoragePage() {
  const { id = '' } = useParams()
  const nav = useNavigation(id)
  const me = useMe()
  const envs = useEnvironments()
  const actor = me.data?.user.id
  const env = envs.data?.find((item) => item.id === id)
  const permissions = nav.data?.envPermissions ?? nav.data?.permissions ?? []
  const platform = (nav.data?.platformPermissions ?? nav.data?.permissions ?? []).includes(
    'system.environment:read',
  )
  const access =
    actor && id && nav.data?.environmentId === id && permissions.includes('env.settings:read')
      ? { actor, write: permissions.includes('env.settings:write') }
      : null
  const key = JSON.stringify([id, actor, access?.write])
  if (nav.isLoading || me.isLoading || envs.isLoading)
    return (
      <Panel padding="none">
        <Loading />
      </Panel>
    )
  if (nav.error || me.error || !actor)
    return (
      <Panel padding="none">
        <ForbiddenState description={L.denied} />
      </Panel>
    )
  // 目录包含物理路径，只采用目标环境的明确授权。平台权限不能代替本人会话和环境写权限。
  const directories =
    id &&
    env &&
    !envs.error &&
    me.data?.user.subjectType === 'user' &&
    nav.data?.environmentId === id &&
    Array.isArray(nav.data.envPermissions) &&
    nav.data.envPermissions.includes('env.settings:write') ? (
      <CollectionDirectories
        key={'directories:' + key}
        env={id}
        name={env.name}
        production={normalizeEnvClass(env.class) === 'production'}
      />
    ) : null
  if (platform)
    return <EnvironmentDetailPage key={key} storage={access} directories={directories} />
  if (!env || envs.error || (!access && !directories))
    return (
      <Panel padding="none">
        <ForbiddenState description={L.denied} />
      </Panel>
    )
  return (
    <Panel padding="none">
      {access && (
        <CollectionStorage key={key} standalone env={id} name={env.name} access={access} />
      )}
      {directories}
    </Panel>
  )
}

export function EnvironmentDetailPage({
  database,
  storage,
  directories,
  clusterPage,
  files,
}: {
  files?: FilesAccess
  clusterPage?: ClusterProps
  database?: DatabaseAccess
  storage?: StorageAccess | null
  directories?: ReactNode
}) {
  const { id = '', section = storage === undefined ? 'basic' : 'storage' } = useParams()
  const envQuery = useSystemEnvironment(id)
  const env = envQuery.data
  const overview = useEnvIntegration(
    !clusterPage && env && !envQuery.error ? env.id : '',
    'k8s_cluster',
  )
  const cluster = clusterPage?.query ?? overview
  const settings = usePermissions(id)
  const known = SECTIONS.includes(section as EnvSection)
  const sec = files
    ? 'files'
    : clusterPage
      ? 'k8s'
      : database
        ? 'database-connections'
        : (section as EnvSection)

  usePageCrumbs([
    env && { label: env.name, to: `/console/admin/environments/${enc(env.id)}/basic` },
    known && { label: sec === 'database-connections' ? D.title : E.sections[sec] },
  ])

  if (!known) return <NotFound />
  if (files && env && env.id !== id)
    return (
      <Panel padding="none">
        <ForbiddenState description={Files.denied} />
      </Panel>
    )
  if (clusterPage && env && env.id !== id)
    return (
      <Panel padding="none">
        <ForbiddenState description={KC.denied} />
      </Panel>
    )
  if (envQuery.isLoading)
    return (
      <Panel padding="none">
        <div className={s.section}>
          <Loading />
        </div>
      </Panel>
    )
  if (envQuery.error || !env)
    return (
      <Panel padding="none">
        <ErrorState error={envQuery.error} onRetry={() => void envQuery.refetch()} />
      </Panel>
    )

  const cls = normalizeEnvClass(env.class)
  const base = `/console/admin/environments/${enc(env.id)}`

  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={env.name}
            meta={
              <>
                <StatusTag tone={ENV_CLASS_TONE[cls]} icon={false}>
                  {labelOf(E.classes, cls, 'admin.envClass')}
                </StatusTag>
                {env.maintenanceReadOnly && (
                  <StatusTag tone="warning">{E.maintenance.on}</StatusTag>
                )}
              </>
            }
            facts={[
              {
                label: E.facts.myRole,
                value: env.role ? C.levels[normalizeEnvRole(env.role)] : msg.common.empty,
              },
              { label: E.facts.id, value: <Mono>{env.id}</Mono> },
            ]}
          />
          <SectionNav
            label={E.navLabel}
            active={sec}
            groups={[
              {
                items: [
                  { key: 'basic', label: E.sections.basic, to: `${base}/basic` },
                  { key: 'members', label: E.sections.members, to: `${base}/members` },
                  { key: 'apps', label: E.sections.apps, to: `${base}/apps` },
                ],
              },
              {
                title: E.groups.resource,
                items: [
                  { key: 'registry', label: E.sections.registry, to: `${base}/registry` },
                  { key: 'storage', label: E.sections.storage, to: `${base}/storage` },
                  ...(settings.has('env.settings:read')
                    ? [
                        {
                          key: 'database-connections',
                          label: D.title,
                          to: `${base}/database-connections`,
                        },
                      ]
                    : []),
                  { key: 'apicall', label: E.sections.apicall, to: `${base}/apicall` },
                  {
                    key: 'k8s',
                    label: E.sections.k8s,
                    to: `${base}/k8s`,
                    status: clusterStatus(env.id, cluster),
                  },
                  { key: 'files', label: E.sections.files, to: `${base}/files` },
                ],
              },
            ]}
          />
        </>
      }
    >
      {sec === 'basic' && <EnvBasicSection env={env} />}
      {sec === 'members' && <EnvMembersSection envId={env.id} />}
      {sec === 'apps' && <EnvAppsSection envId={env.id} />}
      {sec === 'registry' && <EnvRegistrySection envId={env.id} />}
      {sec === 'storage' &&
        env.id === id &&
        (storage ? (
          <>
            <CollectionStorage env={id} name={env.name} access={storage} />
            {directories}
            <div className={s.legacy}>
              <Disclosure lazy label={L.legacy}>
                <EnvStorageSection envId={id} />
              </Disclosure>
            </div>
          </>
        ) : (
          <>
            {directories}
            <EnvStorageSection envId={id} />
          </>
        ))}
      {database && env.id === id && <EnvDatabaseSection env={env} access={database} />}
      {sec === 'apicall' && <EnvApiCallSection envId={env.id} />}
      {sec === 'k8s' && clusterPage && <EnvK8sSection {...clusterPage} />}
      {sec === 'files' && files && <EnvDeliveryFilesSection access={files} />}
    </SplitPanel>
  )
}

function EnvBasicSection({ env }: { env: SystemEnvironment }) {
  const perms = usePermissions(undefined)
  const canWrite = perms.has('system.environment:write')
  const [editing, setEditing] = useState(false)
  const cls = normalizeEnvClass(env.class)

  return (
    <div className={s.section}>
      <SectionTitle
        extra={
          canWrite && (
            <>
              <MaintenanceButton env={env} />
              <Button variant="outline" onClick={() => setEditing(true)}>
                {C.edit}
              </Button>
            </>
          )
        }
      >
        {E.basic.title}
      </SectionTitle>
      {env.maintenanceReadOnly && <Notice type="warning">{E.maintenance.hint}</Notice>}
      {cls === 'production' && <Notice type="warning">{E.basic.prodHint}</Notice>}
      <DescriptionList
        columns={2}
        items={[
          {
            label: E.basic.paramMode,
            value: env.localDeploymentParameters ? E.paramLocal : E.paramTemplate,
          },
          {
            label: E.maintenance.label,
            value: env.maintenanceReadOnly ? E.maintenance.on : E.maintenance.off,
          },
          { label: E.basic.stageRoot, value: <PathText value={env.stageRoot} />, span: 2 },
          { label: E.basic.description, value: env.description, span: 2 },
        ]}
      />
      <EnvEditDrawer open={editing} editing={env} onClose={() => setEditing(false)} />
    </div>
  )
}
