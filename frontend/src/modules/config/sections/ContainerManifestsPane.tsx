// 容器清单（页面设计「容器清单」，P5-20 第 4 项 / B24）：按环境和服务维护容器清单修订、对比版本基线提议并采用或忽略。
// 左栏按服务列出，地址 config/manifests/{产品}/{服务}，没选服务时打开第一个。
// 右栏顶部是“内容、预览、修订历史”三个页签：内容铺满右栏（PaneFill），修订历史是一张表。
import { useMemo, useState } from 'react'
import { Navigate, useNavigate, useParams, useSearchParams } from '@/lib/router'

import { FileText } from 'lucide-react'
import { msg } from '@/i18n'
import { useFileTransfer } from '@/domain/FileUpload/useFileTransfer'
import { useManifestView } from '@/domain/Manifests/view'
import { ReplaceManifest } from './ReplaceManifest'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import { ManifestPreview } from '@/domain/Manifests/ManifestPreview'
import {
  manifestChangeKeys,
  manifestSource,
  manifestUploads,
  k8sManifestApi,
  useAdoptManifest,
  useManifestRevisions,
  useManifests,
} from '@/domain/Manifests/requests'
import type { ManifestRevision } from '@/api/schema'
import { useRevisionEditor } from './useRevisionEditor'
import {
  manifestHref,
  manifestLabel,
  manifestKey,
  type ManifestRef,
  planHref,
} from '@/lib/env/product'
import {
  BlockState,
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  EmptyState,
  ErrorState,
  Field,
  FormModal,
  Loading,
  Notice,
  PageLoading,
  PaneFill,
  PaneSection,
  Panel,
  RowActions,
  SectionTitle,
  Select,
  SideList,
  SplitPanel,
  Status,
  SubTabs,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const F = msg.config.files
const M = F.manifests

/** 采用过的修订才能预览：现在生效的，或以前生效过的。 */
const applied = (r: ManifestRevision) => r.status === 'active' || r.status === 'superseded'

interface ManifestAccess {
  env: string
  canWrite: boolean
  canReadCatalog: boolean
  canReadParams: boolean
}

export function ContainerManifestsPane(access: ManifestAccess) {
  const { env, canReadCatalog, canReadParams } = access
  const { product, service } = useParams()
  const navigate = useNavigate()
  const list = useManifests(env)
  const [q, setQ] = useState('')
  const all = useMemo(() => list.data?.items ?? [], [list.data])
  const filtered = useMemo(() => {
    const kw = q.trim().toLowerCase()
    return all.filter((item) => !kw || manifestLabel(item).toLowerCase().includes(kw))
  }, [all, q])
  const active = all.find((x) => x.product === product && x.serviceName === service)
  usePageCrumbs([active && { label: manifestLabel(active) }])
  const open = (key: string) => {
    const ref = all.find((item) => manifestKey(item) === key)
    if (ref) navigate(manifestHref(env, ref))
  }
  // 没选服务时打开左栏的第一个，右栏不留一块“请选择”的空白
  const first = !q && !service ? filtered[0] : undefined
  if (first) return <Navigate replace to={manifestHref(env, first)} />

  if (list.isLoading) return <PageLoading split />
  if (!all.length || (list.error && !active))
    return (
      <Panel>
        {list.error ? (
          <ErrorState error={list.error} onRetry={() => void list.refetch()} />
        ) : (
          <EmptyState
            title={M.emptyTitle}
            description={M.emptyDesc}
            action={
              canReadCatalog && canReadParams ? (
                <Button onClick={() => navigate(planHref(env))}>{M.plan}</Button>
              ) : undefined
            }
          />
        )}
      </Panel>
    )
  const right = !active ? (
    <BlockState
      icon={<FileText size={40} strokeWidth={1.2} aria-hidden />}
      title={service ? msg.shell.states.objectGone(M.listLabel) : M.pick}
    />
  ) : (
    <ConfirmProvider key={manifestKey(active)}>
      <ManifestServiceDetail {...access} scope={active} />
    </ConfirmProvider>
  )

  return (
    <SplitPanel
      side={
        <SideList
          label={M.listLabel}
          search={{ value: q, onChange: setQ, placeholder: M.search }}
          groups={
            filtered.length > 0
              ? [
                  {
                    items: filtered.map((item) => ({
                      key: manifestKey(item),
                      label: manifestLabel(item),
                      count:
                        item.pendingCount > 0
                          ? M.pendingBadge(item.pendingCount)
                          : item.activeNumber
                            ? M.revLabel(item.activeNumber)
                            : undefined,
                      title: manifestLabel(item),
                    })),
                  },
                ]
              : []
          }
          selected={active && manifestKey(active)}
          onSelect={open}
          empty={M.noMatch}
        />
      }
    >
      {right}
    </SplitPanel>
  )
}

function ManifestServiceDetail({
  env,
  scope,
  canWrite,
  canReadCatalog,
  canReadParams,
}: ManifestAccess & { scope: ManifestRef }) {
  const service = scope.serviceName
  const revs = useManifestRevisions(env, scope)
  const confirm = useConfirm()
  const [tab, setTab] = useState('content')
  const [sp, setSp] = useSearchParams()
  const revId = sp.get('rev')
  // 详情只使用同一批修订。目录读取后可能已有提议被采用或忽略。
  const { revisions, active, target, pendingCount } = useMemo(() => {
    const revisions = revs.data?.items ?? []
    const active = revisions.find((r) => r.status === 'active')
    const pending = revisions.filter((r) => r.status === 'pending')
    return {
      revisions,
      active,
      target: active ?? pending[0],
      pendingCount: pending.length,
    }
  }, [revs.data])
  const viewing = revisions.find((r) => r.id === revId)
  const setViewing = (r: ManifestRevision | null) =>
    setSp(
      (p) => {
        if (r && r.id !== active?.id) p.set('rev', r.id)
        else p.delete('rev')
        return p
      },
      { replace: true },
    )
  const [compare, setCompare] = useState<ManifestRevision | null>(null)

  const [replace, setReplace] = useState<ManifestRevision>()
  const shown = viewing ?? target ?? revisions[0]
  const source = useManifestView(env, scope, tab === 'content' ? shown : undefined, undefined, true)
  const diff = useManifestView(env, scope, compare ? active : undefined, compare ?? undefined)
  const upload = useFileTransfer(manifestUploads(env))
  const edit = useRevisionEditor({
    current:
      target && !viewing && source.text !== undefined
        ? {
            id: target.id,
            label: M.revLabel(target.revision),
            content: source.text,
            revision: target,
          }
        : undefined,
    name: service,
    language: 'yaml',
    editable: canWrite && !viewing,
    manifest: true,
    invalidate: manifestChangeKeys(env),
    progress: upload.progress,
    save: async (base, content) =>
      M.saved(
        (
          await upload.send(new Blob([content]), (uploadId, signal) =>
            k8sManifestApi.save(env, scope, { baseRevisionId: base.id, uploadId }, signal),
          )
        ).revision,
      ),
    onSaved: () => setViewing(null),
    error: revs.error,
    retry: () => void revs.refetch(),
  })
  const showActive = () => {
    setViewing(null)
    setTab('content')
  }
  const adopt = useAdoptManifest(env, scope, showActive)
  const ignore = useAction((id: string) => k8sManifestApi.ignore(env, scope, id), {
    invalidate: manifestChangeKeys(env),
    success: M.ignored,
    onSuccess: showActive,
  })

  const confirmAdopt = (r: ManifestRevision) =>
    void confirm({
      title: M.adoptTitle(r.revision),
      content: `${manifestLabel(scope)} · ${M.revLabel(r.revision)} · ${M.adoptBody}`,
      okText: M.adopt,
      onOk: () => adopt.mutateAsync(r.id),
    })

  const confirmIgnore = (r: ManifestRevision) =>
    void confirm({
      title: M.ignoreTitle(r.revision),
      content: `${manifestLabel(scope)} · ${M.revLabel(r.revision)} · ${M.ignoreBody}`,
      okText: M.ignore,
      onOk: () => ignore.mutateAsync(r.id),
    })

  const currentRev = edit.base?.revision ?? shown
  if (revs.error && !edit.base)
    return <ErrorState error={revs.error} onRetry={() => void revs.refetch()} />
  if (revs.isLoading)
    return (
      <PaneSection>
        <Loading rows={8} />
      </PaneSection>
    )
  if (!currentRev || (revId && !viewing))
    return (
      <BlockState
        title={M.noRevision}
        action={
          <Button variant="outline" onClick={() => setViewing(null)}>
            {F.backCurrent}
          </Button>
        }
      />
    )

  const revColumns: Column<ManifestRevision>[] = [
    {
      key: 'rev',
      title: F.revisions,
      width: 72,
      render: (_, r) => <span className="font-medium tabular-nums">{M.revLabel(r.revision)}</span>,
    },
    {
      key: 'status',
      title: M.statusCol,
      width: 120,
      render: (_, r) => <Status domain="manifestRevision" value={r.status} />,
    },
    {
      key: 'source',
      title: M.sourceCol,
      width: 112,
      render: (_, r) => labelOf(M.source, r.sourceKind, 'config.manifestSource'),
    },
    {
      key: 'version',
      title: M.versionCol,
      render: (_, r) =>
        r.sourceVersion ? <span title={r.sourceVersion}>{r.sourceVersion}</span> : msg.common.empty,
    },
    {
      key: 'at',
      title: M.createdCol,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'ops',
      title: M.actionsCol,
      width: 184,
      render: (_, r) =>
        r.status === 'active' ? null : (
          <RowActions
            actions={[
              {
                key: 'view',
                label: F.viewRevision,
                onClick: () => {
                  setViewing(r)
                  setTab('content')
                },
              },
              !!active && {
                key: 'compare',
                label: F.compare,
                onClick: () => setCompare(r),
              },
              canWrite && {
                key: 'adopt',
                label: M.adopt,
                onClick: () => confirmAdopt(r),
              },
              canWrite &&
                r.status === 'pending' && {
                  key: 'ignore',
                  label: M.ignore,
                  onClick: () => confirmIgnore(r),
                },
            ]}
          />
        ),
    },
  ]

  return (
    <>
      {!edit.base && (
        <SubTabs
          aria-label={service}
          active={tab}
          onChange={setTab}
          items={[
            { key: 'content', label: M.content },
            { key: 'preview', label: M.preview },
            { key: 'history', label: F.revisions, count: revisions.length },
          ]}
        />
      )}
      {tab === 'content' && (
        <>
          <PaneSection>
            <SectionTitle
              extra={
                <>
                  {!edit.base && (
                    <Button variant="outline" asChild>
                      <a
                        download={service + '.yaml'}
                        href={manifestSource(env, scope, currentRev.id)}
                      >
                        {M.download}
                      </a>
                    </Button>
                  )}
                  {canWrite && !viewing && !edit.base && target && (
                    <Button variant="outline" onClick={() => setReplace(target)}>
                      {F.upload}
                    </Button>
                  )}
                  {edit.actions}
                  {canWrite && !edit.base && currentRev.status !== 'active' && (
                    <Button onClick={() => confirmAdopt(currentRev)}>{M.adopt}</Button>
                  )}
                </>
              }
            >
              <span className="flex flex-wrap items-center gap-2">
                {service}
                <Tag>
                  {M.revLabel(currentRev.revision)} · {M.status[currentRev.status]}
                </Tag>
              </span>
            </SectionTitle>
            {edit.notice}
            {!edit.base && (!active || pendingCount > 0) && (
              <Notice
                type={active ? 'info' : 'warning'}
                action={
                  active && !viewing ? (
                    <Button variant="link" onClick={() => setTab('history')}>
                      {M.reviewProposals}
                    </Button>
                  ) : undefined
                }
              >
                {active ? M.pendingNotice(active.revision) : M.needsAdoption}
              </Notice>
            )}
            {viewing && (
              <Notice
                type="info"
                action={
                  <Button variant="link" onClick={() => setViewing(null)}>
                    {F.backCurrent}
                  </Button>
                }
              >
                {M.revLabel(viewing.revision)}
              </Notice>
            )}
          </PaneSection>
          <PaneFill>{edit.editor ?? source.view}</PaneFill>
        </>
      )}
      {tab === 'preview' &&
        (canReadCatalog && canReadParams ? (
          applied(currentRev) ? (
            <ManifestPreview
              key={currentRev.id}
              env={env}
              service={scope}
              revisionId={currentRev.id}
              sourceVersionId={currentRev.sourceVersionId}
              before={
                <Field label={M.revision} required>
                  <Select
                    aria-label={M.revision}
                    value={currentRev.id}
                    options={revisions.filter(applied).map((r) => ({
                      value: r.id,
                      label: M.revLabel(r.revision) + msg.common.titleSep + M.status[r.status],
                    }))}
                    onChange={(id) => setViewing(revisions.find((r) => r.id === id) ?? null)}
                  />
                </Field>
              }
            />
          ) : (
            <BlockState
              title={M.notAdopted}
              action={
                active && (
                  <Button variant="outline" onClick={() => setViewing(null)}>
                    {F.backCurrent}
                  </Button>
                )
              }
            />
          )
        ) : (
          <BlockState title={M.noPreview} />
        ))}
      {tab === 'history' && (
        <DataTable<ManifestRevision>
          variant="bare"
          noFoot
          columns={revColumns}
          rowKey={(r) => r.id}
          data={revisions}
          query={revs}
          empty={{ title: M.noRevision }}
          ariaLabel={F.revisions}
        />
      )}
      {edit.modal}
      {replace && (
        <ReplaceManifest
          env={env}
          scope={scope}
          base={replace}
          onClose={() => setReplace(undefined)}
          onSaved={() => {
            setReplace(undefined)
            showActive()
          }}
        />
      )}
      <FormModal
        open={!!compare}
        title={
          compare && active
            ? `${M.revLabel(active.revision)} · ${M.revLabel(compare.revision)}`
            : ''
        }
        width={800}
        onClose={() => setCompare(null)}
        onSubmit={() => setCompare(null)}
        readOnly
      >
        {compare && active && diff.view}
      </FormModal>
    </>
  )
}
