// 配置文件 › 容器清单（docs/design/页面设计.md 7.10，P5-20 第 4 项 / B24）：按环境和服务维护容器清单修订、对比版本基线提议并采用或忽略。
// 左栏按服务列出，地址 config/files/manifests/{服务}，没选服务时打开第一个；左栏顶部的类别切换由配置文件页传入。
// 右栏顶部是“内容、预览、修订历史”三个页签：内容铺满右栏（PaneFill），修订历史是一张表。
import { useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Link, Navigate, useNavigate, useParams, useSearchParams } from '@/lib/router'

import { FileText } from 'lucide-react'
import { msg } from '@/i18n'
import { CodeEditor, CodeViewer, DiffViewer } from '@/domain/Code/Code'
import { envHref } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { errorText, useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import {
  configKeys,
  k8sManifestApi,
  useK8sManifestRevisions,
  useK8sManifests,
  type EnvK8sManifestSummary,
  type K8sManifestRevision,
} from '../api'
import { isApiError } from '@/lib/request/errors'
import { useQueryClient } from '@tanstack/react-query'
import { VersionChoice } from '@/domain/VersionChoice/VersionChoice'
import type { Option } from '@/domain/VersionChoice/candidates'
import { readServices, useCreateScope, useManifestServices } from '../manifestCatalog'
import P from '../manifestMessages.json'
import { ManifestPreviewPane } from './ManifestPreview'
import {
  BlockState,
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  EmptyState,
  ErrorState,
  Form,
  FormDrawer,
  FormModal,
  Input,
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
  const list = useK8sManifests(env)
  const [q, setQ] = useState('')
  const [creating, setCreating] = useState(false)
  const accessScope = useCreateScope(env)
  const canCreate = !!accessScope.key && canWrite && canReadCatalog && !!list.data && !list.error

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
  const open = (svc: string, revision?: string) =>
    navigate(
      envHref(
        env,
        'config/files/manifests/' +
          encodeURIComponent(svc) +
          (revision ? '?rev=' + encodeURIComponent(revision) : ''),
      ),
    )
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
      {canCreate && creating && accessScope.key && (
        <CreateManifestDrawer
          key={accessScope.key}
          scope={accessScope.key}
          current={accessScope.current}
          env={env}
          existing={all}
          onClose={() => setCreating(false)}
          onCreated={(svc, revision) => {
            setCreating(false)
            setQ('')
            open(svc, revision)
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
}: ManifestAccess & { summary: EnvK8sManifestSummary }) {
  const revs = useK8sManifestRevisions(env, summary.serviceName)
  const confirm = useConfirm()
  const activeContent = summary.activeRevision?.content ?? summary.latestPending?.content ?? ''
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState('')
  const [reviewing, setReviewing] = useState(false)
  const [tab, setTab] = useState('content')
  const [sp, setSp] = useSearchParams()
  const revId = sp.get('rev')
  const revisions = revs.data?.items ?? []
  const selected = revisions.filter(
    (r) => r.id === revId && r.envId === env && r.serviceName === summary.serviceName,
  )
  const viewing = selected.length === 1 ? selected[0] : undefined
  const setViewing = (r: K8sManifestRevision | null) =>
    setSp(
      (p) => {
        if (r && r.id !== summary.activeRevision?.id) p.set('rev', r.id)
        else p.delete('rev')
        return p
      },
      { replace: true },
    )
  const [compare, setCompare] = useState<K8sManifestRevision | null>(null)

  const dirty = editing && draft !== activeContent
  useUnsavedGuard(dirty)
  const cancelEdit = useCloseGuard(dirty, () => {
    setEditing(false)
    setDraft('')
    save.reset()
  })
  const masked = containsMask(draft)
  const canSave = dirty && !masked && !!draft.trim()

  const invalidate = [configKeys.manifests(env), configKeys.manifestRevs(env, summary.serviceName)]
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

  const confirmAdopt = (r: K8sManifestRevision) =>
    void confirm({
      title: M.adoptTitle(r.revision),
      content: `${summary.serviceName} · ${M.revLabel(r.revision)} · ${M.adoptBody}`,
      okText: M.adopt,
      onOk: () => adopt.mutateAsync(r.id),
    })

  const confirmIgnore = (r: K8sManifestRevision) =>
    void confirm({
      title: M.ignoreTitle(r.revision),
      content: `${summary.serviceName} · ${M.revLabel(r.revision)} · ${M.ignoreBody}`,
      okText: M.ignore,
      onOk: () => ignore.mutateAsync(r.id),
    })

  const currentRev = viewing ?? summary.activeRevision ?? summary.latestPending ?? revisions[0]
  if (revs.error) return <ErrorState error={revs.error} onRetry={() => void revs.refetch()} />
  if (revs.isLoading) return <BlockState title={M.revision} />
  if (
    !currentRev ||
    currentRev.envId !== env ||
    currentRev.serviceName !== summary.serviceName ||
    (revId && !viewing)
  )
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

  const revColumns: Column<K8sManifestRevision>[] = [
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
          <ManifestPreviewPane
            key={currentRev.id}
            env={env}
            revision={currentRev}
            revisions={revisions}
            onSelect={setViewing}
            namespace={namespace}
            failedTest={failedTest}
          />
        ) : (
          <BlockState title={M.noPreview} />
        ))}
      {tab === 'history' && (
        <DataTable<K8sManifestRevision>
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

interface NewManifestInput {
  serviceName: string
  summary?: string
  content: string
}

// Secret 由服务端投影为脱敏标记。前端阻止直接回写，完整 YAML 仍由保存接口校验。
function containsMask(content: string) {
  return content.trim() === M.mask || (content.includes('Secret') && content.includes(M.mask))
}

function manifestError(error: unknown) {
  return (
    (isApiError(error) && error.fieldErrors.map((f) => f.message).join(' · ')) || errorText(error)
  )
}

interface CreateProps {
  env: string
  scope: string
  current: () => boolean
  existing: EnvK8sManifestSummary[]
  onClose: () => void
  onCreated: (svc: string, revision?: string) => void
}

function CreateManifestDrawer({ env, existing, onClose, onCreated, scope, current }: CreateProps) {
  const [form] = Form.useForm<NewManifestInput>()
  const [dirty, setDirty] = useState(false)
  const [version, setVersion] = useState<Option>()
  const catalog = useManifestServices(env, scope, version)
  const services = !catalog.error && !catalog.isFetching ? (catalog.data ?? []) : []
  const client = useQueryClient()
  const request = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => request.current?.abort(), [])
  const [saving, setSaving] = useState(false)
  const editor = useRef<HTMLDivElement>(null)
  const chosen = Form.useWatch('serviceName', form)
  const duplicate = existing.some((item) => item.serviceName === chosen)
  const goToExisting = useCloseGuard(dirty, () => onCreated(chosen))
  const [formError, setFormError] = useState('')
  const select = (next?: Option) => {
    if (!current() || saving) return
    setVersion(next)
    form.resetFields(['serviceName'])
    setFormError('')
  }
  function rejectFields(fields: { name: keyof NewManifestInput; errors: string[] }[]) {
    form.setFields(fields)
    const name = fields[0].name
    requestAnimationFrame(() => {
      if (!current()) return
      form.scrollToField(name, { block: 'center', focus: true })
      if (name === 'content')
        editor.current?.querySelector<HTMLElement>('[contenteditable="true"]')?.focus()
    })
  }
  const submit = async (values: NewManifestInput) => {
    if (request.current || !current()) return
    const controller = new AbortController()
    const active = () => !controller.signal.aborted && current()
    request.current = controller
    setSaving(true)
    setFormError('')
    let sent = false
    try {
      const service = values.serviceName
      const names = await readServices(env, version, controller.signal)
      if (!active()) return
      if (!names.includes(service) || existing.some((row) => row.serviceName === service)) {
        rejectFields([{ name: 'serviceName', errors: [M.invalidService] }])
        void catalog.refetch()
        return
      }
      sent = true
      const saved = await k8sManifestApi.create(
        env,
        service,
        {
          content: values.content,
          summary: values.summary?.trim(),
        },
        controller.signal,
      )
      if (!active()) return
      if (
        typeof saved?.id !== 'string' ||
        !saved.id.trim() ||
        saved.envId !== env ||
        saved.serviceName !== service ||
        saved.status !== 'active' ||
        !Number.isSafeInteger(saved.revision) ||
        saved.revision < 1
      )
        throw new Error(P.failed)
      await client.invalidateQueries({ queryKey: configKeys.manifests(env) })
      if (!active()) return
      const savedList = client.getQueryData<{ items: EnvK8sManifestSummary[] }>(
        configKeys.manifests(env),
      )
      const latest = savedList?.items?.find((row) => row.serviceName === service)?.activeRevision
      onCreated(
        service,
        latest?.id === saved.id &&
          latest.revision === saved.revision &&
          latest.envId === env &&
          latest.serviceName === service
          ? undefined
          : saved.id,
      )
    } catch (err) {
      if (!active()) return
      if (isApiError(err) && err.status === 422) {
        const fields: { name: keyof NewManifestInput; errors: string[] }[] = []
        for (const { field } of err.fieldErrors) {
          const name = field === 'service' ? 'serviceName' : field
          if (name === 'serviceName' || name === 'content' || name === 'summary') {
            fields.push({
              name,
              errors: [
                name === 'serviceName'
                  ? M.invalidService
                  : name === 'summary'
                    ? P.description
                    : P.content,
              ],
            })
          }
        }
        if (fields.length) rejectFields(fields)
        else setFormError(P.rejected)
        if (fields.some((f) => f.name === 'serviceName')) void catalog.refetch()
      } else if (isApiError(err) && [401, 403, 404].includes(err.status)) {
        setFormError(P.expired)
        setVersion(undefined)
        form.resetFields(['serviceName'])
      } else setFormError(sent ? P.failed : P.changed)
    } finally {
      if (active()) setSaving(false)
      request.current = null
    }
  }
  return (
    <FormDrawer
      open
      title={M.create}
      onClose={() => {
        if (!saving) onClose()
      }}
      onSubmit={() => form.submit()}
      submitting={saving}
      submitText={msg.config.itemForm.create}
      error={formError}
      dirty={dirty}
    >
      <Form
        form={form}
        disabled={saving}
        scrollToFirstError
        initialValues={{ content: '' }}
        onFinish={submit}
        onValuesChange={() => {
          setDirty(true)
          setFormError('')
        }}
      >
        <Form.Item extra={M.versionHint}>
          <VersionChoice env={env} scope={scope} selected={version} change={select} />
        </Form.Item>
        {catalog.error ? (
          <ErrorState error={new Error(P.changed)} onRetry={() => void catalog.refetch()} />
        ) : !version ? (
          <Notice>{P.choose}</Notice>
        ) : (
          !catalog.isFetching &&
          !services.length && (
            <Notice action={<Link to={envHref(env, 'delivery/service-catalog')}>{M.catalog}</Link>}>
              {M.noService}
            </Notice>
          )
        )}
        <Form.Item
          name="serviceName"
          label={M.serviceName}
          rules={[
            { required: true, message: M.serviceRequired },
            {
              validator: (_, name) => {
                if (name && !services.includes(name))
                  return Promise.reject(new Error(M.invalidService))
                if (existing.some((item) => item.serviceName === name))
                  return Promise.reject(new Error(M.duplicate))
                return Promise.resolve()
              },
            },
          ]}
          extra={
            duplicate && (
              <Button variant="link" onClick={() => void goToExisting()}>
                {M.openExisting}
              </Button>
            )
          }
        >
          <Select
            aria-label={M.serviceName}
            searchable
            placeholder={M.servicePlaceholder}
            loading={catalog.isFetching}
            disabled={saving || !services.length}
            options={services.map((name) => ({ label: name, value: name }))}
          />
        </Form.Item>
        <Form.Item name="summary" label={M.summary}>
          <Input aria-label={M.summary} placeholder={M.summaryPlaceholder} maxLength={256} />
        </Form.Item>
        <div ref={editor}>
          <Form.Item
            name="content"
            label={F.content}
            extra={M.contentHint}
            rules={[
              { required: true, whitespace: true, message: F.contentRequired },
              {
                validator: (_, v: string) =>
                  containsMask(v ?? '') ? Promise.reject(new Error(M.reenter)) : Promise.resolve(),
              },
            ]}
          >
            <CodeEditor
              value=""
              language="yaml"
              ariaLabel={F.content}
              minHeight={320}
              readOnly={saving}
            />
          </Form.Item>
        </div>
      </Form>
    </FormDrawer>
  )
}
