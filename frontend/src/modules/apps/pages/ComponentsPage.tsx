// 步骤组件（页面设计「步骤组件」）。维护组件与将它展开到模板是两项独立权限。
import { useSectionPanel } from '@/lib/env/useSectionPanel'
import { useState } from 'react'

import { Plus } from 'lucide-react'
import { saveFile } from '@/lib/download'
import type { ComponentRecord } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useLastPage, useListState } from '@/lib/list'
import { errorText, useAction } from '@/lib/query/action'
import { enc, newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { useLocation, useNavigate } from '@/lib/router'
import { readArchive } from '../exportFile'
import { appsKeys, deleteComponent, exportComponent, importComponent, useComponents } from '../api'
import { ComponentDetails } from '../sections/ComponentEditor'
import { ComponentPicker } from '../sections/ComponentPicker'
import {
  Button,
  type Column,
  DataTable,
  FileField,
  FormModal,
  Hint,
  Mono,
  NameLink,
  Person,
  RowActions,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const C = msg.apps.components
const T = msg.common

export function ComponentsPage() {
  const env = useRequiredEnvId()
  return <Components key={env} env={env} />
}

function Components({ env }: { env: string }) {
  const panelHeader = useSectionPanel(env, 'apps.templates', 'components')
  const perms = usePermissions(env)
  const canWrite = !perms.error && perms.has('deploy.component:write')
  const confirm = useConfirm()
  const navigate = useNavigate()
  const { search } = useLocation()
  // 带上列表的条件，保存或取消后回到原来那一页
  const edit = (path: string) =>
    navigate(envHref(env, `apps/templates/components/${path}`), { state: { list: search } })
  const list = useListState()
  const [view, setView] = useState('')
  const [importing, setImporting] = useState(false)
  const [exporting, setExporting] = useState(false)
  const query = useComponents(env, { q: list.q, page: list.page, pageSize: list.pageSize })
  useLastPage(list, query.data?.total)
  const del = useAction((row: ComponentRecord) => deleteComponent(env, row), {
    invalidate: [appsKeys.components(env)],
    success: C.removed,
    errorToast: false,
  })
  const download = useAction(async (row: ComponentRecord) => {
    saveFile(await exportComponent(env, row.id), `${row.code || row.name}-v${row.revision}.json`)
  })

  const cols: Column<ComponentRecord>[] = [
    {
      key: 'name',
      title: C.name,
      render: (_, r) => <NameLink onClick={() => setView(r.id)}>{r.name}</NameLink>,
    },
    { key: 'code', title: C.code, width: 144, render: (_, r) => <Mono>{r.code || T.empty}</Mono> },
    {
      key: 'revision',
      title: msg.apps.editor.version,
      width: 96,
      showFrom: 1160,
      render: (_, r) => C.revision(r.revision),
    },
    { key: 'steps', title: C.cols.steps, width: 80, align: 'right', render: (_, r) => r.stepCount },
    { key: 'category', title: C.category, width: 108, render: (_, r) => r.category || T.empty },
    {
      key: 'state',
      title: C.state,
      width: 104,
      render: (_, r) => <Status domain="switch" value={r.disabled ? 'disabled' : 'active'} />,
    },
    {
      key: 'by',
      title: C.updatedBy,
      width: 128,
      showFrom: 1160,
      render: (_, r) => <Person name={formatActorName(r.updatedBy)} />,
    },
    {
      key: 'updated',
      title: C.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    {
      key: 'ops',
      title: C.cols.actions,
      width: canWrite ? 160 : 96,
      render: (_, row) => (
        <RowActions
          actions={[
            canWrite && {
              key: 'edit',
              label: T.edit,
              onClick: () => edit(`${enc(row.id)}/edit`),
            },
            canWrite && {
              key: 'copy',
              label: T.copy,
              onClick: () => edit(`new?from=${enc(row.id)}`),
            },
            { key: 'export', label: T.export, onClick: () => download.mutate(row) },
            canWrite && {
              key: 'delete',
              label: C.remove,
              danger: true,
              onClick: () =>
                void confirm({
                  title: C.removeTitle(row.name),
                  content: C.removeBody,
                  okText: C.remove,
                  danger: true,
                  onOk: () => del.mutateAsync(row),
                }),
            },
          ]}
        />
      ),
    },
  ]

  return (
    <>
      <DataTable<ComponentRecord>
        id="apps.components"
        panel={panelHeader}
        columns={cols}
        data={query.error ? undefined : query.data?.items}
        rowKey={(r) => r.id}
        query={query}
        total={query.data?.total}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={list.setPage}
        empty={{ title: C.empty, description: C.emptyDesc }}
        noMatch={list.filtered && { title: C.noMatch, onClear: list.reset }}
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: C.search },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: query.dataUpdatedAt,
          onRefresh: () => void query.refetch(),
          refreshing: query.isFetching,
          actions: (
            <div className="flex flex-wrap items-center gap-2">
              {canWrite && (
                <Button variant="outline" onClick={() => setImporting(true)}>
                  {T.import}
                </Button>
              )}
              <Button variant="outline" onClick={() => setExporting(true)}>
                {T.export}
              </Button>
              {canWrite && (
                <Button onClick={() => edit('new')}>
                  <Plus />
                  {C.add}
                </Button>
              )}
            </div>
          ),
        }}
      />
      {view && <ComponentDetails env={env} id={view} close={() => setView('')} />}
      {canWrite && importing && <ImportDialog env={env} close={() => setImporting(false)} />}
      {exporting && (
        <ComponentPicker
          env={env}
          download={(row) => download.mutateAsync(row)}
          close={() => setExporting(false)}
        />
      )}
    </>
  )
}

function ImportDialog({ env, close }: { env: string; close: () => void }) {
  const [file, setFile] = useState<{ value: File; key: string }>()
  const upload = useAction(
    async () => {
      if (!file) throw new Error(C.invalidFile)
      return importComponent(
        env,
        await readArchive(file.value, 'component', C.invalidFile),
        file.key,
      )
    },
    {
      errorToast: false,
      onSuccess: close,
      invalidate: [appsKeys.components(env)],
      success: C.imported,
    },
  )
  const error = upload.error
  const reason =
    isApiError(error) && error.fieldErrors.length
      ? error.fieldErrors.map((f) => `${f.field} · ${f.message}`).join(T.listSep)
      : error
        ? errorText(error)
        : undefined
  return (
    <FormModal
      open
      title={C.importTitle}
      onClose={close}
      onSubmit={() => upload.mutate()}
      submitText={T.import}
      submitting={upload.isPending}
      error={reason}
    >
      <div className="flex flex-col gap-3">
        <FileField
          aria-label={C.importTitle}
          disabled={upload.isPending}
          accept=".json,application/json"
          value={file?.value}
          onChange={(f) => {
            upload.reset()
            setFile(f && { value: f, key: newIdempotencyKey() })
          }}
        />
        <Hint>{C.importHint}</Hint>
      </div>
    </FormModal>
  )
}
