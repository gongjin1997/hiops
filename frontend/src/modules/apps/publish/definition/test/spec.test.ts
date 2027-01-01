import { describe, it, expect } from 'vitest'
import sample from '../../../../../../../docs/examples/foundation.yaml?raw'
import { parseDefinition, definitionText } from '../spec'
import L from '../messages.json'

const spec = {
  name: '演练',
  steps: [
    {
      key: 'db',
      kind: 'foundation' as const,
      foundation: {
        template: 'PostgreSQL 单机',
        version: '16.16',
        action: 'reuse' as const,
        instance: 'orders',
      },
    },
  ],
}
describe('可携带的编排定义', () => {
  it('仓库示例能往返 YAML、JSON 和表单，不丢字符串版本及端口', () => {
    const v = parseDefinition(sample)
    expect(v.steps[0].foundation).toMatchObject({
      version: '16.16',
      parameters: { PG_PORT: '15432' },
    })
    expect(v.steps[2].after).toEqual(['db', 'cache'])
    for (const format of ['yaml', 'json'] as const)
      expect(parseDefinition(definitionText(v, format))).toEqual(v)
  })
  it('校验固定修订名称、复用声明与常规发布', () => {
    expect(() => parseDefinition(definitionText(spec), '另一份')).toThrow(L.fixed)
    const deploy = {
      key: 'deploy',
      kind: 'deploy',
      after: ['db'],
      release: { application: 'order', artifactId: 'art', nodeIds: ['node'] },
    }
    expect(
      parseDefinition(JSON.stringify({ ...spec, steps: [...spec.steps, deploy] }), '演练').steps[1],
    ).toEqual(deploy)
    expect(() =>
      parseDefinition(
        JSON.stringify({
          ...spec,
          steps: [{ ...deploy, after: [], release: { ...deploy.release, application: 1 } }],
        }),
      ),
    ).toThrow()
  })
  it.each([
    'name: abc\nname: def\nsteps: []',
    '---\nname: valid\n---\nname: bad',
    'name: abc\nsteps: [&step {key: a, kind: checkpoint}, *step]',
    'name: abc\nsteps: [{key: a, kind: checkpoint, after: [a]}]',
    'name: abc\nsteps: [{key: a, kind: checkpoint, release: null}]',
    'name: abc\nsteps: [{key: a, kind: checkpoint, extra: false}]',
    'name: abc\nsteps: [null]',
    'name: abc\nsteps: [{key: a, kind: checkpoint, after: xyz}]',
    'name: abc\nsteps: [{key: a, kind: unknown}]',
    JSON.stringify({ ...spec, digest: 'irrelevant' }),
    JSON.stringify(spec).replace('"16.16"', '16.16'),
    JSON.stringify(spec).replace('"orders"', '"orders","parameters":{"PORT":"9900"}'),
    JSON.stringify(spec).replace('"reuse"', '"existing"'),
    JSON.stringify(spec).replace('"reuse"', '"reuse","extra":true'),
    JSON.stringify(spec).replace('"reuse"', '"reuse","__proto__":{}'),
  ])('拒绝错误或含有额外指令的输入 %#', (raw) => expect(() => parseDefinition(raw)).toThrow())
})
