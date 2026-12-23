import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ComponentProps,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { authKeys, useNavigation, type Navigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { assetKeys, type DynamicGroupInput, type ProcessInput } from './api'
import L from './definitionMessages.json'
import {
  Button,
  Drawer,
  Form,
  FormDrawer,
  internalError,
  Notice,
  toast,
  useCloseGuard,
} from '@/kit'

type Kind = 'processes' | 'groups'
const order = {
  processes: ['name', 'processName', 'port', 'workDir', 'hostNames'],
  groups: ['name', 'matchField', 'matchPattern', 'description'],
} as const
type Field = (typeof order)[Kind][number]

type DrawerProps = Pick<
  ComponentProps<typeof FormDrawer>,
  | 'open'
  | 'size'
  | 'title'
  | 'submitting'
  | 'onClose'
  | 'onSubmit'
  | 'dirty'
  | 'children'
  | 'readOnly'
> & { unmatched?: ReactNode; failure?: ReactNode }

// Choose once per opening so a resize cannot remount inputs or lose server errors.
// The standard floating drawer needs an 8px margin on each side.
export function DefinitionDrawer(props: DrawerProps) {
  const [compact] = useState(() => window.innerWidth < (props.size ?? 720) + 16)
  const { open, title, submitting, dirty, readOnly, onClose, onSubmit, children } = props
  const close = useCloseGuard(!!dirty && !submitting, onClose)
  const content = (
    <div className="flex flex-col gap-4">
      {props.unmatched}
      {children}
      {props.failure}
    </div>
  )
  if (!compact) return <FormDrawer {...props}>{content}</FormDrawer>
  return (
    <Drawer
      open={open}
      title={title}
      size="full"
      locked={submitting}
      onClose={() => void close()}
      footer={
        <div className="flex flex-wrap items-center justify-end gap-2">
          <Button variant="outline" onClick={() => void close()} disabled={submitting}>
            {readOnly ? msg.common.close : msg.common.cancel}
          </Button>
          {!readOnly && (
            <Button onClick={onSubmit} loading={submitting}>
              {msg.common.save}
            </Button>
          )}
        </div>
      }
    >
      {content}
    </Drawer>
  )
}

export function hostList(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((v): v is string => typeof v === 'string') : []
}

function writable(env: string, kind: Kind, nav?: Navigation) {
  const permission = kind === 'processes' ? 'cmdb.asset:write' : 'cmdb.model:write'
  return (
    (nav?.environmentId === undefined || nav.environmentId === env) &&
    !!nav?.permissions?.includes('cmdb.asset:read') &&
    nav.permissions.includes(permission)
  )
}

export function useDefinitionWrite(env: string, kind: Kind) {
  const nav = useNavigation(env)
  return !nav.error && writable(env, kind, nav.data)
}

const labels = {
  processName: msg.assets.processes.process,
  workDir: msg.assets.processes.dir,
  matchPattern: L.pattern,
  description: msg.assets.groups.description,
  hostNames: L.hostName,
}

function fieldText(kind: Kind, name: Field, message: unknown) {
  if (name === 'port') return L.port
  if (name === 'matchField') return L.matchField
  const label =
    name === 'name' ? (kind === 'groups' ? L.groupName : msg.assets.processes.name) : labels[name]
  if (message === label + L.zero) return label + L.zero
  if (name === 'name') return kind === 'groups' ? L.requiredGroup : L.requiredProcess
  if (name === 'hostNames') return message === L.hostRequired ? L.hostRequired : L.host
  return L.invalid
}

// Only known input names become form paths. Host indices refer to the submitted
// order, never the order of the host inventory or a rendered subset of tags.
export function definitionIssues(kind: Kind, error: unknown, hostCount: number) {
  const fields = new Map<Field, string[]>()
  let notice: ReactNode
  const failure = internalError(error)
  if (failure) notice = failure.content ?? failure.text
  else if (isApiError(error) && error.status === 422 && error.code === 'VALIDATION_FAILED') {
    const entries = error.details.fields
    for (const item of Array.isArray(entries) ? entries : []) {
      const key = item?.field
      const host =
        kind === 'processes' && typeof key === 'string' && /^hostNames\[(0|[1-9]\d*)\]$/.exec(key)
      const name = host ? 'hostNames' : order[kind].find((f) => f === key)
      if (!name || (host && Number(host[1]) >= hostCount)) {
        notice = L.other
        continue
      }
      const prefix = host ? L.hostItem.replace('{n}', String(Number(host[1]) + 1)) + ' · ' : ''
      const text = prefix + fieldText(kind, name, item.message)
      const errors = fields.get(name) ?? []
      if (!errors.includes(text)) errors.push(text)
      fields.set(name, errors)
    }
    if (!fields.size) notice = L.other
  } else if (isApiError(error) && [401, 403].includes(error.status)) notice = L.denied
  else if (isApiError(error) && error.status === 404) notice = L.missing
  else if (isApiError(error) && error.kind === 'conflict') notice = L.conflict
  else notice = L.failed
  return { fields, notice, first: order[kind].find((name) => fields.has(name)) }
}

type Issue = ReturnType<typeof definitionIssues>

export function useDefinitionForm<T extends ProcessInput | DynamicGroupInput>(
  env: string,
  kind: Kind,
  id: string | undefined,
  save: (input: T) => Promise<{ id: string }>,
  close: () => void,
) {
  const client = useQueryClient()
  const [form] = Form.useForm<T>()
  const [dirty, setDirty] = useState(false)
  const [pending, setPending] = useState(false)
  const [issue, setIssue] = useState<Issue>()
  const notice = useRef<HTMLDivElement>(null)
  const picker = useRef<HTMLDivElement>(null)
  const active = useRef(false)
  const locked = useRef(false)
  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])

  // Wait for the controls to be enabled before moving focus.
  useEffect(() => {
    if (pending || !issue) return
    if (issue.first === 'hostNames') {
      const buttons = picker.current?.querySelectorAll('button')
      const action = Array.from(buttons ?? []).find(
        (b) =>
          b.textContent === msg.assets.hostPicker.change ||
          b.textContent === msg.assets.hostPicker.choose,
      )
      action?.focus()
    } else if (issue.first) form.scrollToField(issue.first, { block: 'nearest', focus: true })
    else notice.current?.focus()
  }, [form, issue, pending])

  function current() {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    return active.current && !nav?.error && writable(env, kind, nav?.data)
  }

  function setErrors(fields: { name: Field; errors: string[] }[]) {
    // Both forms are flat. Only keys in the current form's fixed field list are used.
    form.setFields(fields as Parameters<typeof form.setFields>[0])
  }

  async function submit(input: T) {
    if (!current() || locked.current) return
    locked.current = true
    setPending(true)
    setIssue(undefined)
    try {
      const result = await save(input)
      if (!current()) return
      if (
        !result ||
        typeof result.id !== 'string' ||
        !result.id.trim() ||
        (id !== undefined && id !== result.id)
      ) {
        setIssue(definitionIssues(kind, undefined, 0))
        return
      }
      void client.invalidateQueries({ queryKey: assetKeys[kind](env) })
      void toast.success(msg.assets[kind].saved)
      close()
    } catch (error) {
      if (!current()) return
      const count = 'hostNames' in input ? input.hostNames.length : 0
      const next = definitionIssues(kind, error, count)
      setErrors(Array.from(next.fields, ([name, errors]) => ({ name, errors })))
      setIssue(next)
    } finally {
      locked.current = false
      if (active.current) setPending(false)
    }
  }

  const alert = issue?.notice && (
    <div ref={notice} tabIndex={-1}>
      <Notice type="error">{issue.notice}</Notice>
    </div>
  )
  const drawer = {
    open: true,
    submitting: pending,
    dirty,
    unmatched: issue?.notice === L.other ? alert : undefined,
    failure: issue?.notice !== L.other ? alert : undefined,
    onSubmit: () => {
      if (!locked.current) form.submit()
    },
    onClose: () => {
      if (!locked.current) close()
    },
  }
  const formProps = {
    form,
    disabled: pending,
    scrollToFirstError: { focus: true, block: 'nearest' as const },
    onValuesChange: (changed: Partial<T>) => {
      setDirty(true)
      setIssue(undefined)
      const cleared = order[kind].filter((name) => Object.hasOwn(changed, name))
      setErrors(cleared.map((name) => ({ name, errors: [] })))
    },
    onFinish: submit,
    onKeyDown: (e: KeyboardEvent<HTMLFormElement>) => {
      if (
        e.key !== 'Enter' ||
        e.nativeEvent.isComposing ||
        !(e.target instanceof HTMLInputElement) ||
        !e.currentTarget.contains(e.target) ||
        e.target.getAttribute('role') === 'combobox'
      )
        return
      e.preventDefault()
      drawer.onSubmit()
    },
  }
  return { drawer, formProps, picker, pending }
}
