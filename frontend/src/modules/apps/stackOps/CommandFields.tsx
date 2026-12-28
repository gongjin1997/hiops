import type { StackOpsCommand, TemplateParam } from '@/api/schema'

import { Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { useRegisteredScripts } from '../api'
import { blankParams, ScriptParams } from '../scripts/ScriptParams'
import { ScriptSelect } from '../scripts/ScriptSelect'
import S from '../scripts/messages.json'
import L from './messages.json'
import { Field, FormGroup, Hint, IconButton, Input, NumberInput } from '@/kit'

export function CommandFields({
  env,
  index,
  command,
  params,
  locked,
  errorOf,
  onChange,
  onRemove,
}: {
  env: string
  index: number
  command: StackOpsCommand
  params: TemplateParam[]
  locked: boolean
  errorOf: (path: string) => string | undefined
  onChange: (patch: Partial<StackOpsCommand>) => void
  onRemove: () => void
}) {
  const script = useRegisteredScripts(env).data?.find((item) => item.id === command.scriptId)
  const path = `commands[${index}].`
  const title = L.command.replace('{n}', String(index + 1))
  const name = command.commandName.trim()
  const references = [
    'stackId',
    ...params.filter((p) => !p.sensitive && p.type !== 'host').map((p) => p.key),
  ]
  return (
    <FormGroup
      title={name ? title + msg.common.titleSep + name : title}
      extra={
        !locked && (
          <IconButton danger label={L.removeCommand} icon={<Trash2 />} onClick={onRemove} />
        )
      }
    >
      <div className="flex flex-col gap-5">
        <div className="grid grid-cols-12 gap-x-6 gap-y-5">
          <div className="col-span-12 min-w-0 lg:col-span-4">
            <Field label={L.commandName} required error={errorOf(path + 'commandName')}>
              <Input
                disabled={locked}
                value={command.commandName}
                onChange={(e) => onChange({ commandName: e.target.value })}
              />
            </Field>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-5">
            <Field
              label={L.script}
              required
              error={errorOf(path + 'scriptId')}
              help={script?.executeUser && S.user.replace('{user}', script.executeUser)}
            >
              <ScriptSelect
                env={env}
                label={L.script}
                disabled={locked}
                invalid={!!errorOf(path + 'scriptId')}
                value={command.scriptId}
                onSelect={(next) =>
                  onChange({
                    scriptId: next.id,
                    paramMappings: blankParams(next.paramRules, command.paramMappings),
                  })
                }
              />
            </Field>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-3">
            <Field label={L.timeout} required error={errorOf(path + 'timeoutSeconds')}>
              <NumberInput
                disabled={locked}
                precision={0}
                value={command.timeoutSeconds}
                onChange={(n) => onChange({ timeoutSeconds: n ?? 0 })}
              />
            </Field>
          </div>
        </div>
        {command.scriptId && (
          <>
            {script && Object.keys(script.paramRules ?? {}).length > 0 && (
              <Hint>
                {L.references.replace(
                  '{names}',
                  references.map((key) => '${' + key + '}').join(L.sep),
                )}
              </Hint>
            )}
            <ScriptParams
              rules={script && (script.paramRules ?? {})}
              values={command.paramMappings ?? {}}
              path={path + 'paramMappings'}
              disabled={locked}
              errorOf={errorOf}
              onChange={(paramMappings) => onChange({ paramMappings })}
            />
          </>
        )}
      </div>
    </FormGroup>
  )
}
