import type { StepPolicy, TemplateParam } from '@/api/schema'
import { describe, expect, it } from 'vitest'
import type { TemplateStep } from '../../api'
import { remainingIssues } from '../../stepInputs'
import { fixPath, initialConfig } from '../declarations'
import { cellIssue, fileIssues, pathIssue } from '../files'
import { hostIssues, stepBlocked } from '../validate'

const fields = (keys: string) =>
  keys.split(' ').map((key) => ({
    key: key.replace('?', ''),
    required: !key.endsWith('?'),
    type: key === 'hosts' ? 'hosts' : key.startsWith('password') ? 'password' : 'string',
  }))
const options: [string, string][] = [
  ['copyFile', 'srcPath destPath'],
  ['deleteFile', 'filePath'],
  ['sedProfile', 'filePath oldStr newStr'],
  ['uncompress', 'filePath destPath'],
  ['updatePermissions', 'filePath mode? owner?'],
  ['addGroup', 'groupName gid?'],
  ['delGroup', 'groupName'],
  ['addUser', 'userName password groupName?'],
  ['delUser', 'userName'],
  ['updateUser', 'userName groupName? password?'],
]
const registry = options.map(([type, spec], i) => ({
  type,
  displayName: type,
  targetsHosts: true,
  category: 'host',
  available: true,
  requires: ['registered_script', 'host_channel'],
  inputFields: [
    ...fields('hosts execUser'),
    ...(i < 5
      ? [{ key: 'fileParams', type: 'array', required: true, fields: fields(spec) }]
      : fields(spec)),
  ],
}))
const row = { srcPath: '/srv/in', destPath: '/srv/out' }
const step: TemplateStep = {
  type: 'copyFile',
  key: 'one',
  name: '复制',
  config: { hosts: ['node'], execUser: 'runner', fileParams: [row] },
}
const params: TemplateParam[] = [
  { key: 'dir', type: 'string' },
  { key: 'hidden', type: 'string', sensitive: true },
  { key: 'node', type: 'host' },
]

describe('步骤能不能用只看服务端的步骤库', () => {
  it.each(registry)('$type 缺执行条件时仍可编排保存，提示原因和去处', (d) => {
    const waiting = {
      ...d,
      available: false,
      unavailableReason: '缺少登记',
      fixPath: '/console/env/main/ops/scripts',
    }
    const own = { ...step, type: d.type }
    expect(fixPath(waiting)).toBe(waiting.fixPath)
    expect(fixPath(d)).toBeUndefined()
    expect(stepBlocked(own, [waiting])).toBe('缺少登记')
    expect(stepBlocked(own, [d])).toBeUndefined()
    expect(stepBlocked({ ...own, disable: true }, [waiting])).toBeUndefined()
  })
  it.each(['fileOps', '', 'unknownStep'])('步骤库里没有的类型不能保存 %#', (type) => {
    const own = { ...step, type }
    expect(hostIssues([own], [], registry)[0].field).toBe('steps[0].type')
    expect(stepBlocked(own, registry)).toBeTruthy()
  })
  it('按原模板参数或明确的主机数组提交', () => {
    expect(hostIssues([step], [], registry)).toEqual([])
    const via = (hosts: unknown) =>
      hostIssues([{ ...step, config: { ...step.config, hosts } }], params, registry)
    expect(via('${node}')).toEqual([])
    for (const val of ['node', '${dir}', '${unknown}', [], [''], ['${node}']])
      expect(via(val)[0].field).toBe('steps[0].config.hosts')
  })
})

describe('单次执行策略', () => {
  it.each([undefined, 1, 300, 9999])('允许缺省及有效超时 %#', (timeoutSeconds) => {
    expect(hostIssues([{ ...step, policy: { timeoutSeconds } }], [], registry)).toEqual([])
  })
  it.each([0, 0.5, 1.5, 10000])('拒绝非法秒数 %#', (timeoutSeconds) => {
    expect(hostIssues([{ ...step, policy: { timeoutSeconds } }], [], registry)[0].field).toBe(
      'steps[0].policy.timeoutSeconds',
    )
  })
  it.each<StepPolicy>([
    { retryCount: 1 },
    { onFailure: 'continue' },
    { failureTolerancePercent: 5 },
  ])('拒绝自动重试和部分成功 %#', (policy) => {
    expect(hostIssues([{ ...step, policy }], [], registry)[0].field).toBe(
      'steps[0].policy.retryCount',
    )
  })
})

describe('文件行', () => {
  it.each([
    '/',
    '/bin',
    '/boot',
    '/dev',
    '/etc',
    '/lib',
    '/lib64',
    '/proc',
    '/root',
    '/run',
    '/sbin',
    '/sys',
    '/usr',
    '/var',
  ])('清理后保护 %s 本身', (dir) => {
    for (const path of [dir, '/' + dir + '//./']) {
      expect(pathIssue(path, params, true)).toBeTruthy()
      expect(pathIssue(path, params, false)).toBeUndefined()
    }
    expect(pathIssue(dir + '/child', params, true)).toBeUndefined()
  })
  it.each([
    '../a',
    './a',
    'file',
    '/a/../b',
    '/a\nb',
    '/etc\u0000',
    '/a/\u007f',
    '${hidden}',
    '${node}/a',
    '/${missing}',
    '/${dir',
    '/${}',
    '/a' + '文'.repeat(170) + 'a',
  ])('拒绝越界路径 %#', (v) => {
    expect(pathIssue(v, params, true)).toBeTruthy()
  })
  it.each(['/a' + '文'.repeat(170), '${dir}/ok', '/srv/${node}/logs'])('有效路径 %#', (v) => {
    expect(pathIssue(v, params, true)).toBeUndefined()
  })
  it('保留显式空替换，缺字段拒绝', () => {
    expect(initialConfig('sedProfile')).toEqual({ fileParams: [{ newStr: '' }] })
    const values = { filePath: '/srv/demo', oldStr: 'a' }
    const check = (v: object) => fileIssues('sedProfile', [v], fields('filePath oldStr newStr'), [])
    expect(check({ ...values, newStr: '' })).toEqual([])
    expect(check(values)[0].path).toBe('fileParams[0].newStr')
  })
  it('1 到 100 行，必填和扩展字段按行拒绝', () => {
    const check = (v: unknown[]) => fileIssues('copyFile', v, fields('srcPath destPath'), [])
    expect(check([])).toHaveLength(1)
    expect(check(Array(100).fill(row))).toEqual([])
    expect(check(Array(101).fill(row))).toHaveLength(1)
    expect(check([row, { srcPath: row.srcPath }])[0].path).toBe('fileParams[1].destPath')
    expect(check([{ ...row, other: true }])[0].path).toBe('fileParams[0]')
  })
  it('八进制保持文本，属主和权限至少一项', () => {
    const check = (r: object) =>
      fileIssues(
        'updatePermissions',
        [{ filePath: '/srv/out', ...r }],
        fields('filePath mode? owner?'),
        [],
      )
    for (const r of [{ mode: '0640' }, { mode: '755' }, { owner: 'demo:group' }])
      expect(check(r)).toEqual([])
    for (const r of [
      {},
      { mode: '888' },
      { mode: 640 },
      { owner: 'demo:Root' },
      { owner: 'demo:' },
    ])
      expect(check(r)).toHaveLength(1)
    expect(cellIssue('uncompress', 'filePath', '/etc', true, [])).toBeUndefined()
    expect(cellIssue('uncompress', 'destPath', '/etc', true, [])).toBeTruthy()
  })
})

it('报错跟着步骤走，改了哪项只去掉哪项的', () => {
  const pair = (fileParams: unknown[]) => ({ ...step, config: { ...step.config, fileParams } })
  const other = { ...row }
  const old = pair([row, other])
  const errors = [{ field: 'steps[0].config.fileParams[1].destPath', message: '不能写到这里' }]
  const left = (next: TemplateStep[]) => remainingIssues(errors, [old], next)
  expect(left([step, old])[0].field).toBe('steps[1].config.fileParams[1].destPath')
  expect(left([pair([row, { ...other, srcPath: '/srv/new' }])])).toEqual(errors)
  expect(left([pair([row, { ...other, destPath: '/srv/new' }])])).toEqual([])
  // 行数变了，行号对不上，整张表的错误都去掉
  expect(left([pair([other])])).toEqual([])
  expect(left([{ ...old, type: 'uncompress' }])).toEqual([])
  expect(left([])).toEqual([])
})
