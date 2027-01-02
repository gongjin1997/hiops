// 导入表格（DESIGN.md「导入与导出」）：选文件 → 看清每一行会怎样 → 确认写入。
// 核对由服务端按真的写入跑一遍再撤销，看到什么写进去就是什么；有一行不对，整份都不写。
import { useEffect, useMemo, useRef, useState } from 'react'
import { FileSpreadsheet } from 'lucide-react'
import {
  Button,
  type Column,
  DataTable,
  errorContent,
  FileButton,
  FileDrop,
  LOADED,
  Modal,
  Notice,
  Spinner,
  StatRow,
  StatTile,
  StatusTag,
  toast,
} from '@/kit'
import { msg } from '@/i18n'
import { saveCsv } from '@/lib/download'
import { cn } from '@/lib/utils'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { statusOf } from '@/lib/status'
import {
  type ImportLine,
  type ImportResult,
  importSheet,
  saveTemplate,
  type SheetSource,
  maxSheetBytes,
} from './sheet'

const T = msg.sheet
const ACCEPT =
  '.xlsx,.csv,text/csv,application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'
type Action = ImportLine['action']
const ORDER: Action[] = ['error', 'create', 'update', 'same']

const columns: Column<ImportLine>[] = [
  {
    key: 'name',
    title: T.cols.name,
    width: 176,
    render: (_, r) => r.name || msg.common.empty,
  },
  { key: 'row', title: T.cols.row, width: 56, align: 'right', dataIndex: 'row' },
  {
    key: 'action',
    title: T.cols.action,
    width: 88,
    render: (_, r) => (
      <StatusTag tone={statusOf('importRow', r.action).tone} icon={false}>
        {statusOf('importRow', r.action).label}
      </StatusTag>
    ),
  },
  {
    key: 'detail',
    title: T.cols.detail,
    // 错在哪、改了什么要看全，这一列换行，一条一行
    ellipsis: false,
    render: (_, r) => {
      const lines = r.problems?.length
        ? r.problems.map((p) => (p.column ? p.column + msg.common.colon : '') + p.message)
        : (r.changes ?? []).map((c) => T.change(c.column, c.from, c.to))
      if (!lines.length) return msg.common.empty
      return (
        <ul className={cn('break-words py-0.5', r.problems?.length && 'text-destructive')}>
          {lines.map((line) => (
            <li key={line}>{line}</li>
          ))}
        </ul>
      )
    },
  },
]

export function ImportDialog({
  env,
  source,
  onClose,
  onDone,
}: {
  env: string
  source: SheetSource
  onClose: () => void
  /** 写入成功：刷新列表 */
  onDone: () => void
}) {
  const [file, setFile] = useState<File>()
  const [result, setResult] = useState<ImportResult>()
  const [only, setOnly] = useState<Action>()
  const [page, setPage] = useState({ page: 1, pageSize: 20 })
  const [phase, setPhase] = useState<'idle' | 'checking' | 'writing'>('idle')
  const [error, setError] = useState<unknown>()
  const [stale, setStale] = useState(false)
  const work = useRef<AbortController>(undefined)
  const title = useRef<HTMLDivElement>(null)
  useEffect(() => () => work.current?.abort(), [])

  const template = useAction(() => saveTemplate(env, source))

  async function check(picked: File, again = false) {
    work.current?.abort()
    const now = (work.current = new AbortController())
    setFile(picked)
    setPhase('checking')
    setError(undefined)
    setStale(again)
    if (!again) setResult(undefined)
    try {
      const next = await importSheet(env, source, picked, undefined, now.signal)
      if (now.signal.aborted) return
      setResult(next)
      setOnly(next.failed ? 'error' : undefined)
      setPage((p) => ({ ...p, page: 1 }))
      title.current?.focus()
    } catch (e) {
      if (now.signal.aborted) return
      setResult(undefined)
      setError(e)
    } finally {
      if (work.current === now) setPhase('idle')
    }
  }

  async function write() {
    if (!file || !result) return
    const now = (work.current = new AbortController())
    setPhase('writing')
    setError(undefined)
    try {
      const done = await importSheet(env, source, file, result.previewId, now.signal)
      if (now.signal.aborted) return
      void toast.success(T.done(done.created, done.updated))
      onDone()
      onClose()
    } catch (e) {
      if (now.signal.aborted) return
      // 核对之后别人改过：不能照旧写，重新核对一遍给人看
      if (isApiError(e) && e.status === 409) return void check(file, true)
      setError(e)
      setPhase('idle')
    }
  }

  const pick = (files: File[]) => {
    if (files.length > 1) return void toast.warning(T.oneFile)
    if (files[0]?.size > maxSheetBytes) return void toast.warning(T.tooLarge)
    if (files[0]) void check(files[0])
  }

  const rows = useMemo(() => {
    const all = (result?.rows ?? []).filter((r) => !only || r.action === only)
    return only ? all : [...all].sort((a, b) => ORDER.indexOf(a.action) - ORDER.indexOf(b.action))
  }, [result, only])
  const pending = result ? result.created + result.updated : 0
  const count: Record<Action, number> = {
    create: result?.created ?? 0,
    update: result?.updated ?? 0,
    same: result?.unchanged ?? 0,
    error: result?.failed ?? 0,
  }
  const saveProblems = () =>
    saveCsv(
      T.problemFile(source.label),
      T.problemHead,
      (result?.rows ?? []).flatMap((r) =>
        (r.problems ?? []).map((p) => [r.row, r.name, p.column, p.message]),
      ),
    )

  return (
    <Modal
      open
      width={result ? 880 : 520}
      title={T.importTitle(source.label)}
      locked={phase === 'writing'}
      maskClosable={!result}
      onClose={onClose}
      footer={
        result ? (
          <>
            {result.failed > 0 && (
              <Button variant="link" className="mr-auto" onClick={saveProblems}>
                {T.problems}
              </Button>
            )}
            <FileButton
              accept={ACCEPT}
              inputLabel={T.repick}
              disabled={phase !== 'idle'}
              onPick={(f) => pick([f])}
            >
              {T.repick}
            </FileButton>
            {result.failed === 0 && pending > 0 ? (
              <Button
                loading={phase === 'writing'}
                disabled={phase === 'checking'}
                onClick={() => void write()}
              >
                {T.submit(pending)}
              </Button>
            ) : (
              <Button variant="outline" onClick={onClose}>
                {msg.common.close}
              </Button>
            )}
          </>
        ) : (
          <Button variant="outline" onClick={onClose}>
            {msg.common.cancel}
          </Button>
        )
      }
    >
      {!result ? (
        <div className="flex flex-col gap-4">
          <FileDrop onPick={pick} busy={phase !== 'idle'} over={T.dropHere}>
            <div className="flex flex-col items-center gap-3 text-center text-sm">
              {phase === 'checking' ? (
                <span role="status" className="flex h-[76px] flex-col items-center gap-3">
                  <Spinner />
                  <span>
                    {T.reading}
                    <span className="block text-13 text-muted-foreground">{file?.name}</span>
                  </span>
                </span>
              ) : (
                <>
                  <FileSpreadsheet aria-hidden className="size-7 text-muted-foreground" />
                  <span className="flex flex-wrap items-center justify-center gap-2">
                    {T.drop}
                    <FileButton accept={ACCEPT} size="sm" onPick={(f) => pick([f])}>
                      {T.pick}
                    </FileButton>
                  </span>
                  <span className="text-13 text-muted-foreground">{T.accept}</span>
                </>
              )}
            </div>
          </FileDrop>
          {error !== undefined && (
            <Notice type="error" title={T.readFailed}>
              {errorContent(error)}
            </Notice>
          )}
          <div className="flex items-start justify-between gap-4 text-13 text-muted-foreground">
            <ul className="flex list-disc flex-col gap-1 pl-4">
              {T.rules.map((r) => (
                <li key={r}>{r}</li>
              ))}
            </ul>
            <Button
              variant="outline"
              size="sm"
              loading={template.isPending}
              onClick={() => template.mutate()}
            >
              {T.template}
            </Button>
          </div>
        </div>
      ) : (
        <div className="flex flex-col gap-4">
          <div
            ref={title}
            tabIndex={-1}
            role="status"
            aria-label={T.announce(count.create, count.update, count.same, count.error)}
            className="outline-none"
          >
            <StatRow bare>
              {(['create', 'update', 'same', 'error'] as Action[]).map((a) => (
                <StatTile
                  key={a}
                  label={statusOf('importRow', a).label}
                  value={count[a]}
                  tone={count[a] ? statusOf('importRow', a).tone : undefined}
                  pressed={only === a}
                  onClick={() => {
                    setOnly(only === a ? undefined : a)
                    setPage((p) => ({ ...p, page: 1 }))
                  }}
                />
              ))}
            </StatRow>
          </div>
          {stale && <Notice type="warning">{T.stale}</Notice>}
          {error !== undefined && <Notice type="error">{errorContent(error)}</Notice>}
          {result.failed > 0 ? (
            <Notice type="error">{T.blocked(result.failed)}</Notice>
          ) : (
            pending === 0 && <Notice>{T.nothing}</Notice>
          )}
          {!!result.ignoredColumns?.length && (
            <Notice type="warning">{T.ignored(result.ignoredColumns)}</Notice>
          )}
          <DataTable<ImportLine>
            variant="inset"
            ariaLabel={T.importTitle(source.label)}
            columns={columns}
            rowKey={(r) => String(r.row)}
            data={rows.slice((page.page - 1) * page.pageSize, page.page * page.pageSize)}
            total={rows.length}
            page={page.page}
            pageSize={page.pageSize}
            onPageChange={(p, pageSize) => setPage({ page: p, pageSize })}
            query={{ ...LOADED, isFetching: phase === 'checking' }}
            empty={{ title: T.noRows, compact: true }}
          />
        </div>
      )}
    </Modal>
  )
}
