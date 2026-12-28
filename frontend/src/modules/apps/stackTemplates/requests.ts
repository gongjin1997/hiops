import { hasUnsupportedType } from '../stepInputs'
import type { TemplateStep } from '../api'
import { hasRevision, templateOptions, validVersion } from '../versions/requests'

type Scoped = { envId?: string; environmentId?: string; appId?: string }
export type StackChoice = { id: string; version: string; revision: string }

export function inScope(value: unknown, env: string, app: string | undefined) {
  const row = value as Scoped | undefined
  return (
    (row?.envId === undefined || row.envId === env) &&
    (row?.environmentId === undefined || row.environmentId === env) &&
    (row?.appId === undefined || row.appId === app)
  )
}

// 创建接口按版本号取当时的修订。确认有覆盖参数的切换或提交前，复核未固定修订的版本详情。
export async function checkCurrent(
  env: string,
  app: string | undefined,
  choice: StackChoice,
  signal: AbortSignal,
  steps?: TemplateStep[],
) {
  if (!choice.id || !validVersion(choice.version) || !hasRevision(choice.revision)) return false
  const options = templateOptions(env, app, choice.id, { version: choice.version })
  const row = await options.queryFn({ signal })
  if (
    steps &&
    (row.steps.length !== steps.length ||
      row.steps.some((step, i) => {
        const original = steps[i]
        return (
          step.key !== original.key ||
          step.type !== original.type ||
          !!step.disable !== !!original.disable
        )
      }))
  )
    return false
  return (
    !signal.aborted &&
    inScope(row, env, app) &&
    row.revision === choice.revision &&
    !hasUnsupportedType(row.steps)
  )
}
