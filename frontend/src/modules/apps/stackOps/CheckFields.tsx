import type { CheckConfig, StackOpsCheck } from '@/api/schema'
import type { ReactNode } from 'react'

import { Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { useRegisteredScripts } from '@/domain/Scripts/registry'
import { blankParams, ScriptParams } from '../scripts/ScriptParams'
import { ScriptSelect } from '../scripts/ScriptSelect'
import S from '../scripts/messages.json'
import { Pairs } from '../sections/Pairs'
import L from './messages.json'
import { Field, FormGroup, IconButton, Input, NumberInput, Select, useConfirm } from '@/kit'

type CheckType = StackOpsCheck['checkType']
const types = Object.entries(L.types).map(([value, label]) => ({
  value: value as CheckType,
  label,
}))
const blank: Record<CheckType, CheckConfig> = {
  http: { method: 'GET' },
  tcp: {},
  process: { minInstances: 1 },
  script: { expectExitCode: 0 },
}
const methods = (['GET', 'HEAD', 'POST'] as const).map((value) => ({ value }))

type Fields = {
  env: string
  config: CheckConfig
  locked: boolean
  /** 参数是 config 里的字段名 */
  errorOf: (key: string) => string | undefined
  path: string
  update: (patch: CheckConfig) => void
}

export function CheckFields({
  env,
  index,
  check,
  locked,
  errorOf,
  onChange,
  onRemove,
}: {
  env: string
  index: number
  check: StackOpsCheck
  locked: boolean
  errorOf: (path: string) => string | undefined
  onChange: (patch: Partial<StackOpsCheck>) => void
  onRemove: () => void
}) {
  const confirm = useConfirm()
  const path = `statusChecks[${index}].`
  const title = L.check.replace('{n}', String(index + 1))
  const name = check.name.trim()
  const { checkType: type, config = {} } = check
  const change = async (next: CheckType) => {
    if (next === type) return
    const filled = JSON.stringify(config) !== JSON.stringify(blank[type])
    if (
      !filled ||
      (await confirm({
        title: L.switchType,
        content: L.switchBody,
        okText: L.switch,
        warning: true,
      }))
    )
      onChange({ checkType: next, config: blank[next] })
  }
  const fields: Fields = {
    env,
    config,
    locked,
    path: path + 'config',
    errorOf: (key) => errorOf(`${path}config.${key}`),
    update: (patch) => onChange({ config: { ...config, ...patch } }),
  }
  return (
    <FormGroup
      title={name ? title + msg.common.titleSep + name : title}
      extra={
        !locked && <IconButton danger label={L.removeCheck} icon={<Trash2 />} onClick={onRemove} />
      }
    >
      <div className="flex flex-col gap-5">
        <Row>
          <Field label={L.checkName} required error={errorOf(path + 'name')}>
            <Input
              readOnly={locked}
              value={check.name}
              onChange={(e) => onChange({ name: e.target.value })}
            />
          </Field>
          <Field label={L.type} required>
            <Select
              disabled={locked}
              options={types}
              value={type}
              onChange={(value) => void change(value)}
            />
          </Field>
          <Field label={L.timeout} required error={errorOf(path + 'timeoutSeconds')}>
            <NumberInput
              disabled={locked}
              precision={0}
              value={check.timeoutSeconds}
              onChange={(n) => onChange({ timeoutSeconds: n ?? 0 })}
            />
          </Field>
        </Row>
        {type === 'http' && <HttpFields {...fields} />}
        {type === 'tcp' && (
          <Row>
            <Text {...fields} name="host" label={L.host} required />
            <Count {...fields} name="port" label={L.port} required />
          </Row>
        )}
        {type === 'process' && (
          <Row>
            <Text {...fields} name="processName" label={L.process} />
            <Text {...fields} name="processPattern" label={L.pattern} help={L.either} />
            <Count {...fields} name="minInstances" label={L.instances} required />
          </Row>
        )}
        {type === 'script' && <ScriptFields {...fields} />}
      </div>
    </FormGroup>
  )
}

const Row = ({ children }: { children: ReactNode }) => (
  <div className="grid grid-cols-1 gap-x-6 gap-y-5 lg:grid-cols-3">{children}</div>
)

type Entry<K extends keyof CheckConfig> = Fields & {
  name: K
  label: string
  required?: boolean
  help?: string
}

const Text = ({
  config,
  locked,
  errorOf,
  update,
  name,
  ...field
}: Entry<'url' | 'expectBodyContains' | 'host' | 'processName' | 'processPattern'>) => (
  <Field label={field.label} required={field.required} help={field.help} error={errorOf(name)}>
    <Input
      autoComplete="off"
      readOnly={locked}
      value={config[name] ?? ''}
      onChange={(e) => update({ [name]: e.target.value || undefined })}
    />
  </Field>
)

const Count = ({
  config,
  locked,
  errorOf,
  update,
  name,
  ...field
}: Entry<'expectStatusMin' | 'expectStatusMax' | 'port' | 'minInstances' | 'expectExitCode'>) => (
  <Field label={field.label} required={field.required} help={field.help} error={errorOf(name)}>
    <NumberInput
      disabled={locked}
      precision={0}
      value={config[name] ?? null}
      onChange={(n) => update({ [name]: n ?? undefined })}
    />
  </Field>
)

function HttpFields(props: Fields) {
  const { config, locked, errorOf, update, path } = props
  return (
    <>
      <Row>
        <Field label={L.method} error={errorOf('method')}>
          <Select
            disabled={locked}
            options={methods}
            value={config.method ?? 'GET'}
            onChange={(method) => update({ method })}
          />
        </Field>
        <div className="lg:col-span-2">
          <Text {...props} name="url" label={L.url} required />
        </div>
        <Count {...props} name="expectStatusMin" label={L.statusMin} help={L.statusHint} />
        <Count {...props} name="expectStatusMax" label={L.statusMax} />
        {(config.method !== 'HEAD' || !!config.expectBodyContains) && (
          <Text {...props} name="expectBodyContains" label={L.body} />
        )}
      </Row>
      <Field
        label={L.headers}
        data-field={path + '.headers'}
        error={errorOf('headers')}
        help={L.headersHint}
      >
        <Pairs
          label={L.headers}
          path="headers"
          value={config.headers}
          readOnly={locked}
          errorOf={errorOf}
          update={(headers) => update({ headers })}
        />
      </Field>
    </>
  )
}

function ScriptFields(props: Fields) {
  const { env, config, locked, errorOf, path, update } = props
  const script = useRegisteredScripts(env).data?.find((item) => item.id === config.scriptId)
  return (
    <>
      <Row>
        <div className="lg:col-span-2">
          <Field
            label={L.script}
            required
            error={errorOf('scriptId')}
            help={script?.executeUser && S.user.replace('{user}', script.executeUser)}
          >
            <ScriptSelect
              env={env}
              label={L.script}
              disabled={locked}
              invalid={!!errorOf('scriptId')}
              value={config.scriptId}
              onSelect={(next) =>
                update({
                  scriptId: next.id,
                  scriptArgs: blankParams(next.paramRules, config.scriptArgs),
                })
              }
            />
          </Field>
        </div>
        <Count {...props} name="expectExitCode" label={L.exitCode} required />
      </Row>
      {config.scriptId && (
        <Field label={L.params}>
          <ScriptParams
            rules={script && (script.paramRules ?? {})}
            values={config.scriptArgs ?? {}}
            path={path + '.scriptArgs'}
            disabled={locked}
            errorOf={(key) => errorOf(key.slice(path.length + 1))}
            onChange={(scriptArgs) => update({ scriptArgs })}
          />
        </Field>
      )}
    </>
  )
}
