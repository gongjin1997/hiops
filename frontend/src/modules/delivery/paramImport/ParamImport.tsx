import { useEffect, useMemo, useRef, useState } from 'react'

import { cn } from '@/lib/utils'
import { useQueryClient } from '@tanstack/react-query'
import { Download, Upload } from 'lucide-react'
import { msg } from '@/i18n'
import { newIdempotencyKey } from '@/lib/request/client'
import { parameterChangeKeys } from '../api'
import { importParameters, refusal, type Refusal } from './api'
import { count, fileLimit, readLocalFile, sample, type FileFormat } from './file'
import { conflicts, parseParameters, type Batch, type Existing, type ParamKind } from './validate'
import L from './messages.json'
import s from './paramImport.module.css'
import {
  Button,
  Bytes,
  DataTable,
  DescriptionList,
  FileButton,
  Hint,
  LOADED,
  Modal,
  Mono,
  Notice,
  Pagination,
  SectionTitle,
  Tag,
  toast,
} from '@/kit'

const P = msg.delivery.params
const pageSize = 10

function Preview({ batch, kind, format }: { batch: Batch; kind: ParamKind; format: FileFormat }) {
  const [page, setPage] = useState(1)
  const offset = (page - 1) * pageSize
  const all = batch.items.filter((r) => r.appid === 'ALL').length
  const rows = batch.items.slice(offset, offset + pageSize).map((r, i) => ({
    source: batch.locations[offset + i],
    key: r.key,
    mapping: r.mapping,
    scope: r.appid === 'ALL' ? P.scopeAllEnvs : P.scopeCurrentEnv,
    protection: r.sensitive ? L.encrypted : L.plain,
    masked: r.value ? L.mask : L.emptyValue,
  }))
  return (
    <div className="flex flex-col gap-2">
      <SectionTitle
        extra={
          <span role="status">
            {count(L.count, batch.items.length)} · {count(L.all, all)}
          </span>
        }
      >
        {L.preview}
      </SectionTitle>
      <Notice type="warning">
        {kind === 'global' ? L.replaceGlobal : L.replaceService}
        {L.overwrite}
      </Notice>
      <DataTable
        ariaLabel={L.preview}
        query={LOADED}
        data={rows}
        variant="inset"
        noFoot
        density="compact"
        rowKey={(r) => r.source}
        empty={{ title: L.empty }}
        columns={[
          {
            key: 'source',
            title: format === 'csv' ? L.line : L.index,
            dataIndex: 'source',
            width: 104,
          },
          {
            key: 'key',
            title: P.paramKey,
            ellipsis: false,
            render: (_, r) => <Mono>{r.key}</Mono>,
          },
          ...(kind === 'service'
            ? [
                {
                  key: 'mapping',
                  title: P.paramMapping,
                  ellipsis: false,
                  dataIndex: 'mapping' as const,
                },
              ]
            : []),
          { key: 'scope', title: P.paramScopeApp, dataIndex: 'scope', width: 100 },
          {
            key: 'protection',
            title: P.paramSensitive,
            width: 96,
            render: (_, r) => <Tag>{r.protection}</Tag>,
          },
          { key: 'masked', title: P.value, width: 104, dataIndex: 'masked' },
        ]}
      />
      <Pagination
        page={page}
        onChange={setPage}
        total={batch.items.length}
        pageSize={pageSize}
        sizes={null}
      />
    </div>
  )
}

function Issues({ title, issues }: { title: string; issues?: string[] }) {
  const [page, setPage] = useState(1)
  const summary = useRef<HTMLElement>(null)
  useEffect(() => {
    summary.current?.focus()
  }, [title, issues])
  const rows = issues ?? []
  const current = Math.min(page, Math.max(1, Math.ceil(rows.length / pageSize)))
  return (
    <Notice type="error">
      <div className="flex flex-col gap-1">
        <strong ref={summary} tabIndex={-1}>
          {title}
        </strong>
        {rows.slice((current - 1) * pageSize, current * pageSize).map((issue, i) => (
          <span key={i}>{issue}</span>
        ))}
        <Pagination
          page={current}
          onChange={setPage}
          total={rows.length}
          pageSize={pageSize}
          sizes={null}
        />
      </div>
    </Notice>
  )
}

interface Props {
  env: string
  kind: ParamKind
  existing?: Existing[]
  truncated?: boolean
  unavailable: boolean
  onImported: () => void
}

export function ParamImport({ env, kind, existing, truncated, unavailable, onImported }: Props) {
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [reading, setReading] = useState(false)
  const [pending, setPending] = useState(false)
  const [draft, setDraft] = useState<{
    batch: Batch
    format: FileFormat
    key: string
    name: string
    size: number
  }>()
  const [errors, setErrors] = useState<string[]>([])
  const [failure, setFailure] = useState<Refusal>()
  const trigger = useRef<HTMLButtonElement>(null)
  const choose = useRef<HTMLButtonElement>(null)
  const task = useRef<AbortController | null>(null)
  const locked = useRef(false)
  useEffect(() => () => task.current?.abort(), [])

  const issues = useMemo(
    () => (draft && existing ? conflicts(draft.batch, existing) : errors),
    [draft, existing, errors],
  )
  const confirmLabel = failure?.retry ? L.retry : L.submit
  const ready =
    open &&
    draft &&
    !reading &&
    !pending &&
    existing &&
    !unavailable &&
    !issues.length &&
    (!failure || failure.retry)

  function reset() {
    task.current?.abort()
    task.current = null
    setDraft(undefined)
    setFailure(undefined)
    setErrors([])
    setReading(false)
  }

  function close() {
    if (locked.current) return
    reset()
    setOpen(false)
  }

  async function select(file: File) {
    if (locked.current || !open) return
    reset()
    const format = file.name.split('.').pop()?.toLowerCase()
    if (!file.name.includes('.') || (format !== 'csv' && format !== 'json'))
      return setErrors([L.format])
    if (file.size > fileLimit) return setErrors([L.fileSize])
    const controller = new AbortController()
    task.current = controller
    setReading(true)
    try {
      const text = await readLocalFile(file, controller.signal)
      if (controller.signal.aborted) return
      const parsed = parseParameters(text, format, env, kind)
      if (parsed.batch)
        setDraft({
          batch: parsed.batch,
          format,
          key: newIdempotencyKey(),
          name: file.name,
          size: file.size,
        })
      else setErrors(parsed.issues)
    } catch {
      if (!controller.signal.aborted) setErrors([L.unreadable])
    } finally {
      if (!controller.signal.aborted) setReading(false)
    }
  }

  async function submit() {
    if (!ready || !draft || locked.current) return
    locked.current = true
    const controller = new AbortController()
    task.current = controller
    setPending(true)
    setFailure(undefined)
    // Keep values out of React Query's mutation cache. Invalidate only the submitted environment.
    const refresh = () =>
      Promise.all(
        parameterChangeKeys(env, kind).map((queryKey) => client.invalidateQueries({ queryKey })),
      )
    try {
      const n = await importParameters(env, kind, draft.batch, draft.key, controller.signal)
      await refresh()
      if (controller.signal.aborted) return
      if (n === undefined) return setFailure({ message: L.unknownResult, retry: true })
      void toast.success(count(L.success, n))
      onImported()
      setOpen(false)
      task.current = null
      setDraft(undefined)
    } catch (error) {
      const result = refusal(error, draft.batch)
      if (result.retry) void refresh()
      if (!controller.signal.aborted) setFailure(result)
    } finally {
      locked.current = false
      if (!controller.signal.aborted) setPending(false)
    }
  }

  return (
    <>
      <Button variant="outline" ref={trigger} onClick={() => setOpen(true)}>
        <Upload aria-hidden />
        {L.open}
      </Button>
      <Modal
        open={open}
        width={800}
        title={L[kind]}
        maskClosable={false}
        locked={pending}
        onOpened={() => {
          if (!task.current) choose.current?.focus()
        }}
        onClosed={() => trigger.current?.focus()}
        onClose={close}
        cancelText={msg.common.cancel}
        okText={confirmLabel}
        okDisabled={!ready}
        onOk={() => void submit()}
        busy={pending}
      >
        <div className={cn('flex flex-col gap-3', s.content)}>
          <div className="flex flex-col gap-1">
            <div className="flex flex-wrap items-center gap-2">
              <FileButton
                ref={choose}
                accept=".csv,.json"
                inputLabel={L.file}
                disabled={pending}
                onPick={(file) => void select(file)}
              >
                {failure?.issues ? L.reselect : L.choose}
              </FileButton>
              <Button variant="link" asChild>
                <a
                  href={'data:text/csv;charset=utf-8,' + encodeURIComponent(sample(kind))}
                  download={kind + '-params.csv'}
                >
                  <Download aria-hidden />
                  {L.sample}
                </a>
              </Button>
              {reading && <span role="status">{L.read}</span>}
              {draft && (
                <span>
                  <bdi>{draft.name}</bdi> · <Bytes value={draft.size} />
                </span>
              )}
            </div>
            <Hint>{L.formats}</Hint>
          </div>
          {/* 选好文件以后看的是预览，格式说明收起来 */}
          {!draft && (
            <DescriptionList
              columns={1}
              layout="horizontal"
              items={[
                { label: L.columnsLabel, value: L.columns },
                {
                  label: L.fieldsLabel,
                  value: (
                    <>
                      {L.fields}
                      {kind === 'service' && L.mapping}
                    </>
                  ),
                },
                {
                  label: L.sensitiveLabel,
                  value: (
                    <>
                      {L.sensitive}
                      {kind === 'global' && L.alias}
                    </>
                  ),
                },
              ]}
            />
          )}
          {unavailable ? (
            <Notice type="error">{L.listUnavailable}</Notice>
          ) : !existing ? (
            <Notice>{L.loading}</Notice>
          ) : (
            truncated && <Notice type="warning">{L.partial}</Notice>
          )}
          {!!issues.length && <Issues title={count(L.blocked, issues.length)} issues={issues} />}
          {draft && !issues.length && (
            <Preview key={draft.key} batch={draft.batch} kind={kind} format={draft.format} />
          )}
          {failure?.internal && <Notice type="error">{failure.internal}</Notice>}
          {failure && <Issues title={failure.message} issues={failure.issues} />}
        </div>
      </Modal>
    </>
  )
}
