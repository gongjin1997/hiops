import { describe, expect, it } from 'vitest'
import type { DeployTemplate, ExecStep, RunGroupMember, TemplateStep } from '../api'
import {
  groupPreview,
  executionGraph,
  nextMemberKey,
  removeMember,
  renameMember,
} from '../groupGraph'
import L from '../groupText.json'

const step = (key: string, props: Partial<TemplateStep> = {}): TemplateStep => ({
  type: 'startStep',
  name: key || 'Start',
  key,
  ...props,
})
const template = (...steps: TemplateStep[]): DeployTemplate => ({
  id: 'tpl',
  name: 'Service',
  version: '1.2',
  parameters: [],
  steps,
  readOnly: false,
})
const member = (key: string, ...dependsOn: string[]): RunGroupMember => ({
  key,
  templateId: 'tpl',
  dependsOn,
})
const chain = [member('a'), member('b', 'a')]
const exec = (
  stepKey: string,
  position: number,
  status: string,
  dependsOn?: string[],
): ExecStep & { dependsOn?: string[] } => ({
  id: stepKey + '-id',
  stepKey,
  position,
  name: stepKey,
  status,
  executorType: 'startStep',
  dependsOn,
})

describe('run group diagram', () => {
  it('binds members by stable template id and shows actual version, with explicit and implicit dependencies', () => {
    const input = [template(step(''), step('s2'), step('s3', { dependsOn: ['step-1'] }))]
    const cols = groupPreview(chain, input)
    expect(cols[0].source).toBe('Service · 1.2')
    expect(cols[1].steps.map((st) => st.deps)).toEqual([['a:s3'], ['b:step-1'], ['b:step-1']])
    expect(cols.every((c) => !c.error)).toBe(true)
  })
  it('forwards disabled dependencies rather than displaying steps that will never run', () => {
    const t = template(
      step('one'),
      step('off', { disable: true }),
      step('next', { dependsOn: ['one', 'off'] }),
      step('skip', { disable: true }),
    )
    const [a, b] = groupPreview(chain, [t])
    expect(a.steps.map((st) => st.key)).toEqual(['a:one', 'a:next'])
    expect(a.steps[1].deps).toEqual(['a:one'])
    expect(b.steps[0].deps).toEqual(['a:next'])
  })
  it('uses the persisted empty key alias in read-only graphs without mutating the group', () => {
    const refs = [member(''), member('two', 'm1')]
    const saved = groupPreview(refs, [template(step('start'))], true)
    expect(saved.map((c) => c.error)).toEqual([undefined, undefined])
    expect(saved[1].steps[0].deps).toEqual(['m1:start'])
    expect(refs[0].key).toBe('')
    const editing = renameMember(renameMember(chain, 0, ''), 0, 'renamed')
    expect(editing[1].dependsOn).toEqual(['renamed'])
  })
  it('rejects unresolved, duplicate, cyclic and out-of-order member keys', () => {
    const t = [template(step('one'))]
    expect(groupPreview([member('a', 'missing')], t)[0].error).toBe(L.invalid)
    expect(groupPreview([member('a', 'b'), member('b')], t)[0].error).toBe(L.invalid)
    expect(groupPreview([member('a'), member('a')], t).map((c) => c.error)).toEqual([
      L.duplicate,
      L.duplicate,
    ])
    expect(groupPreview([member(''), member('a:b')], t).map((c) => c.error)).toEqual([
      L.duplicate,
      L.duplicate,
    ])
    expect(groupPreview([member('a', 'b'), member('b', 'a')], t)[0].error).toBe(L.cyclic)
  })
  it('shows missing templates, absent enabled steps and invalid local references', () => {
    expect(groupPreview(chain, [])[0].error).toBe(L.missing)
    expect(groupPreview(chain, [template(step('a', { disable: true }))])[0].error).toBe(L.empty)
    expect(groupPreview(chain, [template(step('x', { dependsOn: ['y'] }))])[0].error).toBe(
      L.missingStep,
    )
    expect(groupPreview(chain, [template(step('x'), step('y', { name: 'x' }))])[0].error).toBe(
      L.duplicateStart,
    )
  })
  it('never exposes inputs, including in unsupported legacy steps', () => {
    const t = template(step('a', { type: 'sleepStep', config: { startName: 'private-data' } }))
    const g = groupPreview(chain, [t])
    expect(g[0].error).toBe(L.unavailable)
    expect(JSON.stringify(g)).not.toContain('private-data')
  })
  it('keeps dependencies consistent on rename, remove and add', () => {
    expect(renameMember(chain, 0, 'c')[1].dependsOn).toEqual(['c'])
    expect(removeMember(chain, 0)[0].dependsOn).toEqual([])
    expect(nextMemberKey([member('m2')])).toBe('m3')
    expect(chain[1].dependsOn).toEqual(['a'])
  })
  it('uses only the actual run with stable node ids and preserves order without mutating the snapshot', () => {
    const s = [exec('m2:y', 2, 'running', ['m1:x']), exec('m1:x', 1, 'succeeded')]
    const cols = executionGraph(s)
    expect(cols.map((c) => c.key)).toEqual(['m1', 'm2'])
    expect(cols[1].steps[0]).toMatchObject({ deps: ['m1:x'], id: 'm2:y-id', status: 'running' })
    expect(s[0].position).toBe(2)
  })
})
