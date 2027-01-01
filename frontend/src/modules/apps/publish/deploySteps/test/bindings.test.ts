import { afterEach, expect, it, vi } from 'vitest'
import type { FlowTemplateRow, ScheduleInput, ScheduleRecord } from '../../api'
import { effective, graphOK, issue, receipt, sameSteps, schedulable, type Binding } from '../model'
import { sources, validRelease } from '../catalog'

const release = {
  name: '发布示例',
  application: 'demo',
  artifactId: 'pkg',
  configVersionId: 'cfg-1',
  nodeIds: ['n1'],
  maxConcurrentDownloads: 2,
  maxConcurrentInstalls: 1,
  packageFormat: 'generic-tar' as const,
}
const steps = [
  { key: 'first', kind: 'deploy', after: [], release },
  { key: 'gate', kind: 'checkpoint', after: ['first'] },
  { key: 'second', kind: 'deploy', after: ['gate'], release },
] satisfies FlowTemplateRow['spec']['steps']
const template = {
  id: 'demo',
  name: '示例',
  revision: 1,
  createdAt: '',
  spec: { name: '示例', steps },
} satisfies FlowTemplateRow
const ids = (count: number) => Array.from({ length: count }, (_, i) => 'node-' + (i + 1))
const input: ScheduleInput = {
  name: '周检',
  templateId: template.id,
  revision: 1,
  kind: 'weekly',
  timezone: 'Asia/Shanghai',
  localStart: '2091-04-18T07:30',
  missedPolicy: 'skip',
  bindings: { first: { nodeIds: ['n2', 'n1'] } },
}
const record: ScheduleRecord = {
  ...input,
  id: 'plan',
  projectId: 'env',
  templateName: template.name,
  state: 'active',
  nextRunAt: '2028-02-06T10:15:00Z',
  ownerId: 'owner',
  createdAt: '',
  updatedAt: '',
  bindings: { first: { nodeIds: ['n1', 'n2'] } },
}
it('按原步骤键覆盖，其他字段及另一个步骤继承。仅在模板中保留格式和并发', () => {
  const nodes = ids(1000)
  const result = effective(template, {
    first: { nodeIds: nodes, artifactId: 'new' },
    second: { configVersionId: 'cfg-2' },
  })
  expect(result.map((r) => r.release)).toEqual([
    { ...release, nodeIds: nodes, artifactId: 'new' },
    { ...release, configVersionId: 'cfg-2' },
  ])
  expect(effective(template, {}).map((r) => r.release)).toEqual([release, release])
})
it.each([
  { nodeIds: [] },
  { nodeIds: ids(1001) },
  { nodeIds: ['n1', 'n1'] },
  { artifactId: ' ' },
  { configVersionId: '' },
  { packageFormat: 'executable' },
  { maxConcurrentDownloads: 3 },
  { params: {} },
  {},
])('拒绝空值、重复、超限和未声明覆盖 %#', (bad) => {
  expect(() => effective(template, { first: bad as Binding })).toThrow()
})
it('模板发布不保存确认名称，名称和编号按 UTF-8 字节限制', () => {
  const nested = { ...release, confirmEnvironment: '客户生产' }
  expect(issue(nested)).toBeTruthy()
  expect(issue({ ...release, name: '汉'.repeat(53) + 'a' })).toBeUndefined()
  expect(issue({ ...release, name: '汉'.repeat(54) })).toBeTruthy()
  expect(issue({ ...release, artifactId: 'x'.repeat(129) })).toBeTruthy()
  expect(issue({ ...release, configVersionId: '汉'.repeat(43) })).toBeTruthy()
  expect(issue({ ...release, nodeIds: ['x'.repeat(129)] })).toBeTruthy()
})
it('发布名称和配置版本选填（R-10），留空的模板步骤也能进入定时', () => {
  expect(issue({ ...release, name: '', configVersionId: '' })).toBeUndefined()
  const loose = {
    ...template,
    spec: {
      name: '示例',
      steps: steps.map((s) =>
        s.release ? { ...s, release: { ...release, name: '', configVersionId: '' } } : s,
      ),
    },
  }
  expect(effective(loose, {}).map((r) => r.release.configVersionId)).toEqual(['', ''])
})
it.each(['missing', 'gate'])('非部署步骤 %s 不接受绑定', (key) => {
  expect(() => effective(template, { [key]: { artifactId: 'new' } })).toThrow()
})
it.each(['change', 'wait_acceptance', 'unknown'])('含 %s 的模板不进入定时', (kind) => {
  expect(
    schedulable({
      ...template,
      spec: {
        name: '',
        steps: [
          ...steps,
          {
            key: 'other',
            kind: kind as FlowTemplateRow['spec']['steps'][number]['kind'],
            after: [],
          },
        ],
      },
    }),
  ).toBe(false)
})
it.each([
  ['first', 'gate'],
  ['end', 'lost'],
  ['end', 'end'],
])('拒绝重复、缺失和自引用 %s', (key, dep) => {
  expect(graphOK([...steps, { key, kind: 'checkpoint', after: [dep] }])).toBe(false)
})
it('相同修订的依赖和固定值都须读回一致', () => {
  expect(sameSteps(steps, steps)).toBe(true)
  const gate = { key: 'gate', kind: 'checkpoint' as const, after: [] }
  expect(sameSteps([gate], [{ ...gate, release }])).toBe(false)
  for (const patch of [
    { after: ['other'] },
    { release: { ...release, nodeIds: ['n2'] } },
    { release: { ...release, configVersionId: 'cfg-2' } },
  ])
    expect(sameSteps(steps, [{ ...steps[0], ...patch }, ...steps.slice(1)])).toBe(false)
})
it('同号、同环境、同修订、同绑定，允许服务端将节点排序', () => {
  expect(receipt('env', input, record, record.id)).toBe(true)
  for (const patch of [
    { id: 'no' },
    { projectId: 'other' },
    { revision: 2 },
    { templateId: 'other' },
    { bindings: {} },
  ])
    expect(receipt('env', input, { ...record, ...patch }, record.id)).toBe(false)
})

afterEach(() => vi.unstubAllGlobals())
it.each(['ok', 'foreign', 'wrongVersion', 'disabled', 'lost'])(
  '重取候选，旧版本配置使用 versionId，缓存不含正文 %s',
  async (mode) => {
    const config = {
      id: 'cfg',
      name: 'options',
      version: 1,
      versionId: 'cfg-1',
      content: 'private-marker',
    }
    vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
      expect(init.method).toBe('GET')
      const u = new URL(url, 'http://test')
      const path = u.pathname.split('/').pop()!
      const items = {
        applications: [{ id: 'demo', name: '示例', disabled: mode === 'lost' }],
        nodes: [
          {
            projectId: mode === 'foreign' ? 'wrong' : 'env',
            id: 'n1',
            name: 'node',
            disabledAt: mode === 'disabled' ? 'now' : null,
          },
        ],
        files: [
          { ...config, version: 2, versionId: 'cfg-2' },
          { ...config, versionId: mode === 'wrongVersion' ? 'wrong' : 'cfg-1' },
          { ...config, application: 'other', id: 'prod', versionId: 'foreign-config' },
        ],
        artifacts: [
          {
            id: 'pkg',
            name: 'package',
            version: '1',
            filename: 'demo',
            size: 3,
            sha256: 'a'.repeat(64),
          },
        ],
      }[path]
      return Response.json({ items })
    })
    const signal = new AbortController().signal
    if (mode === 'foreign') return expect(sources('env', signal)).rejects.toThrow()
    const selected = await sources('env', signal)
    expect(JSON.stringify(selected)).not.toContain('private-marker')
    expect(validRelease(release, selected)).toBe(mode === 'ok')
  },
)
