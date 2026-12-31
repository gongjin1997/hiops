import type { ScriptSummary } from '@/api/schema'
import { scriptRules } from '@/domain/Scripts/binding'
import { scriptConfig, UPDATE } from '../stepInputs'
import type { Draft } from '../versions/requests'
import L from './messages.json'

export const targets = ['db', 'mq', 'java', 'k8s', 'other'] as const
export type Target = (typeof targets)[number]
const names = (script: ScriptSummary) => Object.keys(scriptRules(script)).sort()

export function inputs(install: ScriptSummary, check: ScriptSummary, publish: string[]) {
  const required = new Map<string, boolean>()
  for (const script of [install, check]) {
    for (const key of names(script)) {
      required.set(
        key,
        required.get(key) || !script.optionalParams?.includes(key) || publish.includes(key),
      )
    }
  }
  return Array.from(required, ([key, required]) => ({ key, type: 'string' as const, required }))
}

/** 生成可继续编排的普通步骤，仅引用脚本编号和摘要。每个脚本只接收自己声明的参数。 */
export function prepare(
  target: Target,
  install: ScriptSummary,
  check: ScriptSummary,
  account: string,
  publish: string[],
): Omit<Draft, 'version'> {
  const hostKey = target + '.hosts'
  const config = (script: ScriptSummary) =>
    scriptConfig(
      {
        hosts: '${' + hostKey + '}',
        execUser: script.executeUser || account,
        params: Object.fromEntries(names(script).map((key) => [key, '${' + key + '}'])),
      },
      false,
      script,
    )
  const outputs = names(check).filter((key) => publish.includes(key))
  const steps: Draft['steps'] = [
    {
      key: 'install',
      type: 'script',
      name: install.scriptName,
      config: config(install),
      policy: { timeoutSeconds: 1800 },
    },
    {
      key: 'check',
      type: 'script',
      name: check.scriptName,
      config: config(check),
      dependsOn: ['install'],
      policy: { timeoutSeconds: 180 },
    },
  ]
  if (outputs.length)
    steps.push({
      key: 'register',
      type: UPDATE,
      name: L.register,
      dependsOn: ['check'],
      config: { configs: outputs.map((parameter) => ({ parameter })) },
    })
  return {
    name: install.scriptName,
    description: steps.map((step) => step.name).join(' → '),
    parameters: [
      { key: hostKey, label: L.hosts.replace('{kind}', L[target]), type: 'host', required: true },
      ...inputs(install, check, outputs),
    ],
    steps,
  }
}
