// 配置文件 › 容器清单（页面设计「容器清单」，P5-20 第 4 项 / B24）：按环境和服务维护容器清单修订、对比版本基线提议并采用或忽略。
// 左栏按服务列出，地址 config/files/manifests/{服务}，没选服务时打开第一个；左栏顶部的类别切换由配置文件页传入。
// 右栏顶部是“内容、预览、修订历史”三个页签：内容铺满右栏（PaneFill），修订历史是一张表。
import { useMemo, useState, type ReactNode } from 'react'
import { Navigate, useNavigate, useParams, useSearchParams } from '@/lib/router'

import { FileText } from 'lucide-react'
import { msg } from '@/i18n'
import { CodeEditor, CodeViewer, DiffViewer } from '@/domain/Code/Code'
import { envHref } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { errorText, useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import { ManifestPreview } from '@/domain/Manifests/ManifestPreview'
import { manifestKeys, useManifestRevisions, useManifests } from '@/domain/Manifests/requests'
import type { EnvServiceManifestSummary, ManifestRevision } from '@/api/schema'
import { k8sManifestApi } from '../api'
import { isApiError } from '@/lib/request/errors'
import { containsMask } from '../util'
import { CreateManifestDrawer } from './CreateManifestDrawer'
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
  Notice,
  PageLoading,
  PaneFill,
  PaneSection,
  RowActions,
  SectionTitle,
  Select,
  SideList,
  SplitPanel,
  Status,
  StatusDot,
  SubTabs,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
  useCloseGuard,
  useConfirm,
  useUnsavedGuard,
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
  namespace: string
  failedTest: boolean
}

export function ContainerManifestsPane({ head, ...access }: ManifestAccess & { head: ReactNode }) {
  const { env, canWrite, canReadCatalog } = access
  const { service } = useParams()
  const navigate = useNavigate()
  const list = useManifests(env)
  const [q, setQ] = useState('')
  const [creating, setCreating] = useState(false)
  const canCreate = canWrite && canReadCatalog && !!list.data && !list.error

  const all = useMemo(
    () => (list.isError ? [] : (list.data?.items ?? [])),
    [list.data, list.isError],
  )
  const filtered = useMemo(() => {
    const kw = q.trim().toLowerCase()
    return all.filter((item) => !kw || item.serviceName.toLowerCase().includes(kw))
  }, [all, q])
  const active = all.find((x) => x.serviceName === service)
  usePageCrumbs([
    { label: M.listLabel, to: active ? envHref(env, 'config/files/manifests') : undefined },
    active && { label: active.serviceName },
  ])
  const open = (svc: string) =>
    navigate(envHref(env, 'config/files/manifests/' + encodeURIComponent(svc)))
  // 没选服务时打开左栏的第一个，右栏不留一块“请选择”的空白
  const first = !q && !service ? filtered[0] : undefined
  if (first)
    return (
      <Navigate
        replace
        to={envHref(env, 'config/files/manifests/' + encodeURIComponent(first.serviceName))}
      />
    )

  let right
  if (list.error) right = <ErrorState error={list.error} onRetry={() => void list.refetch()} />
  else if (list.isLoading) right = <PageLoading />
  else if (!all.length) {
    right = (
      <EmptyState
        title={M.emptyTitle}
        description={M.emptyDesc}
        action={
          canCreate ? <Button onClick={() => setCreating(true)}>{M.create}</Button> : undefined
        }
      />
    )
  } else if (!active) {
    right = (
      <BlockState
        icon={<FileText size={40} strokeWidth={1.2} aria-hidden />}
        title={service ? msg.shell.states.objectGone(M.listLabel) : M.pick}
      />
    )
  } else {
    right = (
      <ConfirmProvider key={active.serviceName}>
        <ManifestServiceDetail {...access} summary={active} />
      </ConfirmProvider>
    )
  }

  return (
    <>
      <SplitPanel
        side={
          <SideList
            label={M.listLabel}
            head={head}
            search={{ value: q, onChange: setQ, placeholder: M.search }}
            groups={
              filtered.length > 0
                ? [
                    {
                      items: filtered.map((item) => ({
                        key: item.serviceName,
                        label: item.serviceName,
                        count:
                          item.pendingCount > 0
                            ? M.pendingBadge(item.pendingCount)
                            : item.activeRevision
                              ? M.revLabel(item.activeRevision.revision)
                              : undefined,
                        title: item.serviceName,
                      })),
                    },
                  ]
                : []
            }
            selected={active?.serviceName}
            onSelect={open}
            empty={list.isLoading ? undefined : all.length > 0 ? M.noMatch : M.emptyTitle}
            create={canCreate ? { label: M.create, onClick: () => setCreating(true) } : undefined}
          />
        }
      >
        {right}
      </SplitPanel>
      {canCreate && creating && (
        <CreateManifestDrawer
          env={env}
          existing={all.map((item) => item.serviceName)}
          onClose={() => setCreating(false)}
          onOpen={(svc) => {
            setCreating(false)
            setQ('')
            open(svc)
          }}
        />
      )}
    </>
  )
}

function ManifestServiceDetail({
  env,
  summary,
  canWrite,
  canReadCatalog,
  canReadParams,
  namespace,
  failedTest,
}: ManifestAccess & { summary: EnvServiceManifestSummary }) {
  const revs = useManifestRevisions(env, summary.serviceName)
  const confirm = useConfirm()
  const activeContent = summary.activeRevision?.content ?? summary.latestPending?.content ?? ''
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState('')
  const [reviewing, setReviewing] = useState(false)
  const [tab, setTab] = useState('content')
  const [sp, setSp] = useSearchParams()
  const revId = sp.get('rev')
  const revisions = revs.data?.items ?? []
  const viewing = revisions.find((r) => r.id === revId)
  const setViewing = (r: ManifestRevision | null) =>
    setSp(
      (p) => {
        if (r && r.id !== summary.activeRevision?.id) p.set('rev', r.id)
        else p.delete('rev')
        return p
      },
      { replace: true },
    )
  const [compare, setCompare] = useState<ManifestRevision | null>(null)

  const dirty = editing && draft !== activeContent
  useUnsavedGuard(dirty)
  const cancelEdit = useCloseGuard(dirty, () => {
    setEditing(false)
    setDraft('')
    save.reset()
  })
  const masked = containsMask(draft)
  const canSave = dirty && !masked && !!draft.trim()

  const invalidate = [manifestKeys.list(env)]
  const save = useAction(
    () => k8sManifestApi.create(env, summary.serviceName, { content: draft }),
    {
      invalidate,
      errorToast: false,
      onSuccess: (r) => {
        void toast.success(M.saved(r.revision))
        setEditing(false)
        setDraft('')
        setReviewing(false)
        setViewing(null)
      },
    },
  )
  const adopt = useAction((id: string) => k8sManifestApi.adopt(env, summary.serviceName, id), {
    invalidate,
    success: M.adopted,
    onSuccess: () => {
      setViewing(null)
      setTab('content')
    },
  })
  const ignore = useAction((id: string) => k8sManifestApi.ignore(env, summary.serviceName, id), {
    invalidate,
    success: M.ignored,
    onSuccess: () => {
      setViewing(null)
      setTab('content')
    },
  })

  const confirmAdopt = (r: ManifestRevision) =>
    void confirm({
      title: M.adoptTitle(r.revision),
      content: `${summary.serviceName} · ${M.revLabel(r.revision)} · ${M.adoptBody}`,
      okText: M.adopt,
      onOk: () => adopt.mutateAsync(r.id),
    })

  const confirmIgnore = (r: ManifestRevision) =>
    void confirm({
      title: M.ignoreTitle(r.revision),
      content: `${summary.serviceName} · ${M.revLabel(r.revision)} · ${M.ignoreBody}`,
      okText: M.ignore,
      onOk: () => ignore.mutateAsync(r.id),
    })

  const currentRev = viewing ?? summary.activeRevision ?? summary.latestPending ?? revisions[0]
  if (revs.error) return <ErrorState error={revs.error} onRetry={() => void revs.refetch()} />
  if (revs.isLoading) return <BlockState title={M.revision} />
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
      render: (_, r) => <span className="font-mono font-semibold">{M.revLabel(r.revision)}</span>,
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
              !!summary.activeRevision && {
                key: 'compare',
                label: F.compare,
                onClick: () => setCompare(r),
              },
              canWrite &&
                r.status !== 'ignored' && {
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
      {!editing && (
        <SubTabs
          aria-label={summary.serviceName}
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
                  {canWrite && !editing && !viewing && (
                    <Button
                      variant="outline"
                      onClick={() => {
                        setDraft(activeContent)
                        setEditing(true)
                        save.reset()
                      }}
                    >
                      {F.edit}
                    </Button>
                  )}
                  {editing && (
                    <>
                      <Button
                        variant="outline"
                        onClick={() => void cancelEdit()}
                        disabled={save.isPending}
                      >
                        {F.cancelEdit}
                      </Button>
                      <Button disabled={!canSave} onClick={() => setReviewing(true)}>
                        {F.save}
                      </Button>
                    </>
                  )}
                </>
              }
            >
              <span className="flex flex-wrap items-center gap-2">
                {summary.serviceName}
                <Tag>
                  {M.revLabel(currentRev.revision)} · {M.status[currentRev.status]}
                </Tag>
                {summary.pendingCount > 0 && (
                  <StatusDot tone="warning">{M.pendingBadge(summary.pendingCount)}</StatusDot>
                )}
              </span>
            </SectionTitle>
            {editing && masked && <Notice type="warning">{M.reenter}</Notice>}
            {summary.pendingCount > 0 && (
              <Notice type="warning">{M.pendingNotice(summary.pendingCount)}</Notice>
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
          <PaneFill>
            {editing ? (
              <CodeEditor
                value={draft}
                onChange={setDraft}
                language="yaml"
                ariaLabel={summary.serviceName}
                fill
                onSave={() => canSave && setReviewing(true)}
              />
            ) : (
              <CodeViewer
                value={currentRev?.content ?? ''}
                language="yaml"
                ariaLabel={summary.serviceName}
                fill
              />
            )}
          </PaneFill>
        </>
      )}
      {tab === 'preview' &&
        (canReadCatalog && canReadParams ? (
          applied(currentRev) ? (
            <ManifestPreview
              key={currentRev.id}
              env={env}
              service={summary.serviceName}
              revisionId={currentRev.id}
              sourceVersionId={currentRev.sourceVersionId}
              defaultNamespace={namespace}
              notice={failedTest && <Notice type="warning">{M.clusterFailed}</Notice>}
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
                summary.activeRevision && (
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
      <FormModal
        open={reviewing}
        title={F.diffTitle}
        width={800}
        onClose={() => setReviewing(false)}
        onSubmit={() => canSave && save.mutate()}
        submitting={save.isPending}
        submitText={F.save}
        error={save.error ? manifestError(save.error) : undefined}
      >
        {draft.includes('Secret') ? (
          <Notice type="warning">{M.secretReview}</Notice>
        ) : (
          <>
            <Notice type="info">{F.diffBody}</Notice>
            <DiffViewer before={activeContent} after={draft} language="yaml" />
          </>
        )}
      </FormModal>
      <FormModal
        open={!!compare}
        title={
          compare && summary.activeRevision
            ? `${M.revLabel(summary.activeRevision.revision)} · ${M.revLabel(compare.revision)}`
            : ''
        }
        width={800}
        onClose={() => setCompare(null)}
        onSubmit={() => setCompare(null)}
        readOnly
      >
        {compare && summary.activeRevision && (
          <DiffViewer
            before={summary.activeRevision.content}
            after={compare.content}
            language="yaml"
          />
        )}
      </FormModal>
    </>
  )
}

function manifestError(error: unknown) {
  return (
    (isApiError(error) && error.fieldErrors.map((f) => f.message).join(' · ')) || errorText(error)
  )
}
