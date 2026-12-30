import { validSegment } from '@/lib/request/identifiers'
// 配置文件按应用分组，修订对比、保存和恢复共用一个编辑区。
import { useEffect, useMemo, useState } from 'react'
import { Navigate, useLocation, useNavigate, useParams, useSearchParams } from '@/lib/router'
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
  useApplications,
  useConfigFiles,
  useConfigFileVersions,
  type ConfigFile,
  type ConfigSummary,
} from '../api'
import { languageOf, useEnvAccess } from '../util'
import {
  Loading,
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
  PaneSection,
  SectionTitle,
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

export function ConfigFilesPage() {
  const { env, can } = useEnvAccess()
  const canWrite = can('config.file:write')
  const [search] = useSearchParams()
  const versionId = search.get('versionId')
  if (versionId !== null) return <RevisionTarget env={env} versionId={versionId} />
  return <ConfigFileList key={`${env}:${canWrite}`} env={env} canWrite={canWrite} />
}

// 从部署回执打开时先按不可变编号定位，避免列表自动选中另一个文件。
function RevisionTarget({ env, versionId }: { env: string; versionId: string }) {
  const lookup = useConfigFiles(env, versionId)
  if (lookup.error) return <ErrorState error={lookup.error} onRetry={() => void lookup.refetch()} />
  if (!lookup.data) return <PageLoading split />
  const rows = lookup.data.items
  const item = rows.length === 1 ? rows[0] : undefined
  if (
    !validSegment(item?.id) ||
    !versionId ||
    item.versionId !== versionId ||
    !Number.isSafeInteger(item.version) ||
    item.version < 1
  )
    return (
      <BlockState
        icon={<FileText size={40} strokeWidth={1.2} aria-hidden />}
        title={msg.shell.states.objectGone(F.revisions)}
      />
    )
  return (
    <Navigate
      replace
      to={envHref(env, `config/files/${encodeURIComponent(item.id)}?rev=${item.version}`)}
    />
  )
}

function ConfigFileList({ env, canWrite }: { env: string; canWrite: boolean }) {
  const { id } = useParams()
  const navigate = useNavigate()
  const location = useLocation()
  const files = useConfigFiles(env)
  const apps = useApplications(env)
  const [q, setQ] = useState('')
  const [creating, setCreating] = useState(false)
  const all = useMemo(
    () => (files.isError ? [] : (files.data?.items ?? [])),
    [files.data, files.isError],
  )
  const selected = all.find((f) => f.id === id)
  const empty = !id && !all.length
  const [search] = useSearchParams()
  const versions = useConfigFileVersions(env, selected, search.get('rev'))
  usePageCrumbs([selected && { label: selected.name }])

  const appName = (slug?: string) =>
    slug ? apps.data?.find((a) => a.slug === slug)?.name || slug : F.shared
  const groups = useMemo(() => {
    const kw = q.trim().toLowerCase()
    const m = new Map<string, ConfigSummary[]>()
    for (const f of all) {
      if (kw && !f.name.toLowerCase().includes(kw)) continue
      const app = f.application ?? ''
      const list = m.get(app) ?? []
      list.push(f)
      m.set(app, list)
    }
    return [...m.entries()].sort(([a], [b]) => a.localeCompare(b))
  }, [all, q])

  const open = (f: ConfigSummary) =>
    navigate(envHref(env, `config/files/${encodeURIComponent(f.id)}`))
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
  else if (files.isLoading)
    right = (
      <PaneSection>
        <Loading rows={8} />
      </PaneSection>
    )
  else if (empty) {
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
  } else if (!versions.data) {
    right = versions.error ? (
      <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />
    ) : (
      <PaneSection>
        <Loading rows={8} />
      </PaneSection>
    )
  } else {
    right = (
      <ConfirmProvider key={`${env}:${selected.id}:${canWrite ? 1 : 0}`}>
        <FileDetail
          key={selected.id}
          env={env}
          file={versions.data.current}
          versions={versions}
          appName={appName(selected.application)}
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
            search={{ value: q, onChange: setQ, placeholder: F.search }}
            groups={groups.map(([app, list]) => ({
              label: appName(app),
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
            empty={files.isSuccess ? (all.length > 0 ? F.noMatch : F.emptyTitle) : undefined}
            create={
              canWrite && !empty ? { label: F.create, onClick: () => setCreating(true) } : undefined
            }
          />
        }
      >
        {right}
      </SplitPanel>
      {canWrite && (
        <CreateFileDrawer
          env={env}
          open={creating}
          applications={(apps.data ?? []).filter((a) => !a.archived)}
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
  versions,
  env,
  file,
  appName,
  canWrite,
}: {
  env: string
  file: ConfigFile
  versions: ReturnType<typeof useConfigFileVersions>
  appName: string
  canWrite: boolean
}) {
  const [sp, setSp] = useSearchParams()
  const client = useQueryClient()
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

  const hasRevParam = sp.has('rev')
  const revParam = versions.data?.rev
  const viewing = versions.data?.viewing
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
  const canOpenReview = dirty && !conflict && !remoteAdvanced && !save.isPending && !versions.error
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
            <Tag title={F.application}>{appName}</Tag>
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
                <Button variant="outline" onClick={() => void versions.refetch()}>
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
        {editing ? (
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
  application?: string
  content: string
}

type Choice = { slug: string; name: string }

function CreateFileDrawer({
  env,
  open,
  applications,
  onClose,
  onCreated,
}: {
  env: string
  open: boolean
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
      submitText={msg.config.create}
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
        <Form.Item name="application" label={F.application} extra={F.applicationHint}>
          <Select
            clearable
            searchable
            placeholder={F.applicationAny}
            options={applications.map((a) => ({
              value: a.slug,
              label: a.name ? F.appOption(a.name, a.slug) : a.slug,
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
