import { useLayoutEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { useQueryClient, type QueryKey } from '@tanstack/react-query'

import type { ConfigLabelCreateRequest, MasterDataWriteRequest, MasterDataItem } from '@/api/schema'
import { useMe, useNavigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import T from './catalogMessages.json'
import { type FormInstance, internalError, toast } from '@/kit'

type Field = keyof typeof T.fields
const text = (v: unknown) => (typeof v === 'string' ? v : '')
const clean = (v: unknown) => text(v).replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')

export function labelBody(v: ConfigLabelCreateRequest) {
  return {
    name: clean(v.name),
    description: clean(v.description),
  }
}

export function masterBody(
  v: MasterDataWriteRequest,
  original?: MasterDataItem,
): MasterDataWriteRequest {
  // PUT 没有局部更新语义。未挂载的控件沿用原值，已清空的控件显式写入空串。
  function optional(key: 'parentId' | 'code' | 'description') {
    return original && !Object.hasOwn(v, key) ? original[key] : clean(v[key])
  }
  return {
    sourceType: original?.sourceType ?? v.sourceType,
    sourceName: clean(v.sourceName),
    parentId: optional('parentId'),
    code: optional('code'),
    description: optional('description'),
  }
}

export function useCatalogEditor<V>(
  env: string,
  permission: 'config.item:write' | 'config.masterdata:write',
) {
  const nav = useNavigation(env)
  const me = useMe()
  const user = me.data?.user
  const allowed =
    !!user?.id &&
    !me.error &&
    !nav.error &&
    nav.data?.environmentId === env &&
    nav.data.permissions?.includes(permission) === true
  const scope = allowed ? JSON.stringify([env, user.id, user.subjectType]) : ''
  const [open, setOpen] = useState<{ scope: string; value: V }>()
  // 仅重置本表单，避免影响配置中心其他入口。切回原环境也不恢复旧稿。
  if (open && open.scope !== scope) setOpen(undefined)
  return {
    allowed,
    current: open?.scope === scope ? open.value : undefined,
    show: (value: V) => {
      if (allowed) setOpen({ scope, value })
    },
    close: () => setOpen(undefined),
  }
}

interface Feedback {
  notice?: ReactNode
  locked?: boolean
  fields?: { name: Field; errors: string[] }[]
}

function feedback(error: unknown, editable: Field[]): Feedback {
  const internal = internalError(error)
  if (internal) return { notice: internal.content ?? internal.text }
  if (!isApiError(error)) return { notice: T.unknown }
  if (error.status === 401 || error.status === 403) return { notice: T.denied, locked: true }
  if (error.status === 404) return { notice: T.missing, locked: true }
  if (error.status === 409) return { notice: T.conflict }
  if (error.status !== 422) return { notice: error.status === 400 ? T.invalid : T.unknown }

  const issues = error.fieldErrors
  if (!issues.length) return { notice: T.invalid }
  // 按当前表单的实际控件顺序定位，只接受契约中固定的安全提示。
  const fields = editable.flatMap((name) => {
    const issue = issues.find((f) => f.field === name)
    if (!issue) return []
    const required =
      name === 'name' || name === 'sourceName' || name === 'sourceType'
        ? T.required[name]
        : undefined
    const safe = issue.message === required || issue.message === T.characters[name]
    return [{ name, errors: [safe ? issue.message : T.fields[name]] }]
  })
  const hidden = issues.some((f) => !editable.some((name) => f.field === name))
  return { fields, notice: hidden ? T.hidden : undefined }
}

interface SaveOptions<V> {
  form: FormInstance<V>
  editable: Field[]
  save: (v: V) => Promise<{ id: string }>
  expectedId?: string
  queryKey: QueryKey
  success: string
  onClose: () => void
}

export function useCatalogSave<V extends object>({
  form,
  editable,
  save,
  expectedId,
  queryKey,
  success,
  onClose,
}: SaveOptions<V>) {
  const client = useQueryClient()
  const [busy, setBusy] = useState(false)
  const [dirty, setDirty] = useState(false)
  const [problem, setProblem] = useState<Feedback>()
  const active = useRef(false)
  const lock = useRef(false)
  const alert = useRef<HTMLDivElement>(null)
  const focusRequested = useRef(false)
  const locked = problem?.locked
  const notice = problem?.notice

  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])

  useLayoutEffect(() => {
    if (!problem || busy || !focusRequested.current) return
    const frame = requestAnimationFrame(() => {
      focusRequested.current = false
      const first = problem.fields?.[0]
      if (first) form.scrollToField(first.name, { focus: true, block: 'center' })
      else alert.current?.focus()
    })
    return () => cancelAnimationFrame(frame)
  }, [problem, busy, form])

  // 没有本地规则的可选控件不会在 submit 时重验，须显式移除上一次服务端反馈。
  function clear(changed?: Partial<V>) {
    focusRequested.current = false
    const reset = (name: string | number) =>
      !changed ||
      Object.hasOwn(changed, name) ||
      (name === 'parentId' && Object.hasOwn(changed, 'sourceType'))
    const fields = form.getFieldsError().filter((f) => f.errors.length && reset(f.name[0]))
    if (fields.length)
      form.setFields(
        fields.map(({ name }) => ({ name, errors: [] as string[] })) as Parameters<
          typeof form.setFields
        >[0],
      )
    const remaining = problem?.fields?.filter((f) => !reset(f.name))
    setProblem(remaining?.length ? { fields: remaining } : undefined)
  }

  async function submit(values: V) {
    if (!active.current || lock.current || locked) return
    lock.current = true
    setBusy(true)
    clear()
    try {
      const result = await save(values)
      if (!active.current) return
      if (!clean(result?.id) || (expectedId && result.id !== expectedId)) {
        focusRequested.current = true
        setProblem({ notice: T.unknown, locked: true })
        return
      }
      await client.invalidateQueries({ queryKey })
      if (active.current) {
        void toast.success(success)
        onClose()
      }
    } catch (error) {
      if (!active.current) return
      const issue = feedback(error, editable)
      if (issue.fields?.length) form.setFields(issue.fields as Parameters<typeof form.setFields>[0])
      focusRequested.current = true
      setProblem(issue)
    } finally {
      lock.current = false
      if (active.current) setBusy(false)
    }
  }

  return {
    modal: {
      dirty,
      submitting: busy,
      readOnly: locked,
      cancelText: locked ? T.back : undefined,
      onClose: () => {
        if (active.current && !lock.current) onClose()
      },
      onSubmit: () => form.submit(),
      error: notice && (
        <div ref={alert} tabIndex={-1}>
          {notice}
        </div>
      ),
    },
    formProps: {
      form,
      disabled: busy || locked,
      onFinish: submit,
      scrollToFirstError: { focus: true },
      validateTrigger: 'onBlur',
      onValuesChange: (changed: Partial<V>) => {
        setDirty(true)
        clear(changed)
      },
    },
    enter: (event: KeyboardEvent<HTMLInputElement>) => {
      if (event.nativeEvent.isComposing) return
      event.preventDefault()
      form.submit()
    },
    hasError: (name: Field) => problem?.fields?.some((field) => field.name === name),
  }
}
