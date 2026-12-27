import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { authKeys, type Navigation } from '@/lib/auth'
import { monitorApi, monitorKeys, type CheckDefinition } from '../api'
import { checkRequest, configFields, type CheckFormValues } from './definition'
import { checkIssues } from './feedback'
import L from './messages.json'
import { Button, Drawer, Form, FormDrawer, Notice, toast, useCloseGuard } from '@/kit'

const C = msg.monitor.checks
type Props = { env: string; item?: CheckDefinition; onClose: () => void }
type Issue = Partial<Pick<ReturnType<typeof checkIssues>, 'focus' | 'summary' | 'failure'>>

export function mayEditChecks(env: string, nav?: Navigation) {
  return (
    (nav?.environmentId === undefined || nav.environmentId === env) &&
    !!nav?.permissions?.includes('observe.metric:read') &&
    nav.permissions.includes('observe.check:write')
  )
}

export function useCheckEditor({ env, item, onClose }: Props) {
  const [form] = Form.useForm<CheckFormValues>()
  const client = useQueryClient()
  const [dirty, setDirty] = useState(false)
  const [pending, setPending] = useState(false)
  const [issue, setIssue] = useState<Issue>()
  const notice = useRef<HTMLDivElement>(null)
  const executorChoice = useRef(item?.executor === 'node' ? 'node' : 'platform')
  const active = useRef(false)
  const locked = useRef(false)
  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])
  useEffect(() => {
    if (!issue || pending) return
    if (issue.focus) form.scrollToField(issue.focus, { focus: true, block: 'nearest' })
    else notice.current?.focus()
  }, [form, pending, issue])

  function current() {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    return active.current && !nav?.error && mayEditChecks(env, nav?.data)
  }

  async function submit(values: CheckFormValues) {
    if (!current() || locked.current) return
    if (item && (!item.id?.trim() || (item.projectId && item.projectId !== env))) {
      setIssue({ failure: L.missing })
      return
    }
    const request = checkRequest(values, item)
    if (!request.body) {
      setIssue({ summary: request.error })
      return
    }
    setIssue(undefined)
    locked.current = true
    setPending(true)
    try {
      const result = item
        ? await monitorApi.updateCheck(env, item.id, request.body)
        : await monitorApi.createCheck(env, request.body)
      if (!current()) return
      if (
        typeof result?.id !== 'string' ||
        !result.id.trim() ||
        (item && result.id !== item.id) ||
        (result.projectId !== undefined && result.projectId !== env)
      ) {
        setIssue({ failure: L.failed })
        return
      }
      void client.invalidateQueries({ queryKey: monitorKeys.checks(env) })
      void toast.success(item ? C.saved : C.created)
      onClose()
    } catch (err) {
      if (!current()) return
      const next = checkIssues(values.checkType, err, request.body.executor === 'node')
      form.setFields(Array.from(next.fields, ([name, errors]) => ({ name, errors })))
      setIssue(next)
    } finally {
      locked.current = false
      if (active.current) setPending(false)
    }
  }

  function changed(change: Partial<CheckFormValues>) {
    setDirty(true)
    setIssue(undefined)
    const names = new Set(Object.keys(change) as (keyof CheckFormValues)[])
    if (change.executor) executorChoice.current = change.executor
    if (change.checkType) {
      Object.values(configFields)
        .flat()
        .forEach((name) => names.add(name))
      names.add('executor')
      const nodeOnly = change.checkType === 'script' || change.checkType === 'process'
      form.setFieldValue('executor', nodeOnly ? 'node' : executorChoice.current)
    }
    form.setFields(Array.from(names, (name) => ({ name, errors: [] })))
  }
  function save() {
    if (!locked.current) form.submit()
  }
  const formProps = {
    form,
    disabled: pending,
    onFinish: submit,
    onValuesChange: changed,
    scrollToFirstError: { focus: true, block: 'nearest' as const },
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
      save()
    },
  }
  const panel = {
    title: item ? C.edit(item.name) : C.create,
    submitText: item ? msg.monitor.common.save : msg.monitor.common.create,
    pending,
    dirty,
    onClose: () => {
      if (!locked.current) onClose()
    },
    save,
    summary: issue?.summary && (
      <div ref={notice} tabIndex={-1}>
        <Notice type="error">{issue.summary}</Notice>
      </div>
    ),
    failure: issue?.failure && (
      <div ref={notice} tabIndex={-1}>
        <Notice type="error">{issue.failure}</Notice>
      </div>
    ),
  }
  return { formProps, panel }
}

// Choose the container once when opening to avoid remounting fields on resize.
export function CheckEditorPanel({
  children,
  title,
  submitText,
  pending,
  dirty,
  onClose,
  save,
  summary,
  failure,
}: ReturnType<typeof useCheckEditor>['panel'] & { children: ReactNode }) {
  const [compact] = useState(() => window.innerWidth < 736)
  const close = useCloseGuard(dirty && !pending, onClose)
  const content = (
    <div className="flex flex-col gap-4">
      {summary}
      {children}
      {failure}
    </div>
  )
  if (!compact)
    return (
      <FormDrawer
        open
        title={title}
        size={720}
        submitting={pending}
        dirty={dirty}
        submitText={submitText}
        onClose={onClose}
        onSubmit={save}
      >
        {content}
      </FormDrawer>
    )
  return (
    <Drawer
      open
      title={title}
      size="full"
      locked={pending}
      onClose={() => void close()}
      footer={
        <div className="flex flex-wrap items-center justify-end gap-2">
          <Button variant="outline" disabled={pending} onClick={() => void close()}>
            {msg.common.cancel}
          </Button>
          <Button loading={pending} onClick={save}>
            {submitText}
          </Button>
        </div>
      }
    >
      {content}
    </Drawer>
  )
}
