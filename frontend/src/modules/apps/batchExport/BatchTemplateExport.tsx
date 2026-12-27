import { useLayoutEffect, useRef, useState } from 'react'

import { msg } from '@/i18n'
import { useNavigation } from '@/lib/auth'
import type { DeployTemplate } from '../api'
import V from '../versions/messages.json'
import M from './batchExportMessages.json'
import {
  entryName,
  exportable,
  prepareArchive,
  readExport,
  requestDownload,
  type ExportChoice,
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

type TableProps = DataTableProps<DeployTemplate> & {
  env: string
  allowed: boolean
  selectionKey: string
}

export function TemplateBatchTable({ env, allowed, selectionKey, ...props }: TableProps) {
  const nav = useNavigation(env)
  const [selected, setSelected] = useState<ExportChoice[]>([])
  const [open, setOpen] = useState(false)
  const [scope, setScope] = useState(selectionKey)
  const enabled = allowed && !props.query.error && nav.data?.environmentId === env
  const choices = enabled ? (props.data ?? []).filter(exportable) : []
  const revisions = new Map(choices.map((row) => [row.id, row.revision]))
  // 同一页刷新保留勾选，已选修订变化或不再可见时作废整批，不能悄悄换成最新版。
  if (scope !== selectionKey || selected.some((row) => revisions.get(row.id) !== row.revision)) {
    setScope(selectionKey)
    setSelected([])
    setOpen(false)
  }
  const enough = selected.length >= 2
  return (
    <>
      <DataTable
        {...props}
        selection={
          enabled
            ? {
                selected: selected.map((r) => r.id),
                onChange: (ids) => {
                  const picked = new Set(ids)
                  setSelected(
                    choices
                      .filter((row) => picked.has(row.id))
                      .map(({ id, name, version, revision }) => ({ id, name, version, revision })),
                  )
                },
                disabled: (row) => !exportable(row),
                actions: [
                  {
                    key: 'batchExport',
                    label: M.batch,
                    disabled: !enough || props.query.isFetching,
                    onClick: () => setOpen(true),
                  },
                ],
              }
            : undefined
        }
      />
      {enabled && open && enough && (
        <BatchDialog
          key={JSON.stringify(selected)}
          env={env}
          rows={selected}
          close={(clear) => {
            setOpen(false)
            if (clear) setSelected([])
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
  rows: ExportChoice[]
  close: (clear: boolean) => void
}) {
  const active = useRef(false)
  const [states, setStates] = useState<ExportState[]>([])
  const [result, setResult] = useState<Result>()
  const count = states.filter((v) => v === 'verified').length
  // 关闭、切环境、撤权或列表修订变化后，不让在途响应继续请求或下载。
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
          <DataTable<ExportChoice>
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
