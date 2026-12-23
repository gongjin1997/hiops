import { useEffect, useRef, useState, type ReactNode } from 'react'

import { Plus, Trash2 } from 'lucide-react'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import type { TemplateParam } from '../api'
import { booleanValue, paramKind, previewParameters, withDefault } from '../parameters'
import P from '../parameterMessages.json'
import s from './parameters.module.css'
import {
  Button,
  Checkbox,
  EmptyState,
  Field,
  FormModal,
  Hint,
  Input,
  Notice,
  PasswordInput,
  Select,
  Switch,
  Textarea,
  useConfirm,
} from '@/kit'

const E = msg.apps.editor.params
const C = msg.common
const kinds = ['string', 'host', 'bool']

type ValueProps = {
  env: string
  param: TemplateParam
  label: string
  value?: string
  readOnly?: boolean
  onChange: (value?: string) => void
  error?: boolean
}

export function ParameterValue({
  env,
  param,
  label,
  value,
  readOnly,
  onChange,
  error,
}: ValueProps) {
  const kind = paramKind(param)
  if (kind === 'bool') {
    const v = booleanValue(value)
    if (v == null)
      return (
        <div className="flex flex-wrap items-center gap-1">
          {v === null ? (
            <span role="alert" className="text-destructive">
              {P.boolInvalid}
            </span>
          ) : (
            <Hint>{P.unset}</Hint>
          )}
          {!readOnly && (
            <>
              {(['false', 'true'] as const).map((option) => {
                const title = option === 'true' ? C.yes : C.no
                return (
                  <Button
                    variant="outline"
                    size="sm"
                    key={option}
                    aria-label={label + C.titleSep + title}
                    onClick={() => onChange(option)}
                  >
                    {title}
                  </Button>
                )
              })}
              {v === null && (
                <Button variant="link" onClick={() => onChange()}>
                  {C.clear}
                </Button>
              )}
            </>
          )}
        </div>
      )
    return (
      <Switch
        aria-label={label}
        checked={v === 'true'}
        disabled={readOnly}
        onChange={(checked) => onChange(checked ? 'true' : 'false')}
        labels={{ on: C.yes, off: C.no }}
      />
    )
  }
  if (kind === 'host')
    return (
      <HostPicker
        env={env}
        valueKey="hostName"
        disabled={readOnly}
        aria-invalid={error || undefined}
        value={
          value
            ? value
                .split(',')
                .map((v) => v.trim())
                .filter(Boolean)
            : []
        }
        onChange={(hosts) => onChange(hosts.join(','))}
      />
    )
  const Control = param.sensitive || kind === 'secret' ? PasswordInput : Input
  return (
    <Control
      aria-label={label}
      disabled={readOnly}
      aria-invalid={error || undefined}
      value={value ?? ''}
      onChange={(e) => onChange(e.target.value)}
    />
  )
}

/** 取值状态提示：模板默认、手动覆盖、清空后沿用默认、未设置。未设置的布尔参数由控件自己提示。 */
export function ValueHint({
  param,
  override,
  missing,
}: {
  param: TemplateParam
  override?: string
  missing: boolean
}) {
  if (missing && paramKind(param) === 'bool') return null
  return (
    <Hint>
      {override === '' && param.defaultValue
        ? P.clearOverride
        : missing
          ? P.unset
          : override === undefined
            ? P.default
            : P.override}
    </Hint>
  )
}

type RowProps = {
  env: string
  param: TemplateParam
  value?: string
  error?: string
  /** 名称后面的提示：参数来源、取值状态 */
  hints?: ReactNode
  /** 取值控件，缺省按参数类型用 ParameterValue */
  control?: ReactNode
  /** 有手动值时的恢复操作 */
  reset?: { label: string; onClick: () => void }
  onChange: (value?: string) => void
  /** 焦点进出这一行 */
  onFocusChange?: (inside: boolean) => void
}

/** 堆栈参数的一行：显示名和键、提示、取值控件、恢复操作，下面是参数说明。新建堆栈和运行组启动共用。 */
export function StackParameterRow({
  env,
  param,
  value,
  error,
  hints,
  control,
  reset,
  onChange,
  onFocusChange,
}: RowProps) {
  const label = param.label || param.key
  return (
    <div
      className="border-b py-3 [overflow-wrap:anywhere]"
      role="group"
      aria-label={param.key}
      onFocus={onFocusChange && (() => onFocusChange(true))}
      onBlur={
        onFocusChange &&
        ((event) => {
          if (!event.currentTarget.contains(event.relatedTarget)) onFocusChange(false)
        })
      }
    >
      <Field
        label={
          <span className={s.paramLabel}>
            {label}
            {param.label && param.label !== param.key && <Hint>{param.key}</Hint>}
            {hints}
          </span>
        }
        required={param.required}
        error={error}
      >
        <div className="flex items-center gap-2">
          {control ?? (
            <ParameterValue
              env={env}
              param={param}
              label={label}
              value={value}
              error={!!error}
              onChange={onChange}
            />
          )}
          {reset && (
            <Button variant="link" className="flex-none whitespace-nowrap" onClick={reset.onClick}>
              {reset.label}
            </Button>
          )}
        </div>
        {param.description && <Hint>{param.description}</Hint>}
      </Field>
    </div>
  )
}

type ParamsProps = {
  params: TemplateParam[]
  onChange: (next: TemplateParam[]) => void
}

function BulkParameters({ params, onChange, close }: ParamsProps & { close: () => void }) {
  const [text, setText] = useState('')
  const [accepted, setAccepted] = useState(false)
  const [tried, setTried] = useState(false)
  const { lines, next } = previewParameters(text, params)
  const conflict = lines.some((l) => l.replace && !l.issue)
  const apply = () => {
    setTried(true)
    if (!lines.length || lines.some((l) => l.issue) || (conflict && !accepted)) return
    onChange(next)
    close()
  }
  return (
    <FormModal
      open
      title={E.bulkTitle}
      submitText={E.bulkApply}
      onClose={close}
      onSubmit={apply}
      error={
        tried && !lines.length
          ? P.bulkEmpty
          : tried && conflict && !accepted
            ? P.confirm
            : undefined
      }
    >
      <div className="flex flex-col gap-2">
        <Hint>{E.bulkHint}</Hint>
        <Textarea
          rows={6}
          aria-label={E.bulkTitle}
          value={text}
          placeholder="APP_PORT=8080"
          onChange={(e) => {
            setText(e.target.value)
            setAccepted(false)
            setTried(false)
          }}
        />
        {!!lines.length && (
          <div className="max-h-[12rem] overflow-auto [overflow-wrap:anywhere]">
            {lines.map((l) => (
              <div key={l.line} className={l.issue ? 'text-destructive' : undefined}>
                {l.line} {P.line} {l.key} {C.titleSep}{' '}
                {l.issue || (l.replace ? P.overwrite : P.newText)}
              </div>
            ))}
          </div>
        )}
        {conflict && (
          <Checkbox checked={accepted} onChange={(next) => setAccepted(next)}>
            {P.confirm}
          </Checkbox>
        )}
      </div>
    </FormModal>
  )
}

export function ParameterFields({
  env,
  params,
  onChange,
  readOnly,
  error,
}: ParamsProps & {
  env: string
  readOnly: boolean
  error: unknown
}) {
  const [bulk, setBulk] = useState(false)
  const confirm = useConfirm()
  const table = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (error) table.current?.querySelector('[role="alert"]')?.scrollIntoView?.({ block: 'center' })
  }, [error])
  const replace = (idx: number, row: TemplateParam) =>
    onChange(params.map((p, i) => (i === idx ? row : p)))
  const changeType = async (p: TemplateParam, i: number, type: string) => {
    const incompatible =
      p.defaultValue &&
      (type === 'host' || (type === 'bool' && booleanValue(p.defaultValue) == null))
    if (
      incompatible &&
      !(await confirm({
        title: P.typeChange,
        content: P.clearDefault,
        okText: P.change,
        warning: true,
      }))
    )
      return
    replace(i, incompatible ? withDefault({ ...p, type }) : { ...p, type })
  }
  return (
    <div className="flex flex-col gap-4">
      {!readOnly && (
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            onClick={() => onChange([...params, { key: '', type: 'string' }])}
          >
            <Plus />
            {E.add}
          </Button>
          <Button variant="outline" onClick={() => setBulk(true)}>
            {E.bulkPaste}
          </Button>
        </div>
      )}
      {!params.length ? (
        <EmptyState title={E.empty} description={E.emptyDesc} />
      ) : (
        <div ref={table} className="overflow-auto">
          <div className={s.header} aria-hidden>
            <span>{E.cols.key}</span>
            <span>{E.cols.type}</span>
            <span>{E.cols.defaultValue}</span>
            <span>{E.cols.label}</span>
            <span>{P.description}</span>
            <span>{E.cols.required}</span>
            <span>{E.cols.sensitive}</span>
            {!readOnly && <span>{E.cols.actions}</span>}
          </div>
          {params.map((p, i) => {
            const tag = P.row + ' ' + (i + 1)
            const kind = paramKind(p)
            const prefix = `parameters[${i}].`
            const fields = isApiError(error)
              ? error.fieldErrors.filter((f) => f.field.startsWith(prefix))
              : []
            const status = (key: string) =>
              fields.some((f) => f.field === prefix + key) ? ('error' as const) : undefined
            const update = (patch: Partial<TemplateParam>) => replace(i, { ...p, ...patch })
            return (
              <div key={i} className={s.row} role="group" aria-label={tag}>
                <Input
                  aria-label={E.cols.key}
                  className="font-mono"
                  disabled={readOnly}
                  value={p.key}
                  aria-invalid={status('key') === 'error'}
                  onChange={(e) => update({ key: e.target.value })}
                />
                <Select
                  aria-label={E.cols.type}
                  disabled={readOnly}
                  value={kind}
                  aria-invalid={status('type') === 'error'}
                  options={kinds.map((value) => ({ value, label: E.types[value] }))}
                  onChange={(v) => void changeType(p, i, v)}
                />
                <div className="flex flex-wrap items-center gap-2">
                  <ParameterValue
                    env={env}
                    param={p}
                    label={E.cols.defaultValue}
                    readOnly={readOnly}
                    value={p.defaultValue}
                    onChange={(value) => replace(i, withDefault(p, value))}
                    error={!!status('defaultValue')}
                  />
                  {!readOnly && kind === 'bool' && booleanValue(p.defaultValue) != null && (
                    <Button
                      variant="link"
                      aria-label={P.clear}
                      onClick={() => replace(i, withDefault(p))}
                    >
                      {C.clear}
                    </Button>
                  )}
                </div>
                <Input
                  aria-label={E.cols.label}
                  disabled={readOnly}
                  aria-invalid={status('label') === 'error'}
                  value={p.label ?? ''}
                  onChange={(e) => update({ label: e.target.value })}
                />
                <Input
                  aria-label={P.description}
                  disabled={readOnly}
                  aria-invalid={status('description') === 'error'}
                  value={p.description ?? ''}
                  onChange={(e) => update({ description: e.target.value })}
                />
                <Checkbox
                  aria-label={E.cols.required}
                  disabled={readOnly}
                  checked={!!p.required}
                  onChange={(next) => update({ required: next })}
                />
                <Checkbox
                  aria-label={E.cols.sensitive}
                  disabled={readOnly}
                  checked={!!p.sensitive}
                  onChange={(next) => update({ sensitive: next })}
                />
                {!readOnly && (
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    className="text-destructive hover:text-destructive"
                    aria-label={C.remove + tag}
                    onClick={() => onChange(params.filter((_, idx) => i !== idx))}
                  >
                    <Trash2 />
                  </Button>
                )}
                {fields.length > 0 && (
                  <div className="col-span-full">
                    <Notice type="error">
                      {fields.map((f) => f.field + C.titleSep + f.message).join(C.listSep)}
                    </Notice>
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}
      {!readOnly && bulk && (
        <BulkParameters params={params} onChange={onChange} close={() => setBulk(false)} />
      )}
    </div>
  )
}
