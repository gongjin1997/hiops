import type { ScriptSummary } from '@/api/schema'

import { scriptRules } from '@/domain/Scripts/binding'
import { useRegisteredScripts } from '@/domain/Scripts/registry'
import { ScriptParams } from '../scripts/ScriptParams'
import { ScriptSelect } from '../scripts/ScriptSelect'
import { fieldError, templateSources, scriptConfig, text, scriptSource } from '../stepInputs'
import type { SourceProps } from './props'
import M from '../stepMessages.json'
import L from './messages.json'
import { Button, Field, Notice } from '@/kit'

export function ScriptSource({
  env,
  config,
  issues,
  readOnly,
  update,
  params: definitions = [],
}: SourceProps) {
  const scripts = useRegisteredScripts(env)
  const sources = templateSources(definitions)
  const script = scripts.data?.find((item) => item.id === config.scriptId)
  const digest = text(config.scriptDigest)
  const params = (config.params ?? {}) as Record<string, string>
  const error = fieldError(issues, ...scriptSource)
  const errorOf = (path: string) => fieldError(issues, path) || undefined
  // 没填的参数不写进步骤：平台会补上内置值，或按空文本传给脚本。
  const setParams = (next: Record<string, string>) =>
    update({ ...config, params: Object.fromEntries(Object.entries(next).filter(([, v]) => v)) })
  const select = (next: ScriptSummary) => update(scriptConfig(config, next))
  return (
    <div className="flex flex-col gap-3" data-field="script-source">
      <Field label={L.registered} required error={error} help={digest && L.digest + ' ' + digest}>
        <ScriptSelect
          env={env}
          label={L.registered}
          disabled={readOnly}
          invalid={!!error}
          value={text(config.scriptId)}
          onSelect={select}
        />
      </Field>
      {script && digest && script.sha256 !== digest && (
        <Notice
          type="warning"
          action={
            !readOnly && (
              <Button variant="outline" size="sm" onClick={() => select(script)}>
                {L.update}
              </Button>
            )
          }
        >
          {L.digestChanged}
        </Notice>
      )}
      {(!!config.scriptId || Object.keys(params).length > 0) && (
        <Field label={M.params} data-field="params" error={errorOf('params')}>
          <ScriptParams
            rules={script && scriptRules(script)}
            sources={sources.length ? sources : undefined}
            values={params}
            path="params"
            disabled={readOnly}
            errorOf={errorOf}
            onChange={setParams}
          />
        </Field>
      )}
    </div>
  )
}
