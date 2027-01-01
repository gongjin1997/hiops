import { describe, expect, it } from 'vitest'
import type { RunGroupMember } from '../api'
import {
  deploymentGraph,
  executionGraph,
  nextMemberKey,
  removeMember,
  renameMember,
} from '../groupGraph'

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

describe('run group diagram', () => {
  it('按服务端给出的真实依赖画图，不显示配置正文', () => {
    const cols = deploymentGraph({
      revision: 'r',
      parameters: [],
      parameterMembers: {},
      members: chain.map((m) => ({
        ...m,
        templateName: 'Service',
        templateVersion: '1.2',
        templateRevision: 'rev',
      })),
      steps: [
        {
          key: 'a:x',
          name: 'prepare',
          type: 'startStep',
          disable: false,
          config: { note: 'private-data' },
        },
        { key: 'a:y', name: 'check', type: 'startStep', disable: false },
        {
          key: 'b:x',
          name: 'publish',
          type: 'startStep',
          disable: false,
          dependsOn: ['a:x', 'a:y'],
        },
      ],
    })
    expect(cols[0].source).toBe('Service · 1.2 · rev')
    expect(cols[1].steps[0].deps).toEqual(['a:x', 'a:y'])
    expect(JSON.stringify(cols)).not.toContain('private-data')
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
