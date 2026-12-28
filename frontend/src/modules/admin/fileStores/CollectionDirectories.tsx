import { useCallback, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  directories,
  validDirectoryName,
  validDirectoryPath,
  type Directory,
  type DirectoryInput,
} from './directories'
import { useOperation } from './useOperation'
import D from './directories.json'
import L from './messages.json'
import shared from '../admin.module.css'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  Form,
  FormModal,
  Hint,
  Input,
  internalError,
  LOADED,
  Loading,
  Mono,
  Notice,
  RefreshButton,
  RowActions,
  SectionTitle,
  toast,
  useConfirm,
} from '@/kit'

interface Props {
  env: string
  name: string
  production: boolean
}

function safeFailure(error: unknown, fallback: string) {
  const failure = internalError(error)
  return failure?.content ?? failure?.text ?? fallback
}

const denied = (error: unknown) =>
  isApiError(error) && (error.status === 401 || error.status === 403)

export function CollectionDirectories(props: Props) {
  // 授权和路径不进入全局缓存。更换环境、主体或权限时连同确认框一起卸载。
  return (
    <ConfirmProvider>
      <DirectoryPanel {...props} />
    </ConfirmProvider>
  )
}

function DirectoryPanel({ env, name, production }: Props) {
  const listId = useId()
  const client = useQueryClient()
  const confirm = useConfirm()
  const [rows, setRows] = useState<Directory[]>()
  const [readError, setReadError] = useState<ReactNode>()
  const [warning, setWarning] = useState<ReactNode>()
  const [reload, setReload] = useState(0)
  const [forbidden, setForbidden] = useState(false)
  const [adding, setAdding] = useState(false)
  const remove = useOperation()
  const pending = useRef<{ id: string; revision: number; key: string } | undefined>(undefined)
  const current = useRef<AbortController | null>(null)

  useLayoutEffect(
    () => () => {
      toast.destroy(listId)
    },
    [listId],
  )

  function refresh() {
    setReadError(undefined)
    setRows(undefined)
    setReload((n) => n + 1)
  }

  const disallow = useCallback(() => {
    current.current?.abort()
    toast.destroy(listId)
    setRows(undefined)
    setAdding(false)
    setForbidden(true)
    pending.current = undefined
    void client.invalidateQueries({ queryKey: authKeys.navigation(env) })
  }, [client, env, listId])

  useLayoutEffect(() => {
    const controller = new AbortController()
    current.current = controller
    const { signal } = controller
    void directories.list(env, signal).then(
      (items) => {
        if (signal.aborted) return
        setRows(items)
        const last = pending.current
        if (last && !items.some((row) => row.id === last.id && row.revision === last.revision)) {
          pending.current = undefined
        }
      },
      (error) => {
        if (signal.aborted) return
        if (denied(error)) disallow()
        else setReadError(safeFailure(error, D.readFailed))
      },
    )
    return () => controller.abort()
  }, [env, reload, disallow])

  async function revoke(row: Directory) {
    const scope = current.current
    if (!scope || scope.signal.aborted || !rows?.includes(row) || remove.busy) return
    toast.destroy(listId)
    const ok = await confirm({
      title: (
        <span className="[overflow-wrap:anywhere]">
          {D.revoke} · {row.name}
        </span>
      ),
      content: (
        <>
          <strong>
            {name} · {L.revision} {row.revision}
          </strong>
          {msg.common.titleSep}
          {D.impact}
        </>
      ),
      danger: true,
      okText: D.confirm,
      productionLabel: production ? msg.common.productionTarget(name) : undefined,
      typeToConfirm: production ? row.name : undefined,
    })
    if (!ok || scope.signal.aborted) return
    const last = pending.current
    const key =
      last?.id === row.id && last.revision === row.revision ? last.key : newIdempotencyKey()
    pending.current = { id: row.id, revision: row.revision, key }
    setWarning(undefined)
    void remove.run(
      (signal) => directories.revoke(env, row, key, signal),
      () => {
        pending.current = undefined
        void toast.success({ key: listId, content: D.revoked })
        refresh()
      },
      (error) => {
        if (denied(error)) return disallow()
        const stale = isApiError(error) && [404, 409, 422].includes(error.status)
        if (stale) pending.current = undefined
        setWarning(stale ? D.stale : safeFailure(error, D.unknown))
        refresh()
      },
    )
  }

  if (forbidden)
    return (
      <div className={shared.section}>
        <Notice type="error">{D.denied}</Notice>
      </div>
    )
  const loading = !rows && !readError
  const locked = remove.busy || adding
  const again = () => {
    setWarning(undefined)
    refresh()
  }
  const columns: Column<Directory>[] = [
    { key: 'name', title: D.name, width: 200, render: (_, row) => row.name },
    { key: 'path', title: D.path, render: (_, row) => <Mono>{row.path}</Mono> },
    { key: 'revision', title: L.revision, width: 72, render: (_, row) => row.revision },
    {
      key: 'ops',
      title: msg.admin.common.actions,
      width: 100,
      render: (_, row) => (
        <RowActions
          actions={[
            {
              key: 'revoke',
              label: D.revoke,
              danger: true,
              disabled: locked,
              disabledReason: L.busy,
              onClick: () => void revoke(row),
            },
          ]}
        />
      ),
    },
  ]
  return (
    <section
      className="mx-6 mb-6 mt-0 flex min-w-0 flex-none flex-col gap-3 border-t pt-5 [overflow-wrap:anywhere]"
      aria-label={D.title}
    >
      <SectionTitle
        topic="repository"
        extra={
          <>
            <div className="flex flex-wrap items-center gap-2">
              {readError ? (
                <Button variant="outline" disabled={locked} loading={loading} onClick={again}>
                  {D.read}
                </Button>
              ) : (
                <RefreshButton
                  onRefresh={again}
                  refreshing={loading}
                  disabled={locked || loading}
                />
              )}
              <Button
                variant="outline"
                disabled={!rows || locked}
                onClick={() => {
                  toast.destroy(listId)
                  setWarning(undefined)
                  setAdding(true)
                }}
              >
                <Plus aria-hidden />
                {D.add}
              </Button>
            </div>
          </>
        }
      >
        {D.title}
      </SectionTitle>
      <Hint>{D.intro}</Hint>
      {warning && <Notice type="error">{warning}</Notice>}
      {readError && <Notice type="error">{readError}</Notice>}
      {loading && <Loading rows={2} />}
      {/* 行键用名称（环境内唯一）：授权编号不写进页面 */}
      {rows && (
        <DataTable<Directory>
          ariaLabel={D.title}
          variant="inset"
          noFoot
          columns={columns}
          data={rows}
          query={LOADED}
          rowKey={(row) => row.name}
          empty={{ title: D.empty }}
        />
      )}
      {adding && (
        <DirectoryEditor
          env={env}
          close={() => setAdding(false)}
          denied={disallow}
          saved={() => {
            setAdding(false)
            void toast.success({ key: listId, content: D.created })
            refresh()
          }}
          refresh={refresh}
          blocked={!rows}
          readError={readError}
        />
      )}
    </section>
  )
}

function DirectoryEditor({
  env,
  close,
  saved,
  denied: onDenied,
  refresh,
  blocked,
  readError,
}: {
  env: string
  close: () => void
  saved: () => void
  denied: () => void
  refresh: () => void
  blocked: boolean
  readError: ReactNode
}) {
  const [form] = Form.useForm<DirectoryInput>()
  const [dirty, setDirty] = useState(false)
  const [issue, setIssue] = useState<ReactNode>()
  const intent = useRef('')
  const { run, busy } = useOperation()
  const [invalid, setInvalid] = useState<(keyof DirectoryInput)[]>([])

  useLayoutEffect(() => {
    if (busy || !invalid.length) return
    const frame = requestAnimationFrame(() =>
      form.scrollToField(invalid[0], { focus: true, block: 'center' }),
    )
    return () => cancelAnimationFrame(frame)
  }, [busy, form, invalid])

  function reject(error: unknown) {
    if (denied(error)) return onDenied()
    if (isApiError(error) && [400, 404, 409, 422].includes(error.status)) {
      intent.current = ''
      if (error.status === 409 || error.status === 404) {
        setIssue(error.status === 409 ? D.duplicate : D.stale)
        refresh()
        return
      }
      const keys = new Set(error.fieldErrors.map((f) => f.field))
      const fields = (['name', 'path'] as const).filter((key) => keys.has(key))
      if (fields.length) {
        form.setFields(
          fields.map((name) => ({ name, errors: [name === 'name' ? D.badName : D.badPath] })),
        )
        setInvalid(fields)
      }
      if (!fields.length || keys.size > fields.length) setIssue(D.invalid)
      return
    }
    setIssue(safeFailure(error, D.unknown))
    refresh()
  }

  function submit(values: DirectoryInput) {
    if (busy || blocked) return
    const input = { name: values.name.trim(), path: values.path }
    intent.current ||= newIdempotencyKey()
    setInvalid([])
    setIssue(undefined)
    void run((signal) => directories.add(env, input, intent.current, signal), saved, reject)
  }

  return (
    <FormModal
      open
      title={D.add}
      onClose={close}
      onSubmit={() => (readError ? refresh() : form.submit())}
      submitText={readError ? D.read : D.create}
      submitting={busy || (blocked && !readError)}
      dirty={dirty}
      error={readError || issue}
    >
      <Form
        form={form}
        disabled={busy || blocked}
        onFinish={submit}
        autoComplete="off"
        scrollToFirstError={{ focus: true }}
        onValuesChange={() => {
          setInvalid([])
          intent.current = ''
          setDirty(true)
          setIssue(undefined)
        }}
      >
        <Form.Item
          name="name"
          label={D.name}
          required
          rules={[
            {
              validator: (_, v = '') =>
                validDirectoryName(v.trim())
                  ? Promise.resolve()
                  : Promise.reject(new Error(D.badName)),
            },
          ]}
        >
          <Input autoFocus placeholder={D.example} spellCheck={false} />
        </Form.Item>
        <Form.Item
          name="path"
          label={D.path}
          extra={invalid.includes('path') ? undefined : D.pathHint}
          required
          rules={[
            {
              validator: (_, v = '') =>
                validDirectoryPath(v) ? Promise.resolve() : Promise.reject(new Error(D.badPath)),
            },
          ]}
        >
          <Input placeholder="/var/log/orders" spellCheck={false} />
        </Form.Item>
      </Form>
    </FormModal>
  )
}
