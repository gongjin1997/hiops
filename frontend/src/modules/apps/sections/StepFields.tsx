import type { TemplateParam } from '@/api/schema'
import { useState, type ComponentType } from 'react'

import { AccountSelect } from '@/domain/AccountSelect/AccountSelect'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { msg } from '@/i18n'
import { useRegisteredScripts } from '@/domain/Scripts/registry'
import type { TemplateStep } from '../api'
import {
  changed,
  fieldError,
  fileSource,
  required,
  scriptSource,
  sqlSource,
  stepLabel,
  text,
} from '../stepInputs'
import { AccountField } from '../hostOperations/AccountFields'
import { FileFields } from '../hostOperations/FileFields'
import { fileAction, hostAction } from '../hostOperations/declarations'
import O from '../hostOperations/messages.json'
import B from '../scripts/messages.json'
import { Connection } from '../sources/Connection'
import { ManifestSource } from '../sources/ManifestSource'
import type { SourceProps } from '../sources/props'
import { RepositoryFile } from '../sources/RepositoryFile'
import { ScriptSource } from '../sources/ScriptSource'
import { SqlSource } from '../sources/SqlSource'
import { NewHostParameter } from './NewHostParameter'
import { PairRows, Pairs } from './Pairs'
import H from './hostParamMessages.json'
import M from '../stepMessages.json'
import {
  Button,
  Checkbox,
  Field,
  Hint,
  Input,
  Notice,
  NumberInput,
  Select,
  useConfirm,
} from '@/kit'

const C = msg.apps.components
const S = msg.apps.editor.steps.fields
/** 执行账号。脚本登记了账号时只能用那一个。 */
function StepAccount({
  env,
  value,
  scriptId,
  locked,
  invalid,
  choose,
}: {
  env: string
  value: string
  scriptId?: string
  locked?: boolean
  invalid: boolean
  choose: (id: string) => void
}) {
  const scripts = useRegisteredScripts(env, !!scriptId)
  const bound = scriptId && scripts.data?.find((s) => s.id === scriptId)?.executeUser
  return (
    <div className="flex flex-col gap-1">
      <AccountSelect
        env={env}
        clearable={false}
        disabled={locked || (!!bound && value === bound)}
        invalid={invalid}
        itemDisabled={(item) =>
          bound && item.id !== bound ? B.boundOnly.replace('{user}', bound) : undefined
        }
        value={value || undefined}
        onChange={(id) => id && choose(id)}
      />
      {bound && !locked && <Hint>{B.user.replace('{user}', bound)}</Hint>}
    </div>
  )
}

type HostCreation = { addHostParam?: (param: TemplateParam) => void }
const createHostKey = 'new-host'
const reference = (key: string) => '${' + key + '}'

function Hosts({
  env,
  readOnly,
  params,
  value,
  onChange,
  error,
  addHostParam,
}: HostCreation & {
  env: string
  readOnly?: boolean
  params: TemplateParam[]
  value: unknown
  onChange: (value: unknown) => void
  error?: string
}) {
  const choices = params.filter((p) => p.key && p.type === 'host')
  const expr = typeof value === 'string' && value.includes('${')
  const filled = Array.isArray(value) ? value.length > 0 : !!value
  const [ref, setRef] = useState(expr || (!!addHostParam && !filled))
  const [creating, setCreating] = useState(false)
  const options = choices.map((p) => ({ value: reference(p.key), label: p.label || p.key }))
  if (addHostParam) options.push({ value: createHostKey, label: H.title })
  const confirm = useConfirm()
  const toggle = async () => {
    if (filled && !(await confirm({ title: M.hostSwitch, okText: C.replace, warning: true })))
      return
    setRef(!(ref || expr))
    if (filled) onChange(undefined)
  }
  const names = Array.isArray(value) ? value.map(text) : []
  return (
    <div className="flex flex-col gap-1">
      {ref || expr ? (
        <Select
          aria-label={M.hostRef}
          disabled={readOnly}
          value={text(value) || null}
          placeholder={addHostParam ? H.choose : M.hostRef}
          aria-invalid={!!error}
          onChange={(v) => (v === createHostKey ? setCreating(true) : onChange(v))}
          options={options}
        />
      ) : (
        <HostPicker
          env={env}
          value={names}
          onChange={onChange}
          disabled={readOnly}
          valueKey="hostName"
          status={error ? 'error' : undefined}
        />
      )}
      {!readOnly && (!!choices.length || ref || expr || addHostParam) && (
        <div className="flex flex-wrap items-center gap-2">
          {(!!choices.length || ref || expr || !filled) && (
            <Button variant="outline" size="sm" onClick={() => void toggle()}>
              {ref || expr ? M.specific : M.hostRef}
            </Button>
          )}
          {addHostParam && !ref && !expr && filled && (
            <Button variant="outline" size="sm" onClick={() => setCreating(true)}>
              {H.title}
            </Button>
          )}
        </div>
      )}
      {creating && addHostParam && (
        <NewHostParameter
          params={params}
          replacing={filled}
          onCancel={() => setCreating(false)}
          onCreate={(param) => {
            addHostParam(param)
            onChange(reference(param.key))
            setRef(true)
            setCreating(false)
          }}
        />
      )}
    </div>
  )
}

function OctalMode({
  value,
  disabled,
  onChange,
}: {
  value: unknown
  disabled?: boolean
  onChange: (v?: number) => void
}) {
  const [input, setInput] = useState<string>()
  const [invalid, setInvalid] = useState(false)
  return (
    <>
      <Input
        aria-label={M.mode}
        placeholder={M.modeHint}
        disabled={disabled}
        inputMode="numeric"
        value={input ?? (typeof value === 'number' ? value.toString(8).padStart(4, '0') : '')}
        onBlur={() => {
          setInput(undefined)
          setInvalid(false)
        }}
        onChange={(event) => {
          const v = event.target.value
          const valid = /^0?[0-7]{0,3}$/.test(v)
          setInvalid(!valid)
          if (!valid) return
          setInput(v)
          onChange(v ? Number.parseInt(v, 8) : undefined)
        }}
      />
      {invalid && (
        <span role="alert" className="text-13 text-destructive">
          {M.modeInvalid}
        </span>
      )}
    </>
  )
}

// 这几类步骤的来源由几个字段一起决定，用一个组件选。
const sources: Record<string, { keys: readonly string[]; Field: ComponentType<SourceProps> }> = {
  script: { keys: [...scriptSource, 'params'], Field: ScriptSource },
  sendFile: { keys: fileSource, Field: RepositoryFile },
  sqlTool: { keys: sqlSource, Field: SqlSource },
  containerDeploy: {
    keys: ['product', 'serviceName', 'manifestRevisionId'],
    Field: ManifestSource,
  },
}

export function StepFields({
  step,
  params,
  addHostParam,
  component = false,
  ...props
}: SourceProps &
  HostCreation & {
    step: TemplateStep
    params: TemplateParam[]
    /** 在组件里编辑：组件会导出给别处用，不存口令 */
    component?: boolean
  }) {
  const { env, fields, readOnly, config, issues, update } = props
  const operation = hostAction(step.type)
  const source = sources[step.type]
  return (
    <div className="flex flex-col gap-3">
      {fileAction(step.type) && <Notice type="warning">{O.guard}</Notice>}
      {(step.type === 'delGroup' || step.type === 'delUser') && (
        <Notice type="warning">{O.danger}</Notice>
      )}
      {fields.map((field) => {
        const { key, type } = field
        if (source?.keys.includes(key)) {
          if (field !== fields.find((f) => source.keys.includes(f.key))) return null
          return <source.Field key={step.key + key} {...props} params={params} />
        }
        // 直接编写的 SQL 没有版本号，也不会跳过执行。
        if ('sqlContent' in config && (key === 'sqlVersion' || key === 'forceExecute')) return null
        const val = config[key]
        const error = fieldError(issues, key)
        const write = (v: unknown) => update(changed(config, key, v))
        const locked = readOnly || !!field.unavailableReason
        if (operation && key === 'fileParams')
          return (
            <FileFields
              key={key}
              type={step.type}
              params={params}
              fields={field.fields ?? []}
              value={val}
              issues={issues}
              update={write}
              locked={locked}
            />
          )
        if (operation && key !== 'hosts' && key !== 'execUser')
          return (
            <AccountField
              key={key}
              type={step.type}
              component={component}
              field={field}
              config={config}
              update={update}
              error={error}
              locked={locked}
            />
          )
        const label = Object.hasOwn(S, key) ? S[key as keyof typeof S] : stepLabel(key)
        return (
          <div key={key} data-field={key}>
            <Field label={label} required={required(field, config)} error={error}>
              {key === 'execUser' ? (
                <StepAccount
                  env={env}
                  locked={locked}
                  scriptId={text(config.scriptId)}
                  invalid={!!error}
                  value={text(val)}
                  choose={(id) => update({ ...config, execUser: id })}
                />
              ) : key === 'connectionRef' ? (
                <Connection
                  env={env}
                  params={params}
                  value={text(val)}
                  disabled={locked}
                  invalid={!!error}
                  onSelect={write}
                />
              ) : type === 'hosts' ? (
                <Hosts
                  key={JSON.stringify([step.key, !!addHostParam, !!locked])}
                  env={env}
                  params={params}
                  addHostParam={locked ? undefined : addHostParam}
                  value={val}
                  onChange={write}
                  readOnly={locked}
                  error={error}
                />
              ) : type === 'replacements' ? (
                <PairRows
                  rows={Array.isArray(val) ? val : []}
                  label={label}
                  path={key}
                  readOnly={locked}
                  errorOf={(...paths) => fieldError(issues, ...paths) || undefined}
                  update={write}
                />
              ) : type === 'stringMap' ? (
                <Pairs
                  label={label}
                  path={key}
                  value={val}
                  readOnly={locked}
                  errorOf={(...paths) => fieldError(issues, ...paths) || undefined}
                  update={write}
                />
              ) : type === 'boolean' ? (
                <Checkbox
                  aria-label={label}
                  disabled={locked}
                  checked={val === true}
                  onChange={(next) => write(next)}
                />
              ) : type === 'integer' && key === 'mode' ? (
                <OctalMode value={val} disabled={locked} onChange={write} />
              ) : type === 'integer' ? (
                <NumberInput
                  disabled={locked}
                  aria-label={label}
                  precision={0}
                  min={0}
                  value={typeof val === 'number' ? val : null}
                  onChange={write}
                />
              ) : type === 'string' ? (
                <Input
                  aria-label={label}
                  disabled={locked}
                  value={text(val)}
                  aria-invalid={!!error}
                  onChange={(e) => write(e.target.value)}
                />
              ) : (
                <Hint>{M.unknown}</Hint>
              )}
              {field.unavailableReason && <Hint>{field.unavailableReason}</Hint>}
            </Field>
          </div>
        )
      })}
    </div>
  )
}
