import type { StackMember, Step } from '@/api/schema'
import type { DeployTemplate, RunGroupMember } from './api'
import { hasDependencyCycle, stepKeyAt } from './util'
import L from './groupText.json'
import V from './versions/messages.json'

export interface GraphStep {
  id: string
  key: string
  label: string
  type: string
  status: string
  deps: string[]
}

export interface GraphColumn {
  key: string
  label: string
  source: string
  steps: GraphStep[]
  error?: string
}

export function renameMember(members: RunGroupMember[], index: number, key: string) {
  const old = members[index].key
  // References to a temporary duplicate keep pointing at the first occurrence.
  const unique = !members.some((mem, i) => i !== index && mem.key === old)
  return members.map((mem, i) => {
    if (i === index) return { ...mem, key }
    if (!unique || !mem.dependsOn?.includes(old)) return mem
    return { ...mem, dependsOn: mem.dependsOn.map((dep) => (dep === old ? key : dep)) }
  })
}

export function removeMember(members: RunGroupMember[], index: number) {
  const old = members[index].key
  const rest = members.filter((_, i) => i !== index)
  if (rest.some((mem) => mem.key === old)) return rest
  return rest.map((mem) => ({ ...mem, dependsOn: mem.dependsOn?.filter((dep) => dep !== old) }))
}

export function nextMemberKey(members: RunGroupMember[]) {
  const keys = new Set(members.map((m) => m.key))
  let i = members.length + 1
  while (keys.has('m' + i)) i++
  return 'm' + i
}

// Match stepContext.specs: a member starts after the last enabled step of its
// predecessors. A disabled step forwards its dependencies, never a fake node.
export function groupPreview(
  input: RunGroupMember[],
  templates: DeployTemplate[],
  stored = false,
  unpinned = templates,
): GraphColumn[] {
  // Existing groups may use the mN fallback without ever persisting that key.
  const members = stored ? input.map((m, i) => (m.key ? m : { ...m, key: 'm' + (i + 1) })) : input
  const sources = new Map(templates.map((t) => [JSON.stringify([t.id, t.version]), t]))
  const keys = new Set<string>()
  const duplicate = new Set<string>()
  for (const { key } of members) {
    if (!key.trim() || key.includes(':') || key !== key.trim() || keys.has(key)) duplicate.add(key)
    keys.add(key)
  }
  const cycle = duplicate.size === 0 && hasDependencyCycle(members)
  const last = new Map<string, string>()
  return members.map((member, index) => {
    const { key, templateId, dependsOn = [] } = member
    const tpl =
      member.templateVersion === undefined
        ? unpinned.find((t) => t.id === templateId)
        : sources.get(JSON.stringify([templateId, member.templateVersion]))
    const label = tpl?.name || member.name
    const version = member.templateVersion ?? (stored ? V.notPinned : tpl?.version)
    const col: GraphColumn = {
      key,
      label: key || 'm' + (index + 1),
      source: [label, version].filter(Boolean).join(' · '),
      steps: [],
    }
    if (duplicate.has(key)) col.error = L.duplicate
    else if (cycle) col.error = L.cyclic
    else if (
      new Set(dependsOn).size !== dependsOn.length ||
      dependsOn.some((dep) => !last.has(dep))
    )
      col.error = L.invalid
    if (!tpl) return { ...col, error: col.error ?? L.missing }
    const refs = new Map<string, string[]>()
    const starts = new Set<string>()
    let previous = dependsOn.flatMap((dep) => last.get(dep) ?? [])
    for (const [i, step] of (tpl.steps ?? []).entries()) {
      const local = stepKeyAt(step, i)
      const explicit = step.dependsOn ?? []
      if (
        refs.has(local) ||
        local !== local.trim() ||
        new Set(explicit).size !== explicit.length ||
        explicit.some((dep) => !refs.has(dep))
      ) {
        col.error ??= L.missingStep
      }
      const deps = explicit.length
        ? [...new Set(explicit.flatMap((dep) => refs.get(dep) ?? []))]
        : previous
      if (step.disable) {
        refs.set(local, deps)
        continue
      }
      if (
        step.type === 'sleepStep' &&
        ['startAmId', 'startName', 'amName'].some((k) => !!step.config?.[k])
      ) {
        col.error ??= L.unavailable
      }
      if (step.type === 'startStep' && step.name) {
        if (starts.has(step.name)) col.error ??= L.duplicateStart
        starts.add(step.name)
      }
      const id = key + ':' + local
      col.steps.push({ id, key: id, label: step.name || local, type: step.type, status: '', deps })
      previous = [id]
      refs.set(local, previous)
    }
    const tail = col.steps.at(-1)
    if (tail) last.set(key, tail.key)
    else col.error ??= L.empty
    return col
  })
}

// Use only the persisted run. A live template may have changed since launch.
export function executionGraph(
  steps: Pick<
    Step,
    'id' | 'position' | 'stepKey' | 'name' | 'executorType' | 'status' | 'dependsOn'
  >[],
  bindings: StackMember[] = [],
): GraphColumn[] {
  const columns = new Map<string, GraphColumn>()
  for (const step of [...steps].sort((a, b) => a.position - b.position)) {
    const split = step.stepKey.indexOf(':')
    const member = split < 1 ? '' : step.stepKey.slice(0, split)
    if (!columns.has(member)) {
      const match = bindings.find((item) => item.key === member)
      const source = match
        ? [match.templateName, match.templateVersion, match.templateRevision?.slice(0, 8)]
            .filter(Boolean)
            .join(' · ')
        : ''
      columns.set(member, {
        key: member,
        label: member || L.single,
        source: source || L.run,
        steps: [],
      })
    }
    columns.get(member)!.steps.push({
      id: step.id,
      key: step.stepKey,
      label: step.name || step.stepKey,
      type: step.executorType,
      status: step.status,
      deps: step.dependsOn ?? [],
    })
  }
  return Array.from(columns.values())
}
