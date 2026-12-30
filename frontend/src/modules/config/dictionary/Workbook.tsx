import { useLayoutEffect, useRef, useState } from 'react'

import { msg } from '@/i18n'
import type { DictItem } from '../api'
import { check, type Access } from './access'
import { confirmRows, denied, rejection, type Imported } from './model'
import { exportBook, importBook, validFile } from './service'
import L from './messages.json'
import { Button, FileField, Form, FormDrawer, Notice, Select } from '@/kit'

type Props = {
  access: Access
  disabled: boolean
  reload: () => Promise<DictItem[]>
  locate: (id: string) => void
  onExportError?: (message: string) => void
}
const D = msg.config.dictionary

export function Workbook({ access, disabled, reload, locate, onExportError }: Props) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [errors, setErrors] = useState<string[]>([])
  const [receipt, setReceipt] = useState<Imported[]>()
  const [selected, setSelected] = useState<string>()
  const [file, setFile] = useState<File>()
  const task = useRef<AbortController | null>(null)
  const input = useRef<HTMLButtonElement>(null)
  useLayoutEffect(() => () => task.current?.abort(), [])
  const began = () => {
    setBusy(true)
    setError('')
    setErrors([])
    return (task.current = new AbortController()).signal
  }
  const done = () => {
    if (task.current?.signal.aborted) return
    task.current = null
    setBusy(false)
  }
  const download = async () => {
    if (disabled || task.current) return
    onExportError?.('')
    const signal = began()
    try {
      await exportBook(access, signal)
    } catch (err) {
      if (!signal.aborted) {
        const message = denied(err) ? L.denied : rejection(err).join(' ') || L.exportError
        if (onExportError) onExportError(message)
        else setError(message)
      }
    } finally {
      done()
    }
  }
  const read = async (items: Imported[], signal: AbortSignal) => {
    const all = await reload()
    check(access, signal, true)
    confirmRows(items, all)
    setSelected(items[0].id)
  }
  const submit = async () => {
    if (task.current || !access.write || selected) return
    if (!receipt && (!validFile(file) || disabled)) {
      setError(disabled ? L.invalid : L.select)
      input.current?.focus()
      return
    }
    const signal = began()
    let items = receipt
    try {
      if (!items) {
        items = await importBook(access, file!, signal)
        setReceipt(items)
        setFile(undefined)
      }
      await read(items, signal)
    } catch (err) {
      if (signal.aborted) return
      if (denied(err)) {
        setError(L.denied)
        setFile(undefined)
      } else if (items) setError(L.readback)
      else {
        const lines = rejection(err)
        setErrors(lines)
        setError(lines.length ? L.rejected : L.failed)
        setFile(undefined)
        input.current?.focus()
      }
    } finally {
      done()
    }
  }
  const close = () => {
    if (task.current) return
    setOpen(false)
    setReceipt(undefined)
    setSelected(undefined)
    setFile(undefined)
    setErrors([])
    setError('')
  }
  const blocked = error === L.denied || error === L.failed
  return (
    <>
      {!open && !onExportError && error && <Notice type="error">{error}</Notice>}
      <Button
        variant="outline"
        disabled={disabled || busy}
        title={L.scope}
        loading={busy && !open}
        onClick={() => void download()}
      >
        {L.export}
      </Button>
      {access.write && (
        <Button
          variant="outline"
          disabled={disabled || busy}
          onClick={() => {
            setError('')
            onExportError?.('')
            setOpen(true)
          }}
        >
          {L.import}
        </Button>
      )}
      {open && (
        <FormDrawer
          open
          title={L.import + ' · ' + D.spaces[access.space]}
          onClose={close}
          onSubmit={() => void submit()}
          submitting={busy}
          readOnly={!!selected || blocked}
          dirty={!!file && !receipt}
          size={480}
          submitText={receipt ? L.again : L.add}
        >
          <div className="flex flex-col gap-4">
            {receipt ? (
              selected && (
                <>
                  <Notice type="success">
                    {L.complete} {receipt.length} {L.rows}
                  </Notice>
                  <Select
                    aria-label={L.result}
                    searchable
                    value={selected}
                    onChange={setSelected}
                    options={receipt.map((r) => ({
                      label: [L.row, r.row, L.line, r.code].join(' '),
                      value: r.id,
                    }))}
                  />
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      disabled={disabled || blocked}
                      onClick={() => {
                        if (!access.current()) {
                          setError(L.denied)
                          return
                        }
                        locate(selected)
                        close()
                      }}
                    >
                      {L.locate}
                    </Button>
                  </div>
                </>
              )
            ) : (
              <>
                <Form.Item className="mb-0" label={L.file} required htmlFor="dictionary-workbook">
                  <FileField
                    id="dictionary-workbook"
                    ref={input}
                    aria-label={L.file}
                    accept=".xlsx"
                    disabled={busy || blocked}
                    value={file}
                    onChange={(chosen) => {
                      setFile(chosen)
                      setError(validFile(chosen) ? '' : L.select)
                      setErrors([])
                    }}
                  />
                </Form.Item>
                <div className="flex flex-col gap-1 text-13 text-muted-foreground">
                  {L.rules.map((rule) => (
                    <span key={rule}>{rule}</span>
                  ))}
                </div>
                {access.space === 'platform' && <Notice type="warning">{D.riskNotice}</Notice>}
              </>
            )}
            {error && (
              <Notice type="error" title={error}>
                {errors.map((line, index) => (
                  <div key={index}>{line}</div>
                ))}
              </Notice>
            )}
          </div>
        </FormDrawer>
      )}
    </>
  )
}
