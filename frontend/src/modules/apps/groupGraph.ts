import type { StackMember, Step, GroupDeployment } from '@/api/schema'
import type { DeployTemplate, RunGroupMember } from './api'
import { hasDependencyCycle } from '@/lib/executions/dependencies'
import L from './groupText.json'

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

// Match stepContext.specs and OpenEnds: implicit dependencies join all open
// branches. Disabled steps forward dependencies without consuming a branch.
export function groupPreview(
  members: (RunGroupMember & { template?: DeployTemplate })[],
): GraphColumn[] {
  const keys = new Set<string>()
  const duplicate = new Set<string>()
  for (const { key } of members) {
    if (!key.trim() || key.includes(':') || key !== key.trim() || keys.has(key)) duplicate.add(key)
    keys.add(key)
  }
  const cycle = duplicate.size === 0 && hasDependencyCycle(members, (m) => m.dependsOn)
  const ends = new Map<string, string[]>()
  return members.map((member, index) => {
    const { key, templateId, template: tpl, dependsOn = [] } = member
    const label = tpl?.name
    const col: GraphColumn = {
      key,
      label: key || 'm' + (index + 1),
      source: [label, member.templateVersion].filter(Boolean).join(' · '),
      steps: [],
    }
    if (duplicate.has(key)) col.error = L.duplicate
    else if (cycle) col.error = L.cyclic
    else if (
      new Set(dependsOn).size !== dependsOn.length ||
      dependsOn.some((dep) => !ends.has(dep))
    )
      col.error = L.invalid
    if (!tpl) return { ...col, error: col.error ?? (templateId ? L.missing : L.choose) }
    const refs = new Map<string, string[]>()
    const starts = new Set<string>()
    const tails = new Set(dependsOn.flatMap((dep) => ends.get(dep) ?? []))
    for (const step of tpl.steps) {
      const local = step.key
      const explicit = step.dependsOn ?? []
      if (
        refs.has(local) ||
        new Set(explicit).size !== explicit.length ||
        explicit.some((dep) => !refs.has(dep))
      ) {
        col.error ??= L.missingStep
      }
      const deps = explicit.length
        ? [...new Set(explicit.flatMap((dep) => refs.get(dep) ?? []))]
        : Array.from(tails)
      if (step.disable) {
        refs.set(local, deps)
        continue
      }
      if (step.type === 'startStep' && step.name) {
        if (starts.has(step.name)) col.error ??= L.duplicateStart
        starts.add(step.name)
      }
      const id = key + ':' + local
      col.steps.push({ id, key: id, label: step.name || local, type: step.type, status: '', deps })
      for (const dep of deps) tails.delete(dep)
      tails.add(id)
      refs.set(local, [id])
    }
    if (col.steps.length) ends.set(key, Array.from(tails))
    else col.error ??= L.empty
    return col
  })
}

// 草稿、已保存的定义和待提交表单都使用同一份步骤顺序与成员绑定。
export function deploymentGraph(deployment: GroupDeployment) {
  return executionGraph(
    deployment.steps.map((st, position) => ({
      id: st.key ?? '',
      stepKey: st.key ?? '',
      name: st.name || st.key || st.type,
      executorType: st.type,
      dependsOn: st.dependsOn,
      status: '',
      position,
    })),
    deployment.members,
  )
}

// 已启动的堆栈只使用当时的快照，不能用后来改过的模板补全。
export function executionGraph(
  steps: Pick<
    Step,
    'id' | 'stepKey' | 'name' | 'executorType' | 'position' | 'status' | 'dependsOn'
  >[],
  bindings: StackMember[] = [],
): GraphColumn[] {
  const columns = new Map<string, GraphColumn>()
  const byMember = new Map(bindings.map((binding) => [binding.key, binding]))
  for (const step of [...steps].sort((a, b) => a.position - b.position)) {
    const split = step.stepKey.indexOf(':')
    const member = split < 1 ? '' : step.stepKey.slice(0, split)
    if (!columns.has(member)) {
      const match = byMember.get(member)
      const source =
        match &&
        [match.templateName, match.templateVersion, match.templateRevision.slice(0, 8)].join(' · ')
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
