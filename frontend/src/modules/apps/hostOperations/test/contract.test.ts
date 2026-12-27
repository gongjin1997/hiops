import { describe, expect, it } from 'vitest'
import { ApiError } from '@/lib/request/errors'
import type { StepTypeDescriptor, TemplateParam, TemplateStep } from '../../api'
import { declaredFields, remainingIssues } from '../../stepInputs'
import { fixPath, initialConfig, unique } from '../declarations'
import { cellIssue, fileIssues, pathIssue } from '../files'
import { hostIssues, unavailable } from '../validate'
import { hostError } from '../errors'
import { readHostSteps } from '../accounts'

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
const copy: StepTypeDescriptor = registry[0]
const row = { srcPath: '/srv/in', destPath: '/srv/out' }
const step: TemplateStep = {
  type: 'copyFile',
  key: 'one',
  name: '复制',
  config: { hosts: ['node'], execUser: 'runner', fileParams: [row] },
}
const params: TemplateParam[] = [
  { key: 'dir', type: 'string' },
  { key: 'hidden', sensitive: true },
  { key: 'node', type: 'host' },
]

describe('按明确的登记和字段声明开放属性', () => {
  it.each(registry)('$type 可编排，缺通道仍可保存，不能发起', (d) => {
    expect(declaredFields(d)).toEqual(d.inputFields)
    const waiting = {
      ...d,
      available: false,
      unavailableReason: '缺少登记',
      fixPath: '/console/env/main/ops/scripts',
    }
    expect(declaredFields(waiting)).toEqual(d.inputFields)
    expect(fixPath('main', waiting)).toBe(waiting.fixPath)
    expect(fixPath('lab', waiting)).toBeUndefined()
    expect(unavailable([{ ...step, type: d.type }], [waiting])).toBe(true)
    expect(declaredFields({ ...d, deprecated: true })).toBeUndefined()
    expect(declaredFields({ ...d, inputFields: d.inputFields.slice(0, -1) })).toBeUndefined()
    expect(unique([d, d], d.type)).toBeUndefined()
  })
  it.each(['common', 'fileOps', 'userOps', 'copyFiles', 'xcopyFile'])(
    '%s 不按名称猜测类型',
    (type) => {
      expect(declaredFields({ ...copy, type })).toBeUndefined()
    },
  )
  it.each([
    { category: 'other' },
    { targetsHosts: false },
    { available: undefined },
    { requires: ['host_channel'] },
    { inputFields: fields('hosts execUser fileParams') },
    {
      inputFields: [
        ...fields('hosts execUser'),
        { key: 'fileParams', type: 'array', required: true, fields: fields('srcPath srcPath') },
      ],
    },
  ])('契约漂移 %#', (patch) => {
    const broken = { ...copy, ...patch }
    expect(declaredFields(broken)).toBeUndefined()
    expect(hostIssues([step], [], [broken])[0].field).toBe('steps[0].type')
    expect(unavailable([step], [broken])).toBe(true)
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
  it.each([{ retryCount: 1 }, { onFailure: 'continue' }, { failureTolerancePercent: 5 }])(
    '拒绝自动重试和部分成功 %#',
    (policy) => {
      expect(hostIssues([{ ...step, policy }], [], registry)[0].field).toBe(
        'steps[0].policy.retryCount',
      )
    },
  )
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

describe('兼容旧版和定位', () => {
  it('扁平记录归一且不混用两种结构', () => {
    const raw = { stepType: step.type, stepName: step.name, key: 'one', ...step.config }
    const read = (x: unknown) => readHostSteps({ steps: [x as TemplateStep] }).steps[0]
    expect(read(raw)).toEqual(step)
    expect(() => read({ ...raw, config: {} })).toThrow()
    expect(raw).not.toHaveProperty('config')
  })
  it('422 位置随步骤及文件移动，同一行只清除已改字段', () => {
    const field = 'steps[0].fileParams[1].destPath'
    const other = { ...row }
    const pair = (fileParams: unknown[]) => ({ ...step, config: { ...step.config, fileParams } })
    const old = pair([row, other])
    const err = hostError(
      new ApiError(422, 'hidden', '', { fields: [{ field, message: 'hidden' }] }),
      [old],
    ) as ApiError
    expect(JSON.stringify(err)).not.toContain('hidden')
    const left = (next: TemplateStep[]) => remainingIssues(err.fieldErrors, [old], next)
    expect(left([step, old])[0].field).toBe('steps[1].config.fileParams[1].destPath')
    expect(left([pair([other])])[0].field).toBe('steps[0].config.fileParams[0].destPath')
    expect(left([pair([row, { ...other, srcPath: '/srv/new' }])])).toHaveLength(1)
    expect(left([pair([row, { ...other, destPath: '/srv/new' }])])).toEqual([])
    expect(left([pair([row])])).toEqual([])
  })
  it.each(['fileOps', 'userOps', '', 'unknownStep'])('停用或未接入的入口保留原数据 %#', (type) => {
    const source = { ...step, type }
    expect(hostIssues([source], [], registry)[0].field).toBe('steps[0].type')
    expect(unavailable([source], registry)).toBe(true)
    expect(source.config).toEqual(step.config)
  })
})
