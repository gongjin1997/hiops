import type { TemplateStep } from '../api'
import type { Config } from '../stepInputs'
import { secretAction } from './declarations'
import { validName } from './files'
import M from './messages.json'

// 草稿只带不透明引用。输入不进入序列化快照、幂等键比较或读取响应。
const pending = Symbol()
const values = new WeakMap<object, string>()
type Local = Config & { [pending]?: { id: number } }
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

export function passwordIssue(
  st: TemplateStep,
  old: TemplateStep[],
  component: boolean,
  unavailable: boolean,
) {
  const cfg: Local = st.config ?? {}
  if (component && (st.type === 'addUser' || cfg.passwordSet || cfg[pending])) return M.noSecret
  if (unavailable && (cfg[pending] || cfg.passwordSet)) return M.restricted
  if (cfg[pending]) return
  if (cfg.passwordSet) {
    const base = old.find((s) => s.key === st.key)
    if (
      base?.type === st.type &&
      base.config?.passwordSet &&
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

// 最终写请求才解引用。新口令与沿用标记互斥。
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
      return { ...step, config }
    }),
  }
}
