import type { FoundationDeclaration, FlowStepSpec } from '@/api/schema'

export const newDeclaration = (): FoundationDeclaration => ({
  action: 'install',
  template: '',
  version: '',
  instance: '',
})
const label = (s?: string) => typeof s === 'string' && !!s && s === s.trim() && [...s].length <= 80
export function validDeclaration(d?: FoundationDeclaration): d is FoundationDeclaration {
  if (
    !d ||
    !label(d.instance) ||
    !label(d.template) ||
    !label(d.version) ||
    Object.keys(d).some(
      (k) => !['template', 'version', 'instance', 'action', 'host', 'parameters'].includes(k),
    )
  )
    return false
  const params = d.parameters
  if (
    params !== undefined &&
    (!params ||
      typeof params !== 'object' ||
      Array.isArray(params) ||
      Object.entries(params).some(([k, v]) => !label(k) || typeof v !== 'string'))
  )
    return false
  if (d.action === 'reuse') return !d.host && !Object.keys(params ?? {}).length
  return (d.action === 'install' || d.action === 'existing') && label(d.host)
}

export function sameDeclaration(a?: FoundationDeclaration, b?: FoundationDeclaration) {
  if (!a || !b) return !a && !b
  const params = a.parameters ?? {}
  return (
    a.action === b.action &&
    a.template === b.template &&
    a.instance === b.instance &&
    a.version === b.version &&
    (a.host ?? '') === (b.host ?? '') &&
    Object.keys(params).length === Object.keys(b.parameters ?? {}).length &&
    Object.entries(params).every(([k, v]) => b.parameters?.[k] === v)
  )
}

export function validKind(s: FlowStepSpec) {
  if (s.kind === 'foundation') return !s.release && validDeclaration(s.foundation)
  if (s.foundation) return false
  if (s.kind === 'deploy') return !!s.release
  return (s.kind === 'checkpoint' || s.kind === 'wait_acceptance') && !s.release
}

export function rename(steps: FlowStepSpec[], index: number, key: string) {
  const old = steps[index].key
  const unique = steps.every((s, i) => i === index || s.key !== old)
  return steps.map((s, i) =>
    i === index
      ? { ...s, key }
      : unique && s.after?.includes(old)
        ? { ...s, after: s.after.map((v) => (v === old ? key : v)) }
        : s,
  )
}
