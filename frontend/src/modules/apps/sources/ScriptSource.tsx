import type { ScriptRecord } from '@/api/schema'
import { useState } from 'react'

import { scriptRules } from '@/domain/Scripts/binding'
import { CodeEditor } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { useRegisteredScripts } from '../api'
import { ScriptParams } from '../scripts/ScriptParams'
import { ScriptSelect } from '../scripts/ScriptSelect'
import { Pairs } from '../sections/Pairs'
import { fieldError, referenceParams, scriptConfig, text } from '../stepInputs'
import type { SourceProps } from './props'
import M from '../stepMessages.json'
import L from './messages.json'
import { Button, Field, Hint, Notice, RadioGroup, Select, useConfirm } from '@/kit'

type Kind = 'registered' | 'inline'

/** 脚本步骤执行什么：选已登记脚本并填参数，或直接编写正文。 */
export function ScriptSource({
  env,
  config,
  issues,
  readOnly,
  update,
  params: definitions = [],
}: SourceProps) {
  const scripts = useRegisteredScripts(env)
  const confirm = useConfirm()
  const [kind, setKind] = useState<Kind>('scriptContent' in config ? 'inline' : 'registered')
  const sources = referenceParams(definitions)
    .filter((p) => /^[A-Za-z_][A-Za-z0-9_.-]{0,127}$/.test(p.key))
    .map((p) => ({ value: '${' + p.key + '}', label: p.label ? `${p.label} (${p.key})` : p.key }))
  const script = scripts.data?.find((item) => item.id === config.scriptId)
  const digest = text(config.scriptDigest)
  const params = (config.params ?? {}) as Record<string, string>
  const error = fieldError(issues, 'scriptId', 'scriptDigest', 'scriptContent', 'scriptType')
  const errorOf = (path: string) => fieldError(issues, path) || undefined
  // 没填的参数不写进步骤：平台会补上内置值，或按空文本传给脚本。
  const setParams = (next: Record<string, string>) =>
    update({ ...config, params: Object.fromEntries(Object.entries(next).filter(([, v]) => v)) })
  const change = async (next: Kind) => {
    if (
      text(config.scriptContent) &&
      !(await confirm({
        title: msg.apps.components.replaceFile,
        content: L.switchInline,
        okText: msg.apps.components.replace,
        warning: true,
      }))
    )
      return
    setKind(next)
    update(scriptConfig(config, next === 'inline'))
  }
  const select = (next: ScriptRecord) => update(scriptConfig(config, false, next))
  return (
    <div className="flex flex-col gap-3" data-field="script-source">
      <RadioGroup
        aria-label={L.scriptKind}
        disabled={readOnly}
        value={kind}
        options={[
          { value: 'registered', label: L.registered },
          { value: 'inline', label: L.inline },
        ]}
        onChange={(next) => void change(next)}
      />
      {kind === 'registered' ? (
        <>
          <Field
            label={L.registered}
            required
            error={error}
            help={digest && L.digest + ' ' + digest}
          >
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
                rules={script && scriptRules(script.paramRules)}
                sources={sources.length ? sources : undefined}
                values={params}
                path="params"
                disabled={readOnly}
                errorOf={errorOf}
                onChange={setParams}
              />
            </Field>
          )}
        </>
      ) : (
        <>
          <Field label={M.scriptType}>
            <Select
              aria-label={M.scriptType}
              disabled={readOnly}
              value={text(config.scriptType) || 'shell'}
              options={['shell', 'python'].map((value) => ({ value }))}
              onChange={(scriptType) => update({ ...config, scriptType })}
            />
          </Field>
          <Field label={M.scriptContent} required error={error}>
            <CodeEditor
              ariaLabel={M.scriptContent}
              language={config.scriptType === 'python' ? 'python' : 'shell'}
              readOnly={readOnly}
              value={text(config.scriptContent)}
              placeholder={msg.common.scriptPlaceholder}
              onChange={(scriptContent) => update({ ...config, scriptContent })}
            />
            <Hint>{L.inlineHint}</Hint>
          </Field>
          <Field label={M.params} data-field="params" error={errorOf('params')}>
            <Pairs
              label={M.params}
              path="params"
              value={params}
              readOnly={readOnly}
              errorOf={(...paths) => fieldError(issues, ...paths) || undefined}
              update={setParams}
            />
          </Field>
        </>
      )}
    </div>
  )
}
