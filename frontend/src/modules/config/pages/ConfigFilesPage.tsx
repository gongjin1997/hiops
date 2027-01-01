import { ConfigFileDrawer, useConfigUpload } from '../sections/ConfigFileDrawer'
import { formatBytes } from '@/lib/format'
import { validSegment } from '@/lib/request/identifiers'
// 配置文件按应用分组，修订对比、保存和恢复共用一个编辑区。
import { useMemo, useState } from 'react'
import { Navigate, useLocation, useNavigate, useParams, useSearchParams } from '@/lib/router'
import { useRevisionEditor } from '../sections/useRevisionEditor'

import { FileText } from 'lucide-react'
import { msg } from '@/i18n'
import { CodeViewer, DiffViewer } from '@/domain/Code/Code'
import { envHref } from '@/lib/env'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import {
  configKeys,
  fileApi,
  useConfigFiles,
  useConfigFileVersions,
  useConfigContent,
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
  FormModal,
  Hint,
  Notice,
  PageLoading,
  PaneFill,
  PaneSection,
  SectionTitle,
  Select,
  SideList,
  SplitPanel,
  Tag,
  useConfirm,
} from '@/kit'

const F = msg.config.files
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
  const [q, setQ] = useState('')
  const [creating, setCreating] = useState(false)
  const all = useMemo(() => files.data?.items ?? [], [files.data])
  const selected = all.find((f) => f.id === id)
  const empty = !id && !all.length
  const [search] = useSearchParams()
  const versions = useConfigFileVersions(env, selected, search.get('rev'))
  usePageCrumbs([selected && { label: selected.name }])

  const appName = (file: ConfigSummary) => file.applicationName || file.application || F.shared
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
  if (files.error && !selected)
    right = <ErrorState error={files.error} onRetry={() => void files.refetch()} />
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
          appName={appName(selected)}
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
            groups={groups.map(([, list]) => ({
              label: appName(list[0]),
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
      {canWrite && creating && (
        <ConfigFileDrawer
          env={env}
          onClose={() => setCreating(false)}
          onSaved={(f) => {
            setCreating(false)
            setQ('')
            open(f)
          }}
        />
      )}
    </>
  )
}

function FileDetail({
  versions,
  env,
  file,
  appName,
  canWrite,
}: {
  env: string
  file: ConfigSummary
  versions: ReturnType<typeof useConfigFileVersions>
  appName: string
  canWrite: boolean
}) {
  const [sp, setSp] = useSearchParams()
  const confirm = useConfirm()
  const [compare, setCompare] = useState(false)
  const [replacement, setReplacement] = useState<ConfigSummary>()

  const hasRevParam = sp.has('rev')
  const revParam = versions.data?.rev
  const viewing = versions.data?.viewing
  const revMissing = hasRevParam && revParam !== file.version && versions.isSuccess && !viewing
  const lang = languageOf(file.name)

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
  const current = useConfigContent(env, file, !viewing)
  const historical = useConfigContent(env, viewing, !!viewing)
  const shown = viewing ?? file
  const text = viewing ? historical : current
  const upload = useConfigUpload(env)
  const invalidate = [configKeys.files(env)]
  const edit = useRevisionEditor({
    current:
      current.data === undefined
        ? undefined
        : {
            id: file.versionId,
            label: F.revision(file.version),
            version: file.version,
            content: current.data,
          },
    name: file.name,
    language: lang,
    editable: canWrite && !hasRevParam,
    invalidate,
    progress: upload.progress,
    save: async (base, content) =>
      F.saved(
        (
          await upload.send(new Blob([content]), (uploadId, signal) =>
            fileApi.update(env, file.id, { expectedVersion: base.version, uploadId }, signal),
          )
        ).version,
      ),
    onSaved: back,
    error: versions.error,
    retry: () => void versions.refetch(),
  })
  const restoreAction = useAction(
    (source: { expectedVersion: number; restoreVersionId: string }) =>
      fileApi.update(env, file.id, source),
    { invalidate, onSuccess: back, success: (item) => F.saved(item.version), errorToast: false },
  )
  const restore = (v: ConfigSummary) =>
    void confirm({
      title: F.restoreTitle(v.version),
      content: F.restoreBody,
      okText: F.restore,
      onOk: () =>
        restoreAction.mutateAsync({ expectedVersion: file.version, restoreVersionId: v.versionId }),
    })
  const sameAsCurrent =
    !!viewing && viewing.sha256 === file.sha256 && viewing.sizeBytes === file.sizeBytes
  function compareVersions() {
    setCompare(true)
    if (current.data === undefined) void current.refetch()
    if (historical.data === undefined) void historical.refetch()
  }

  return (
    <>
      <PaneSection>
        <SectionTitle
          extra={
            <>
              {!edit.base && (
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
                <Button variant="outline" onClick={compareVersions}>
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
              {!edit.base && (
                <Button variant="outline" asChild>
                  <a href={fileApi.download(env, shown)} download={shown.name}>
                    {F.download}
                  </a>
                </Button>
              )}
              {!hasRevParam && canWrite && !edit.base && (
                <Button variant="outline" onClick={() => setReplacement(file)}>
                  {F.upload}
                </Button>
              )}
              {edit.actions}
            </>
          }
        >
          <span className="flex flex-wrap items-center gap-2">
            <span className="break-all">{file.name}</span>
            <Hint>{formatBytes(shown.sizeBytes)}</Hint>
            <Tag title={F.application}>{appName}</Tag>
          </span>
        </SectionTitle>
        {edit.notice}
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
      </PaneSection>
      <PaneFill>
        {edit.editor ??
          (text.isFetching && text.data === undefined ? (
            <Loading rows={8} />
          ) : text.isError ? (
            <Notice
              type="warning"
              action={
                <Button variant="outline" onClick={() => void text.refetch()}>
                  {msg.common.retry}
                </Button>
              }
            >
              {F.loadError}
            </Notice>
          ) : text.data === undefined ? (
            <Notice
              type="info"
              action={<Button onClick={() => void text.refetch()}>{F.load}</Button>}
            >
              {F.deferred}
            </Notice>
          ) : text.data === '' ? (
            <Notice type="info">{F.emptyFile}</Notice>
          ) : (
            <CodeViewer value={text.data} language={lang} ariaLabel={file.name} fill />
          ))}
      </PaneFill>
      {edit.modal}
      {replacement && (
        <ConfigFileDrawer
          env={env}
          target={replacement}
          onClose={() => setReplacement(undefined)}
          onSaved={() => setReplacement(undefined)}
        />
      )}
      <FormModal
        open={compare && !!viewing}
        title={viewing ? `${F.revision(viewing.version)} · ${F.revision(file.version)}` : ''}
        width={800}
        onClose={() => setCompare(false)}
        onSubmit={() => setCompare(false)}
        readOnly
      >
        {compare &&
          viewing &&
          (historical.isError || current.isError ? (
            <Notice
              type="warning"
              action={<Button onClick={compareVersions}>{msg.common.retry}</Button>}
            >
              {F.loadError}
            </Notice>
          ) : historical.data !== undefined && current.data !== undefined ? (
            <DiffViewer before={historical.data} after={current.data} language={lang} />
          ) : (
            <Loading rows={8} />
          ))}
      </FormModal>
    </>
  )
}
