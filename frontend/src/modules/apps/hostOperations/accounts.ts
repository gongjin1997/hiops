import type { TemplateStep } from '../api'
import type { Config } from '../stepInputs'
import { hostAction, object, secretAction } from './declarations'
import { validName } from './files'
import M from './messages.json'

// 草稿只带不透明引用。输入不进入序列化快照、幂等键比较或读取响应。
const pending = Symbol()
const reenter = Symbol()
const values = new WeakMap<object, string>()
type Local = Config & { [pending]?: { id: number }; [reenter]?: boolean }
let sequence = 0
export const writeId = (cfg?: Local) => cfg?.[pending]?.id
export const changes = (steps: TemplateStep[]) => steps.map((st) => writeId(st.config))

export function editPassword(cfg: Local, value: string): Config {
  const next = { ...cfg }
  if (value) {
    const ref = { id: ++sequence }
    values.set(ref, value)
    next[pending] = ref
  } else delete next[pending]
  return next
}

// 两种旧格式只在读取边界解开。冲突格式不自动选择其中一份。
function readStep(step: TemplateStep) {
  if (step.legacyCustom) {
    return {
      key: step.key,
      type: step.type,
      name: step.name,
      disable: step.disable,
      legacyCustom: true,
    }
  }
  const wire = step as TemplateStep & { stepType?: string; stepName?: string }
  const type = wire.stepType ?? wire.type
  if (!hostAction(type)) return step
  let result = step
  if (wire.stepType) {
    if ('config' in step || 'type' in step || 'name' in step) throw new Error(M.shape)
    const { stepType, stepName, key, policy, dependsOn, sourceComponent, disable, ...flat } = wire
    const config: Config = { ...flat }
    const extra: Config = {}
    for (const k of [
      'id',
      'stepId',
      'position',
      'description',
      'descInfo',
      'stepDesc',
      'isError',
      'updatedAt',
      'createdAt',
      'timeOut',
    ]) {
      if (k in config) {
        extra[k] = config[k]
        delete config[k]
      }
    }
    result = {
      ...extra,
      key,
      policy,
      dependsOn,
      sourceComponent,
      disable,
      type: stepType,
      name: stepName ?? '',
      config,
    }
  }
  if ('password' in result || 'passwordSet' in result) throw new Error(M.shape)
  if (!object(result.config)) return result
  if ('password' in result.config) {
    const config: Local = { ...result.config, [reenter]: true }
    delete config.password
    delete config.passwordSet
    return { ...result, config }
  }
  return result
}

export function readHostSteps<T extends { steps: TemplateStep[] }>(doc: T): T {
  if (!doc?.steps?.length) return doc
  return { ...doc, steps: doc.steps.map(readStep) }
}

export function passwordIssue(
  st: TemplateStep,
  old: TemplateStep[],
  component: boolean,
  unavailable: boolean,
) {
  const cfg: Local = st.config ?? {}
  if (
    component &&
    (st.type === 'addUser' || cfg.passwordSet != null || cfg[pending] || cfg[reenter])
  )
    return M.noSecret
  if (unavailable && (cfg[pending] || cfg.passwordSet)) return M.restricted
  if (cfg[pending]) return
  if (cfg[reenter]) return M.newPassword
  if (cfg.passwordSet === true) {
    const source = old.filter((s) => s.key === st.key)
    const base = source[0]
    if (
      st.key &&
      source.length === 1 &&
      base.type === st.type &&
      base.config?.passwordSet === true &&
      base.config.userName === cfg.userName &&
      base.config.execUser === cfg.execUser &&
      JSON.stringify(base.config.hosts) === JSON.stringify(cfg.hosts)
    )
      return
    return M.newPassword
  }
  if (st.type === 'addUser') return unavailable ? M.restricted : M.newPassword
  if (st.type === 'updateUser' && !cfg.groupName) return M.change
}

export function accountIssue(key: string, value: unknown, required: boolean) {
  if (value === '' || value === undefined) return required ? M.required : undefined
  if (typeof value !== 'string') return M.shape
  if (key === 'gid')
    return !/^\d+$/.test(value) || +value < 1 || +value > 65535 ? M.badGid : undefined
  if (!validName(value)) return M.badName
}

// 仅普通模板的最终写请求解引用。变更口令与沿用标记互斥。
export function forWrite<T extends { steps: TemplateStep[] }>(draft: T): T {
  return {
    ...draft,
    steps: draft.steps.map((step) => {
      const cfg: Local = step.config ?? {}
      const ref = cfg[pending]
      if (!ref) return step
      const password = values.get(ref)
      if (!secretAction(step.type) || !password) throw new Error(M.newPassword)
      const config: Local = { ...cfg, password }
      delete config.passwordSet
      delete config[pending]
      delete config[reenter]
      return { ...step, config }
    }),
  }
}
