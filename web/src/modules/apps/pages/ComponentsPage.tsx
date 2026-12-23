// 组件模板（docs/design/页面设计.md 7.4）。维护组件与将它展开到模板是两项独立权限。
import { useEffect, useRef, useState } from 'react'

import { Plus } from 'lucide-react'
import type { ComponentArchive, ComponentRecord } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { useListState } from '@/lib/list'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, deleteComponent, exportComponent, importComponent, useComponents } from '../api'
import { ComponentDetails, ComponentEditor } from '../sections/ComponentEditor'
import { ComponentPicker } from '../sections/ComponentPicker'
import {
  Button,
  type Column,
  DataTable,
  FileField,
  FormModal,
  Mono,
  NameLink,
  Person,
  RowActions,
  Tag,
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
  const perms = usePermissions(env)
  const canWrite = !perms.error && perms.has('deploy.component:write')
  const confirm = useConfirm()
  const list = useListState()
  const [editor, setEditor] = useState<{ id?: string; copy?: boolean }>()
  const [view, setView] = useState('')
  const [importing, setImporting] = useState(false)
  const [exporting, setExporting] = useState(false)
  const query = useComponents(env, { q: list.q, page: list.page, pageSize: list.pageSize })
  const del = useAction((row: ComponentRecord) => deleteComponent(env, row), {
    invalidate: [appsKeys.components(env)],
    success: C.removed,
    errorToast: false,
  })
  const download = useAction(async (row: ComponentRecord) => {
    const blob = await exportComponent(env, row.id)
    const href = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.download = `${row.code || row.name}-v${row.revision}.json`
    link.href = href
    link.click()
    setTimeout(() => URL.revokeObjectURL(href), 1000)
  })

  useEffect(() => {
    if (query.data && !query.isFetching && list.page > 1 && !query.data.items.length) {
      list.setPage(Math.max(1, Math.ceil(query.data.total / list.pageSize)))
    }
  }, [list, query.data, query.isFetching])

  if (editor && canWrite)
    return <ComponentEditor env={env} {...editor} close={() => setEditor(undefined)} />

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
      defaultHidden: true,
      render: (_, r) => C.revision(r.revision),
    },
    { key: 'steps', title: C.cols.steps, width: 80, align: 'right', render: (_, r) => r.stepCount },
    { key: 'category', title: C.category, width: 108, render: (_, r) => r.category || T.empty },
    {
      key: 'state',
      title: C.state,
      width: 104,
      render: (_, r) => (
        <span title={r.disabledReason}>
          <Tag>{r.disabled ? T.disabled : T.enabled}</Tag>
        </span>
      ),
    },
    {
      key: 'by',
      title: C.updatedBy,
      width: 128,
      defaultHidden: true,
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
      render: (_, row) => {
        const writable = canWrite && !row.readOnly
        return (
          <RowActions
            actions={[
              writable && { key: 'edit', label: T.edit, onClick: () => setEditor({ id: row.id }) },
              writable && {
                key: 'copy',
                label: T.copy,
                onClick: () => setEditor({ id: row.id, copy: true }),
              },
              { key: 'export', label: T.export, onClick: () => download.mutate(row) },
              writable && {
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
        )
      },
    },
  ]

  return (
    <>
      <DataTable<ComponentRecord>
        id="apps.components"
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
                <Button onClick={() => setEditor({})}>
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
  const [file, setFile] = useState<File>()
  const active = useRef(false)
  useEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])
  const upload = useAction(
    async () => {
      if (!file || file.size > 8 << 20) throw new Error(C.invalidFile)
      let archive: ComponentArchive
      try {
        archive = JSON.parse(await file.text())
      } catch {
        throw new Error(C.invalidFile)
      }
      if (
        !active.current ||
        archive?.formatVersion !== 1 ||
        !Array.isArray(archive.component?.steps)
      )
        throw new Error(C.invalidFile)
      return importComponent(env, archive)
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
      <p>{C.importHint}</p>
      <FileField
        aria-label={C.importTitle}
        disabled={upload.isPending}
        accept=".json,application/json"
        value={file}
        onChange={(f) => {
          upload.reset()
          setFile(f)
        }}
      />
    </FormModal>
  )
}
