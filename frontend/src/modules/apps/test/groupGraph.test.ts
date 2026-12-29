import { describe, expect, it } from 'vitest'
import type { DeployTemplate, RunGroupMember, TemplateStep } from '../api'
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
const template = (...steps: TemplateStep[]) =>
  ({
    id: 'tpl',
    name: 'Service',
    version: '1.2',
    parameters: [],
    steps,
    readOnly: false,
  }) as unknown as DeployTemplate
const member = (key: string, ...dependsOn: string[]): RunGroupMember => ({
  key,
  templateId: 'tpl',
  templateVersion: '1.2',
  dependsOn,
})
const chain = [member('a'), member('b', 'a')]
const exec = (stepKey: string, position: number, status: string, dependsOn: string[] = []) => ({
  id: stepKey + '-id',
  stepKey,
  position,
  name: stepKey,
  status,
  executorType: 'startStep',
  dependsOn,
})

const preview = (members: RunGroupMember[], template?: DeployTemplate) =>
  groupPreview(members.map((m) => ({ ...m, template })))

describe('run group diagram', () => {
  it('links all branches across members with explicit and implicit dependencies', () => {
    const input = template(step('s1'), step('s2'), step('s3', { dependsOn: ['s1'] }))
    const cols = preview(chain, input)
    expect(cols[0].source).toBe('Service · 1.2')
    expect(cols[1].steps.map((st) => st.deps)).toEqual([['a:s2', 'a:s3'], ['b:s1'], ['b:s1']])
    expect(cols.every((c) => !c.error)).toBe(true)
  })
  it('joins every open branch on implicit steps, disabled steps and multiple member boundaries', () => {
    const fork = [
      step('a'),
      step('b'),
      step('c', { dependsOn: ['a'] }),
      step('off', { disable: true }),
    ]
    for (const deps of [undefined, ['off', 'b']]) {
      const [a] = preview(chain, template(...fork, step('join', { dependsOn: deps })))
      expect(a.steps.at(-1)?.deps).toEqual(['a:b', 'a:c'])
    }
    const cols = preview([member('x'), member('y'), member('z', 'y', 'x')], template(...fork))
    expect(cols[2].steps[0].deps).toEqual(['y:b', 'y:c', 'x:b', 'x:c'])
  })
  it('forwards disabled dependencies rather than displaying steps that will never run', () => {
    const t = template(
      step('one'),
      step('off', { disable: true }),
      step('next', { dependsOn: ['one', 'off'] }),
      step('skip', { disable: true }),
    )
    const [a, b] = preview(chain, t)
    expect(a.steps.map((st) => st.key)).toEqual(['a:one', 'a:next'])
    expect(a.steps[1].deps).toEqual(['a:one'])
    expect(b.steps[0].deps).toEqual(['a:next'])
  })
  it('rejects unresolved, duplicate, cyclic and out-of-order member keys', () => {
    const t = template(step('one'))
    expect(preview([member('a', 'missing')], t)[0].error).toBe(L.invalid)
    expect(preview([member('a', 'b'), member('b')], t)[0].error).toBe(L.invalid)
    expect(preview([member('a'), member('a')], t).map((c) => c.error)).toEqual([
      L.duplicate,
      L.duplicate,
    ])
    expect(preview([member(''), member('a:b')], t).map((c) => c.error)).toEqual([
      L.duplicate,
      L.duplicate,
    ])
    expect(preview([member('a', 'b'), member('b', 'a')], t)[0].error).toBe(L.cyclic)
  })
  it('shows missing templates, absent enabled steps and invalid local references', () => {
    expect(preview(chain)[0].error).toBe(L.missing)
    expect(preview(chain, template(step('a', { disable: true })))[0].error).toBe(L.empty)
    expect(preview(chain, template(step('x', { dependsOn: ['y'] })))[0].error).toBe(L.missingStep)
    expect(preview(chain, template(step('x'), step('y', { name: 'x' })))[0].error).toBe(
      L.duplicateStart,
    )
  })
  it('shows only names and types, never the inputs', () => {
    const t = template(step('a', { type: 'sleepStep', config: { note: 'private-data' } }))
    expect(JSON.stringify(preview(chain, t))).not.toContain('private-data')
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
