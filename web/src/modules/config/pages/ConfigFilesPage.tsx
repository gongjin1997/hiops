// 配置文件（docs/design/页面设计.md 7.10，P2）：左栏顶部切换“配置文件”“容器清单”。
// 配置文件按部署目标分组，右栏是选中文件的内容：标题行右侧用修订下拉切换查看旧修订，内容铺满右栏（PaneFill）。
// 第一次保存是 V1，内容变化生成下一修订；保存前显示“当前修改差异”；可以选回旧修订（另存为新修订）。没选文件时打开第一个。
// 容器清单按服务列出（sections/ContainerManifestsPane.tsx）。
// 地址：config/files、config/files/{id}（查看旧修订用 ?rev=）；config/files/manifests、config/files/manifests/{服务}。
import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { Link, Navigate, useLocation, useNavigate, useParams, useSearchParams } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { FileText } from 'lucide-react'
import { msg } from '@/i18n'
import { CodeEditor, CodeViewer, DiffViewer } from '@/domain/Code/Code'
import { envHref } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction, errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import {
  configKeys,
  fileApi,
  useConfigFiles,
  useConfigFileVersions,
  useDeployTargets,
  type ConfigFile,
} from '../api'
import { useManifestCluster } from '@/lib/env/manifestCluster'
import { ContainerManifestsPane } from '../sections/ContainerManifestsPane'
import { languageOf, useEnvAccess } from '../util'
import {
  BlockState,
  Button,
  ConfirmProvider,
  EmptyState,
  ErrorState,
  Form,
  FormDrawer,
  FormModal,
  Input,
  Notice,
  PageLoading,
  PaneFill,
  Panel,
  PaneSection,
  SectionTitle,
  Segmented,
  Select,
  SideList,
  SplitPanel,
  Tag,
  toast,
  useCloseGuard,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

const F = msg.config.files
const NAME_RULE = /\.(properties|ya?ml)$/i

export function ConfigFilesPage({ section = 'files' }: { section?: 'files' | 'manifests' }) {
  const { env, can } = useEnvAccess()
  const navigate = useNavigate()
  const canWrite = can('config.file:write')
  const cluster = useManifestCluster(env)
  const location = useLocation()
  const M = F.manifests
  const files = envHref(env, 'config/files')
  if (section === 'manifests' && !cluster.ready) {
    if (cluster.loading)
      return (
        <Panel padding="none">
          <BlockState title={M.clusterLoading} />
        </Panel>
      )
    if (cluster.state !== 'unknown')
      return <Navigate replace to={files} state={{ fromManifest: env }} />
    return (
      <Panel padding="none">
        <BlockState
          title={M.clusterError}
          action={
            <>
              <Button variant="outline" onClick={cluster.retry}>
                {msg.common.retry}
              </Button>{' '}
              <Link to={files}>{F.sections.files}</Link>
            </>
          }
        />
      </Panel>
    )
  }
  const head = cluster.ready ? (
    <Segmented
      block
      value={section}
      onChange={(v) =>
        navigate(envHref(env, v === 'manifests' ? 'config/files/manifests' : 'config/files'))
      }
      options={[
        { value: 'files', label: F.sections.files },
        { value: 'manifests', label: F.sections.manifests },
      ]}
      aria-label={F.sectionLabel}
    />
  ) : cluster.loading ? null : cluster.state === 'unknown' ? (
    <Notice
      type="error"
      action={
        <Button variant="link" onClick={cluster.retry}>
          {msg.common.retry}
        </Button>
      }
    >
      {M.clusterError}
    </Notice>
  ) : location.state?.fromManifest === env ? (
    <Notice
      action={
        can('system.environment:read') && (
          <Link to={`/console/admin/environments/${encodeURIComponent(env)}/k8s`}>
            {M.manageCluster}
          </Link>
        )
      }
    >
      {cluster.state === 'denied'
        ? M.clusterDenied
        : cluster.state === 'disabled'
          ? M.clusterDisabled
          : M.clusterMissing}
    </Notice>
  ) : null
  // 两个类别是不同的组件：切换时搜索词和新建抽屉随之重置。
  return section === 'manifests' ? (
    <ContainerManifestsPane
      key={`${env}:${canWrite}:${can('delivery.project:read')}:${can('delivery.param:read')}`}
      env={env}
      canWrite={canWrite}
      head={head}
      canReadCatalog={can('delivery.project:read')}
      canReadParams={can('delivery.param:read')}
      namespace={cluster.namespace}
      failedTest={cluster.failedTest}
    />
  ) : (
    <ConfigFileList key={`${env}:${canWrite}`} env={env} canWrite={canWrite} head={head} />
  )
}

function ConfigFileList({
  env,
  canWrite,
  head,
}: {
  env: string
  canWrite: boolean
  head: ReactNode
}) {
  const { id } = useParams()
  const navigate = useNavigate()
  const location = useLocation()
  const files = useConfigFiles(env)
  const targets = useDeployTargets(env)
  const [q, setQ] = useState('')
  const [creating, setCreating] = useState(false)
  const all = useMemo(
    () => (files.isError ? [] : (files.data?.items ?? [])),
    [files.data, files.isError],
  )
  const selected = all.find((f) => f.id === id)
  usePageCrumbs([selected && { label: selected.name }])

  const targetName = (slug: string) =>
    targets.data?.environments.find((t) => t.slug === slug)?.name ?? slug
  const appName = (slug: string) =>
    targets.data?.applications.find((a) => a.slug === slug)?.name || slug
  const groups = useMemo(() => {
    const kw = q.trim().toLowerCase()
    const m = new Map<string, ConfigFile[]>()
    for (const f of all) {
      if (kw && !f.name.toLowerCase().includes(kw)) continue
      const list = m.get(f.environment) ?? []
      list.push(f)
      m.set(f.environment, list)
    }
    return [...m.entries()].sort(([a], [b]) => a.localeCompare(b))
  }, [all, q])

  const open = (f: ConfigFile) => navigate(envHref(env, `config/files/${encodeURIComponent(f.id)}`))
  // 没选文件时打开左栏的第一个，右栏不留一块“请选择”的空白
  const first = !q ? groups[0]?.[1][0] : undefined
  if (!id && first)
    return (
      <Navigate
        replace
        to={{ pathname: envHref(env, `config/files/${encodeURIComponent(first.id)}`) }}
        state={location.state}
      />
    )

  let right
  if (files.error) right = <ErrorState error={files.error} onRetry={() => void files.refetch()} />
  else if (files.isLoading) right = <PageLoading />
  else if (!all.length) {
    right = (
      <EmptyState
        title={F.emptyTitle}
        description={F.emptyDesc}
        action={
          canWrite ? <Button onClick={() => setCreating(true)}>{F.create}</Button> : undefined
        }
      />
    )
  } else if (!selected) {
    right = id ? (
      <BlockState
        icon={<FileText size={40} strokeWidth={1.2} aria-hidden />}
        title={msg.shell.states.objectGone(F.listLabel)}
      />
    ) : (
      <BlockState icon={<FileText size={40} strokeWidth={1.2} aria-hidden />} title={F.pick} />
    )
  } else {
    right = (
      <ConfirmProvider key={`${env}:${selected.id}:${canWrite ? 1 : 0}`}>
        <FileDetail
          key={selected.id}
          env={env}
          file={selected}
          targetName={targetName(selected.environment)}
          appName={selected.application && appName(selected.application)}
          canWrite={canWrite}
        />
      </ConfirmProvider>
    )
  }

  return (
    <>
      <SplitPanel
        side={
          <SideList
            label={F.listLabel}
            head={head}
            search={{ value: q, onChange: setQ, placeholder: F.search }}
            groups={groups.map(([target, list]) => ({
              label: targetName(target),
              items: list.map((f) => ({
                key: f.id,
                label: f.name,
                count: F.revision(f.version),
                title: f.name,
              })),
            }))}
            selected={id}
            onSelect={(fid) => {
              const f = all.find((x) => x.id === fid)
              if (f) open(f)
            }}
            empty={files.isLoading ? undefined : all.length > 0 ? F.noMatch : F.emptyTitle}
            create={canWrite ? { label: F.create, onClick: () => setCreating(true) } : undefined}
          />
        }
      >
        {right}
      </SplitPanel>
      {canWrite && (
        <CreateFileDrawer
          env={env}
          open={creating}
          targets={targets.data?.environments ?? []}
          applications={(targets.data?.applications ?? []).filter((a) => !a.archived)}
          onClose={() => setCreating(false)}
          onCreated={(f) => {
            setCreating(false)
            setQ('')
            open(f)
          }}
        />
      )}
    </>
  )
}

interface EditBase {
  version: number
  versionId: string
  content: string
}

function FileDetail({
  env,
  file,
  targetName,
  appName,
  canWrite,
}: {
  env: string
  file: ConfigFile
  targetName: string
  appName?: string
  canWrite: boolean
}) {
  const [sp, setSp] = useSearchParams()
  const client = useQueryClient()
  const versions = useConfigFileVersions(env, file.id)
  const confirm = useConfirm()
  const [editBase, setEditBase] = useState<EditBase | null>(null)
  const editing = editBase !== null
  const [draft, setDraft] = useState(file.content)
  const [reviewing, setReviewing] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [compare, setCompare] = useState<ConfigFile | null>(null)
  const [compareDraftLatest, setCompareDraftLatest] = useState(false)

  const dirty = editing && editBase !== null && draft !== editBase.content
  const remoteAdvanced =
    editing &&
    editBase !== null &&
    (file.version !== editBase.version || file.versionId !== editBase.versionId)
  useUnsavedGuard(dirty)
  useEffect(() => {
    if (remoteAdvanced) setReviewing(false)
  }, [remoteAdvanced])

  // 严格区分合法 V0（?rev=0）与未传 rev，避免旧版 V0 修订被当作 0 假值忽略。
  const rawRev = sp.get('rev')
  const hasRevParam = rawRev !== null && rawRev !== ''
  const revParam = hasRevParam && /^\d+$/.test(rawRev) ? Number(rawRev) : undefined
  const viewing =
    revParam !== undefined && revParam !== file.version
      ? versions.data?.items.find((v) => v.version === revParam)
      : undefined
  const revMissing = hasRevParam && revParam !== file.version && versions.isSuccess && !viewing
  const lang = languageOf(file.name)

  const save = useAction(
    (req: { expectedVersion: number; content: string }) => fileApi.update(env, file.id, req),
    {
      invalidate: [configKeys.files(env), configKeys.fileHistory(env, file.id)],
      errorToast: false,
      onSuccess: (r) => {
        void toast.success(F.saved(r.version))
        setEditBase(null)
        setReviewing(false)
        setConflict(false)
        setCompareDraftLatest(false)
        if (sp.has('rev'))
          setSp(
            (p) => {
              p.delete('rev')
              return p
            },
            { replace: true },
          )
      },
    },
  )

  const onSaveError = (err: unknown) => {
    if (isApiError(err) && err.status === 409) {
      setConflict(true)
      setReviewing(false)
      void client.invalidateQueries({ queryKey: configKeys.files(env) })
      void client.invalidateQueries({ queryKey: configKeys.fileHistory(env, file.id) })
    }
  }

  const restore = (v: ConfigFile) => {
    const expectedVersion = file.version
    void confirm({
      title: F.restoreTitle(v.version),
      content: F.restoreBody,
      okText: F.restore,
      onOk: () =>
        save.mutateAsync({ expectedVersion, content: v.content }, { onError: onSaveError }),
    })
  }

  const exitEdit = () => {
    setEditBase(null)
    setDraft(file.content)
    setConflict(false)
    setReviewing(false)
    setCompareDraftLatest(false)
    save.reset()
  }

  const rebaseToLatest = () => {
    setEditBase({ version: file.version, versionId: file.versionId, content: file.content })
    setConflict(false)
    setCompareDraftLatest(false)
    save.reset()
  }

  const cancelEdit = useCloseGuard(dirty, exitEdit)
  const canOpenReview = dirty && !conflict && !remoteAdvanced && !save.isPending
  const lookingUp = hasRevParam && revParam !== file.version && versions.isLoading
  // 修订 0 是合法的旧修订，不能当空值处理
  const setRev = (v?: number) =>
    setSp(
      (p) => {
        if (v !== undefined && v !== file.version) p.set('rev', String(v))
        else p.delete('rev')
        return p
      },
      { replace: true },
    )
  const back = () => setRev()
  const list = versions.isError ? [] : (versions.data?.items ?? [])
  const sameAsCurrent = !!viewing && viewing.content === file.content

  return (
    <>
      <PaneSection>
        <SectionTitle
          extra={
            <>
              {!editing && (
                <Select
                  className="w-36"
                  aria-label={F.revisions}
                  value={viewing?.version ?? file.version}
                  onChange={(v: number) => setRev(v)}
                  options={(list.length ? list : [file]).map((v) => ({
                    value: v.version,
                    label:
                      v.version === file.version
                        ? F.revisionCurrent(v.version)
                        : F.revision(v.version),
                  }))}
                />
              )}
              {viewing && (
                <Button variant="outline" onClick={() => setCompare(viewing)}>
                  {F.compare}
                </Button>
              )}
              {viewing && canWrite && (
                <Button
                  variant="outline"
                  disabled={sameAsCurrent}
                  title={sameAsCurrent ? F.restoreSameContent : undefined}
                  onClick={() => restore(viewing)}
                >
                  {F.restore}
                </Button>
              )}
              {canWrite && !editing && !hasRevParam && (
                <Button
                  variant="outline"
                  onClick={() => {
                    setEditBase({
                      version: file.version,
                      versionId: file.versionId,
                      content: file.content,
                    })
                    setDraft(file.content)
                    setConflict(false)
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
                  <Button
                    title={!dirty ? F.noChange : undefined}
                    disabled={!canOpenReview}
                    onClick={() => setReviewing(true)}
                  >
                    {F.save}
                  </Button>
                </>
              )}
            </>
          }
        >
          <span className="flex flex-wrap items-center gap-2">
            {file.name}
            <Tag>{targetName}</Tag>
            {appName && <Tag title={F.application}>{appName}</Tag>}
          </span>
        </SectionTitle>
        {versions.error && (
          <Notice
            type="error"
            action={
              <Button variant="outline" onClick={() => void versions.refetch()}>
                {msg.common.retry}
              </Button>
            }
          >
            {errorText(versions.error)}
          </Notice>
        )}
        {(viewing || (hasRevParam && revParam === file.version)) && (
          <Notice
            type="info"
            action={
              <Button variant="link" onClick={back}>
                {F.backCurrent}
              </Button>
            }
          >
            {F.viewing(viewing?.version ?? file.version)}
          </Notice>
        )}
        {revMissing && (
          <Notice
            type="warning"
            action={
              <Button variant="link" onClick={back}>
                {F.backCurrent}
              </Button>
            }
          >
            {F.revMissing}
          </Notice>
        )}
        {(conflict || remoteAdvanced) && (
          <Notice
            type="warning"
            action={
              editing && remoteAdvanced ? (
                <div className="flex flex-wrap items-center gap-2">
                  <Button variant="outline" onClick={() => setCompareDraftLatest(true)}>
                    {F.compareLatest}
                  </Button>
                  <Button variant="outline" onClick={rebaseToLatest}>
                    {F.rebaseLatest(file.version)}
                  </Button>
                </div>
              ) : (
                <Button
                  variant="outline"
                  onClick={() => void client.invalidateQueries({ queryKey: configKeys.files(env) })}
                >
                  {F.retryLatest}
                </Button>
              )
            }
          >
            {remoteAdvanced && editBase
              ? F.conflictWithLatest(editBase.version, file.version)
              : F.conflict}
          </Notice>
        )}
      </PaneSection>
      <PaneFill>
        {lookingUp ? (
          <PageLoading />
        ) : hasRevParam && versions.error ? null : editing ? (
          <CodeEditor
            value={draft}
            onChange={setDraft}
            language={lang}
            ariaLabel={file.name}
            fill
            onSave={() => canOpenReview && setReviewing(true)}
          />
        ) : (
          <CodeViewer
            value={viewing ? viewing.content : file.content}
            language={lang}
            ariaLabel={file.name}
            fill
          />
        )}
      </PaneFill>
      <FormModal
        open={reviewing}
        title={F.diffTitle}
        width={800}
        onClose={() => setReviewing(false)}
        onSubmit={() =>
          editBase &&
          canOpenReview &&
          save.mutate(
            { expectedVersion: editBase.version, content: draft },
            { onError: onSaveError },
          )
        }
        submitting={save.isPending}
        submitText={F.save}
        error={save.error && !conflict ? errorText(save.error) : undefined}
      >
        <Notice type="info">{F.diffBody}</Notice>
        <DiffViewer before={editBase?.content ?? file.content} after={draft} language={lang} />
      </FormModal>
      <FormModal
        open={!!compare}
        title={compare ? `${F.revision(compare.version)} · ${F.revision(file.version)}` : ''}
        width={800}
        onClose={() => setCompare(null)}
        onSubmit={() => setCompare(null)}
        readOnly
      >
        {compare && <DiffViewer before={compare.content} after={file.content} language={lang} />}
      </FormModal>
      <FormModal
        open={compareDraftLatest}
        title={F.compareLatestTitle(file.version)}
        width={800}
        onClose={() => setCompareDraftLatest(false)}
        onSubmit={() => setCompareDraftLatest(false)}
        readOnly
      >
        <DiffViewer before={file.content} after={draft} language={lang} />
      </FormModal>
    </>
  )
}

interface NewFile {
  name: string
  environment: string
  application?: string
  content: string
}

type Choice = { slug: string; name: string }

function CreateFileDrawer({
  env,
  open,
  targets,
  applications,
  onClose,
  onCreated,
}: {
  env: string
  open: boolean
  targets: Choice[]
  applications: Choice[]
  onClose: () => void
  onCreated: (f: ConfigFile) => void
}) {
  const [form] = Form.useForm<NewFile>()
  const [dirty, setDirty] = useState(false)
  const name = (Form.useWatch('name', form) as string | undefined) ?? ''
  const create = useAction(
    (v: NewFile) =>
      fileApi.create(env, {
        name: v.name.trim(),
        environment: v.environment,
        ...(v.application ? { application: v.application } : {}),
        content: v.content,
      }),
    {
      form,
      success: F.created,
      invalidate: [configKeys.files(env)],
      errorToast: false,
      onSuccess: (f) => {
        form.resetFields()
        setDirty(false)
        onCreated(f)
      },
    },
  )
  return (
    <FormDrawer
      open={open}
      title={F.formTitle}
      onClose={() => {
        form.resetFields()
        setDirty(false)
        create.reset()
        onClose()
      }}
      onSubmit={() => form.submit()}
      submitting={create.isPending}
      submitText={msg.config.itemForm.create}
      error={create.error ? errorText(create.error) : undefined}
      dirty={dirty}
    >
      <Form
        form={form}
        initialValues={{ content: '' }}
        onFinish={(v) => create.mutate(v)}
        onValuesChange={() => setDirty(true)}
      >
        <Form.Item
          name="name"
          label={F.name}
          extra={F.nameRule}
          rules={[
            { required: true, whitespace: true, message: F.nameRequired },
            { pattern: NAME_RULE, message: F.nameRule },
          ]}
        >
          <Input placeholder={F.namePlaceholder} maxLength={128} autoFocus spellCheck={false} />
        </Form.Item>
        <Form.Item
          name="environment"
          label={F.target}
          rules={[{ required: true, message: F.targetRequired }]}
        >
          <Select options={targets.map((t) => ({ value: t.slug, label: t.name || t.slug }))} />
        </Form.Item>
        <Form.Item name="application" label={F.application} extra={F.applicationHint}>
          <Select
            clearable
            searchable
            placeholder={F.applicationAny}
            options={applications.map((a) => ({
              value: a.slug,
              label: a.name ? F.targetOption(a.name, a.slug) : a.slug,
            }))}
          />
        </Form.Item>
        <Form.Item
          name="content"
          label={F.content}
          extra={F.sizeLimit}
          rules={[{ required: true, message: F.contentRequired }]}
        >
          <CodeEditor value="" language={languageOf(name)} ariaLabel={F.content} minHeight={320} />
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
