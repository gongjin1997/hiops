import { useLayoutEffect, useRef, useState, type Key } from 'react'

import { msg } from '@/i18n'
import type { DeployTemplateListItem } from '@/api/schema'
import type { TemplateFileSource } from '../exportFile'
import V from '../versions/messages.json'
import M from './batchExportMessages.json'
import {
  entryName,
  prepareArchive,
  readExport,
  requestDownload,
  type ExportState,
} from './templateArchive'
import {
  Button,
  CopyText,
  DataTable,
  type DataTableProps,
  LOADED,
  Modal,
  Mono,
  Notice,
  StatusDot,
} from '@/kit'

type TableProps = DataTableProps<DeployTemplateListItem> & { env: string }

export function TemplateBatchTable({ env, ...props }: TableProps) {
  const [ids, setIds] = useState<Key[]>([])
  const [open, setOpen] = useState(false)
  const selected = (props.data ?? [])
    .filter((row) => ids.includes(row.id))
    .map(({ id, name, version, revision }) => ({ id, name, version, revision }))
  return (
    <>
      <DataTable
        {...props}
        selection={{
          selected: selected.map((r) => r.id),
          onChange: setIds,
          actions: [
            {
              key: 'batchExport',
              label: M.batch,
              disabled: selected.length < 2 || props.query.isFetching,
              onClick: () => setOpen(true),
            },
          ],
        }}
      />
      {open && selected.length > 1 && (
        <BatchDialog
          key={JSON.stringify(selected)}
          env={env}
          rows={selected}
          close={(clear) => {
            setOpen(false)
            if (clear) setIds([])
          }}
        />
      )}
    </>
  )
}

type Result = 'requested' | 'none' | 'stopped' | 'archiveError'

function BatchDialog({
  env,
  rows,
  close,
}: {
  env: string
  rows: TemplateFileSource[]
  close: (clear: boolean) => void
}) {
  const active = useRef(false)
  const [states, setStates] = useState<ExportState[]>([])
  const [result, setResult] = useState<Result>()
  const count = states.filter((v) => v === 'verified').length
  // 关闭后，在途的响应不再继续读取或下载。
  useLayoutEffect(
    () => () => {
      active.current = false
    },
    [],
  )
  const cancel = () => {
    active.current = false
    close(result === 'requested' && count === rows.length)
  }

  async function run() {
    if (active.current || result) return
    active.current = true
    const entries: Record<string, Uint8Array> = {}
    const progress: ExportState[] = []
    try {
      for (const [i, row] of rows.entries()) {
        setStates([...progress, 'reading'])
        const file = await readExport(env, row)
        if (!active.current) return
        progress.push(file.state)
        setStates([...progress])
        if (file.state === 'denied') {
          setResult('stopped')
          return
        }
        if (file.state === 'verified') entries[entryName(row, i)] = file.bytes
      }
      if (!Object.keys(entries).length) {
        setResult('none')
        return
      }
      const archive = await prepareArchive(entries)
      if (!active.current) return
      requestDownload(archive)
      setResult('requested')
    } catch {
      if (active.current) setResult('archiveError')
    }
  }

  const packed = result === 'requested'
  const status = (i: number) => {
    const state = states[i]
    if (!state) return result ? M.omitted : M.pending
    if (state === 'verified') return packed ? M.packed : result ? M.omitted : M.verified
    return M[state]
  }
  return (
    <Modal
      open
      width={800}
      title={M.title}
      onClose={cancel}
      okText={M.confirm}
      cancelText={msg.common.cancel}
      footer={
        result ? (
          <Button variant="outline" onClick={cancel}>
            {msg.common.close}
          </Button>
        ) : undefined
      }
      onOk={() => void run()}
      busy={!!states.length}
    >
      <div className="flex flex-col gap-3">
        {!result ? (
          <Notice>{M.hint}</Notice>
        ) : packed ? (
          <Notice type={count < rows.length ? 'warning' : 'info'}>
            {M.summary
              .replace('{included}', String(count))
              .replace('{excluded}', String(rows.length - count))}
          </Notice>
        ) : (
          <Notice type="error">{M[result]}</Notice>
        )}
        <div className="max-h-[18rem] overflow-auto [overflow-wrap:anywhere]">
          <DataTable<TemplateFileSource>
            variant="inset"
            noFoot
            ariaLabel={M.title}
            data={rows}
            rowKey={(row) => row.id}
            query={LOADED}
            empty={{ title: V.empty }}
            columns={[
              { key: 'order', title: M.order, width: 64, render: (_, __, i) => i + 1 },
              {
                key: 'name',
                title: msg.apps.templates.cols.name,
                ellipsis: false,
                dataIndex: 'name',
              },
              {
                key: 'version',
                title: V.title,
                width: 120,
                ellipsis: false,
                render: (_, row) => <Mono>{row.version}</Mono>,
              },
              {
                key: 'revision',
                title: V.revision,
                width: 174,
                render: (_, row) => <CopyText value={row.revision} head={7} />,
              },
              {
                key: 'state',
                title: M.state,
                width: 170,
                ellipsis: false,
                render: (_, __, i) => {
                  const state = states[i]
                  const tone =
                    !state || state === 'verified'
                      ? 'neutral'
                      : state === 'reading'
                        ? 'processing'
                        : 'error'
                  return <StatusDot tone={tone}>{status(i)}</StatusDot>
                },
              },
            ]}
          />
        </div>
      </div>
    </Modal>
  )
}
