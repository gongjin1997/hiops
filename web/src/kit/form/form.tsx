import RcForm, {
  Field as RcField,
  FieldContext,
  ListContext,
  useForm as useRcForm,
  useWatch,
} from '@rc-component/form'
import type {
  FormInstance as RcFormInstance,
  FormProps as RcFormProps,
  Meta,
  NamePath,
  Rule,
} from '@rc-component/form'
import { CircleHelp } from 'lucide-react'
import * as React from 'react'
import { Tooltip } from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'
import { DisabledContext, useDisabled } from '../controls/disabled'
import { GROUP_CONTROL } from '../controls/toggles'
import { textOf } from '../select/select'

type Path = string | number | (string | number)[]
type ScrollOptions = { focus?: boolean; block?: ScrollLogicalPosition }

/** 表单实例：取值、校验、回填错误，另加按字段名滚动和聚焦。 */
export interface FormInstance<V = unknown> extends RcFormInstance<V> {
  scrollToField: (name: Path, options?: ScrollOptions | boolean) => void
  focusField: (name: Path) => void
  /** 字段已经显示在页面上时返回它的元素，否则 undefined */
  getFieldInstance: (name: Path) => HTMLElement | undefined
}

const keyOf = (name: Path) => (Array.isArray(name) ? name : [name]).join('.')

/** 每张表单一个编号：字段的 id 由它和字段名拼成，同一页有几张表单也不重复。 */
const scopes = new WeakMap<object, { root: HTMLElement | null }>()

const FOCUSABLE =
  'input:not([type="hidden"]):not(:disabled), textarea:not(:disabled), [contenteditable="true"], [role="switch"]:not(:disabled), [role="checkbox"]:not(:disabled), [role="radio"]:not(:disabled), button:not(:disabled)'

export function focusInside(item: HTMLElement | null | undefined): boolean {
  const el = item?.querySelector<HTMLElement>(FOCUSABLE)
  if (!el) return false
  el.focus({ preventScroll: true })
  return document.activeElement === el
}

function enhance<V>(rc: RcFormInstance<V>): FormInstance<V> {
  const known = rc as FormInstance<V>
  if (typeof known.scrollToField === 'function') return known
  const scope: { root: HTMLElement | null } = { root: null }
  const find = (name: Path) => {
    const key = keyOf(name)
    const items = scope.root?.querySelectorAll<HTMLElement>('[data-form-field]') ?? []
    for (const el of Array.from(items)) if (el.dataset.formField === key) return el
    return undefined
  }
  const wrapped = {
    ...rc,
    getFieldInstance: find,
    focusField: (name: Path) => void focusInside(find(name)),
    scrollToField: (name: Path, options?: ScrollOptions | boolean) => {
      const item = find(name)
      if (!item) return
      const o = typeof options === 'object' ? options : {}
      item.scrollIntoView?.({ block: o.block ?? 'center' })
      if (o.focus) focusInside(item)
    },
  } as FormInstance<V>
  scopes.set(wrapped, scope)
  return wrapped
}

export function useForm<V = unknown>(form?: FormInstance<V>): [FormInstance<V>] {
  const [rc] = useRcForm<V>()
  const own = React.useMemo(() => enhance(rc as unknown as RcFormInstance<V>), [rc])
  return [form ?? own]
}

interface FormStyle {
  /** 必填标记：星号（默认）、不显示 */
  requiredMark: boolean
}
const FormStyleContext = React.createContext<FormStyle>({ requiredMark: true })
const FormIdContext = React.createContext('')
/** noStyle 的字段把错误交给外层的表单项显示 */
const NestedErrors = React.createContext<((key: string, errors: string[]) => void) | null>(null)

export interface FormProps<V = unknown> extends Omit<RcFormProps<V>, 'form' | 'children'> {
  form?: FormInstance<V>
  children?: React.ReactNode
  disabled?: boolean
  requiredMark?: boolean
  /** 校验没通过时滚到第一个出错的字段并聚焦 */
  scrollToFirstError?: boolean | ScrollOptions
  id?: string
}

/** 规则没写提示时的默认文字 */
const messages = {
  default: '${label}填写有误',
  required: '请填写${label}',
  whitespace: '${label}不能只有空格',
  enum: '${label}不在可选范围内',
  types: { email: '请填写正确的邮箱', url: '请填写正确的地址', number: '${label}要填数字', integer: '${label}要填整数' },
  string: {
    len: '${label}要正好 ${len} 个字符',
    min: '${label}至少 ${min} 个字符',
    max: '${label}最多 ${max} 个字符',
    range: '${label}要在 ${min} 到 ${max} 个字符之间',
  },
  number: {
    len: '${label}要等于 ${len}',
    min: '${label}不能小于 ${min}',
    max: '${label}不能大于 ${max}',
    range: '${label}要在 ${min} 到 ${max} 之间',
  },
  array: { min: '${label}至少选 ${min} 个', max: '${label}最多选 ${max} 个' },
  pattern: { mismatch: '${label}格式不正确' },
}

/** 竖排表单：标签在上、控件在下、错误写在控件下面。 */
function FormRoot<V = unknown>({
  form: given,
  children,
  disabled: own,
  requiredMark = true,
  scrollToFirstError,
  onFinishFailed,
  className,
  component,
  ...rest
}: FormProps<V>) {
  const [form] = useForm<V>(given)
  const auto = React.useId()
  const disabled = useDisabled(own)
  const attach = (el: HTMLElement | null) => {
    const scope = scopes.get(form)
    if (scope && (el || !scope.root?.isConnected)) scope.root = el
  }
  const body = (
    <FormIdContext.Provider value={rest.id ?? auto}>
      <FormStyleContext.Provider value={{ requiredMark }}>
        <DisabledContext.Provider value={disabled}>{children}</DisabledContext.Provider>
      </FormStyleContext.Provider>
    </FormIdContext.Provider>
  )
  return (
    <RcForm<V>
      {...rest}
      form={form as RcFormInstance<V>}
      component={component}
      className={className}
      validateMessages={{ ...messages, ...rest.validateMessages }}
      onFinishFailed={(info) => {
        onFinishFailed?.(info)
        const first = info.errorFields[0]?.name
        if (!scrollToFirstError || !first) return
        const o = typeof scrollToFirstError === 'object' ? scrollToFirstError : { focus: true }
        form.scrollToField(first as Path, { block: 'center', ...o })
      }}
    >
      <div ref={attach} className="contents">
        {body}
      </div>
    </RcForm>
  )
}

export interface FormItemProps<V = unknown> {
  name?: NamePath<V> | Path
  label?: React.ReactNode
  /** 标签右侧的问号提示 */
  tooltip?: React.ReactNode
  /** 控件下方一直显示的说明 */
  extra?: React.ReactNode
  /** 顶替错误文字的说明；配合 validateStatus 由页面自己控制 */
  help?: React.ReactNode
  validateStatus?: 'error' | 'warning' | ''
  required?: boolean
  rules?: Rule[]
  /** 不要标签和间距，只把控件接到表单上；错误显示在外层表单项下 */
  noStyle?: boolean
  hidden?: boolean
  valuePropName?: string
  trigger?: string
  validateTrigger?: string | string[] | false
  dependencies?: (string | number | (string | number)[])[]
  shouldUpdate?: boolean | ((prev: V, next: V) => boolean)
  initialValue?: unknown
  normalize?: (value: never, prev: never, all: never) => unknown
  getValueFromEvent?: (...args: never[]) => unknown
  getValueProps?: (value: never) => Record<string, unknown>
  validateFirst?: boolean
  preserve?: boolean
  /** 标签指向的控件 id；字段没有 name、控件自带 id 时用 */
  htmlFor?: string
  className?: string
  children?: React.ReactNode | ((form: FormInstance<V>) => React.ReactNode)
  [data: `data-${string}`]: string | undefined
}

const isRequired = (rules: Rule[] | undefined, form: RcFormInstance): boolean =>
  !!rules?.some((r) => {
    const rule = typeof r === 'function' ? r(form) : r
    return typeof rule === 'object' && rule.required === true && !('warningOnly' in rule && rule.warningOnly)
  })

const isGroupControl = (node: React.ReactNode) =>
  React.isValidElement(node) &&
  (typeof node.type === 'function' || typeof node.type === 'object') &&
  !!(node.type as unknown as Record<symbol, unknown>)[GROUP_CONTROL]

/** 表单项：把控件接到表单上，管标签、必填标记、说明和错误。 */
function FormItem<V = unknown>(props: FormItemProps<V>) {
  const {
    name,
    children,
    noStyle,
    rules,
    dependencies,
    shouldUpdate,
    valuePropName = 'value',
    trigger = 'onChange',
    validateTrigger,
    initialValue,
    normalize,
    getValueFromEvent,
    getValueProps,
    validateFirst,
    preserve,
    ...shell
  } = props
  const context = React.useContext(FieldContext) as unknown as {
    validateTrigger?: string | string[] | false
  } & RcFormInstance
  const list = React.useContext(ListContext)
  const formId = React.useContext(FormIdContext)
  const parentErrors = React.useContext(NestedErrors)
  const hasName = name !== undefined && name !== null
  const path = hasName ? ((Array.isArray(name) ? name : [name]) as (string | number)[]) : []
  const id = `${formId}${path.join('_')}`

  // 没有 name、也不靠别的字段刷新的，只是一层版式
  if (!hasName && !shouldUpdate && !dependencies) {
    const node = typeof children === 'function' ? null : children
    if (noStyle) return <>{node}</>
    return (
      <ItemShell {...shell} errors={[]} controlId={shell.htmlFor} group={isGroupControl(node)}>
        {(link) => attachStatic(node, link)}
      </ItemShell>
    )
  }

  return (
    <RcField
      name={name as never}
      rules={rules}
      dependencies={dependencies as never}
      shouldUpdate={shouldUpdate as never}
      valuePropName={valuePropName}
      trigger={trigger}
      validateTrigger={validateTrigger ?? context.validateTrigger}
      initialValue={initialValue}
      normalize={normalize as never}
      getValueFromEvent={getValueFromEvent as never}
      getValueProps={getValueProps as never}
      validateFirst={validateFirst}
      preserve={preserve}
      messageVariables={{ label: textOf(shell.label) || String(path[path.length - 1] ?? '') }}
    >
      {(control: Record<string, unknown>, meta: Meta, form: RcFormInstance) => {
        const errors = hasName ? meta.errors : []
        const required = shell.required ?? isRequired(rules, form)
        const render = (link: ControlLink): React.ReactNode => {
          if (typeof children === 'function')
            return (children as (f: FormInstance<V>) => React.ReactNode)(form as unknown as FormInstance<V>)
          if (!hasName) return children
          if (!React.isValidElement<Record<string, unknown>>(children)) return children
          const own = children.props
          const next: Record<string, unknown> = { ...control }
          // 控件自己的事件也要照常触发
          for (const event of new Set([trigger, ...triggers(validateTrigger ?? context.validateTrigger)])) {
            const wired = control[event] as ((...a: unknown[]) => void) | undefined
            const mine = own[event] as ((...a: unknown[]) => void) | undefined
            if (wired && mine) {
              next[event] = (...a: unknown[]) => {
                wired(...a)
                mine(...a)
              }
            }
          }
          if (own.id === undefined) next.id = link.id
          if (errors.length || shell.validateStatus === 'error') next['aria-invalid'] = true
          if (link.describedBy) next['aria-describedby'] = own['aria-describedby'] ?? link.describedBy
          if (required) next['aria-required'] = own['aria-required'] ?? true
          if (link.labelledBy && own['aria-label'] === undefined) next['aria-labelledby'] = link.labelledBy
          return React.cloneElement(children, next)
        }
        if (noStyle)
          return (
            <NestedField report={parentErrors} errors={errors} name={keyOf([...path, list ? 1 : 0])}>
              {render({ id })}
            </NestedField>
          )
        return (
          <ItemShell
            {...shell}
            required={required}
            errors={errors}
            fieldName={hasName ? keyOf(path) : undefined}
            controlId={shell.htmlFor ?? (hasName ? id : undefined)}
            group={typeof children !== 'function' && isGroupControl(children)}
          >
            {render}
          </ItemShell>
        )
      }}
    </RcField>
  )
}

const triggers = (t: string | string[] | false | undefined): string[] =>
  t === false ? [] : t === undefined ? ['onChange'] : Array.isArray(t) ? t : [t]

function NestedField({
  report,
  errors,
  name,
  children,
}: {
  report: ((key: string, errors: string[]) => void) | null
  errors: string[]
  name: string
  children: React.ReactNode
}) {
  const auto = React.useId()
  const text = errors.join('\n')
  React.useEffect(() => {
    report?.(auto + name, text ? text.split('\n') : [])
    return () => report?.(auto + name, [])
  }, [report, auto, name, text])
  return <>{children}</>
}

interface ControlLink {
  id?: string
  describedBy?: string
  labelledBy?: string
}

/** 没接表单的单个控件：只补上错误和说明的关联。 */
function attachStatic(node: React.ReactNode, link: ControlLink): React.ReactNode {
  if (!link.labelledBy || !React.isValidElement<Record<string, unknown>>(node)) return node
  if (node.props['aria-label'] !== undefined) return node
  return React.cloneElement(node, { 'aria-labelledby': link.labelledBy })
}

export function ItemShell({
  label,
  tooltip,
  extra,
  help,
  validateStatus,
  required,
  hidden,
  className,
  errors,
  controlId,
  fieldName,
  group,
  children,
  htmlFor: _htmlFor,
  ...data
}: {
  label?: React.ReactNode
  tooltip?: React.ReactNode
  extra?: React.ReactNode
  help?: React.ReactNode
  validateStatus?: 'error' | 'warning' | ''
  required?: boolean
  hidden?: boolean
  className?: string
  errors: React.ReactNode[]
  controlId?: string
  fieldName?: string
  /** 控件是一组（单选、复选、分段）：标签用 aria-labelledby 关联 */
  group?: boolean
  htmlFor?: string
  children: (link: ControlLink) => React.ReactNode
  [data: `data-${string}`]: string | undefined
}) {
  const auto = React.useId()
  const { requiredMark } = React.useContext(FormStyleContext)
  const [nested, setNested] = React.useState<Record<string, string[]>>({})
  const report = React.useCallback((key: string, list: string[]) => {
    setNested((prev) => {
      const before = prev[key] ?? []
      if (before.join('\n') === list.join('\n')) return prev
      const next = { ...prev }
      if (list.length) next[key] = list
      else delete next[key]
      return next
    })
  }, [])
  const all = [...errors, ...Object.values(nested).flat()]
  const hasHelp = help !== undefined && help !== null && help !== ''
  const failed = all.length > 0 || validateStatus === 'error'
  const messageId = `${auto}-msg`
  const extraId = `${auto}-extra`
  const labelId = `${auto}-label`
  const message = hasHelp ? help : all.length ? all.map((e, i) => <div key={i}>{e}</div>) : null
  const describedBy = [message ? messageId : '', extra ? extraId : ''].filter(Boolean).join(' ') || undefined
  return (
    <div
      {...data}
      data-form-item=""
      data-form-field={fieldName}
      data-invalid={failed ? '' : undefined}
      hidden={hidden}
      className={cn('mb-5 min-w-0', hidden && 'hidden', className)}
    >
      {label !== undefined && label !== null && label !== '' && (
        <div className="mb-1.5 flex min-h-5 items-center gap-1 text-13 font-medium">
          {group ? (
            <span id={labelId}>{label}</span>
          ) : (
            <label id={labelId} htmlFor={controlId}>
              {label}
            </label>
          )}
          {required && requiredMark && (
            <span aria-hidden className="text-destructive">
              *
            </span>
          )}
          {tooltip && (
            <Tooltip content={tooltip}>
              <button type="button" className="inline-flex rounded text-muted-foreground" aria-label={typeof tooltip === 'string' ? tooltip : undefined}>
                <CircleHelp className="size-3.5" aria-hidden />
              </button>
            </Tooltip>
          )}
        </div>
      )}
      <NestedErrors.Provider value={report}>
        {children({ id: controlId, describedBy, labelledBy: group && label ? labelId : undefined })}
      </NestedErrors.Provider>
      {message && (
        <div
          id={messageId}
          role={failed ? 'alert' : undefined}
          className={cn(
            'mt-1.5 text-13',
            failed ? 'text-destructive' : validateStatus === 'warning' ? 'text-warning' : 'text-muted-foreground',
          )}
        >
          {message}
        </div>
      )}
      {extra && (
        <div id={extraId} className="mt-1.5 text-13 text-muted-foreground">
          {extra}
        </div>
      )}
    </div>
  )
}

/** Form.List 整组的错误。 */
function ErrorList({ errors }: { errors?: React.ReactNode[] }) {
  if (!errors?.length) return null
  return (
    <div role="alert" className="text-13 text-destructive">
      {errors.map((e, i) => (
        <div key={i}>{e}</div>
      ))}
    </div>
  )
}

/** 两栏或三栏的字段：窄了自动变一栏。 */
export function FieldGrid({ children, columns = 2, className }: { children: React.ReactNode; columns?: 2 | 3; className?: string }) {
  return (
    <div className={cn('grid gap-x-4', columns === 2 ? 'sm:grid-cols-2' : 'sm:grid-cols-2 lg:grid-cols-3', className)}>
      {children}
    </div>
  )
}

type FormType = typeof FormRoot & {
  Item: typeof FormItem
  List: typeof RcForm.List
  ErrorList: typeof ErrorList
  useForm: typeof useForm
  useWatch: typeof useWatch
  /** 表单里面的部分取外层表单的实例 */
  useFormInstance: <V = unknown>() => FormInstance<V>
}
export const Form = Object.assign(FormRoot, {
  Item: FormItem,
  List: RcForm.List,
  ErrorList,
  useForm,
  useWatch,
  useFormInstance: () => enhance(React.useContext(FieldContext) as unknown as RcFormInstance),
}) as FormType
export type { Rule }
