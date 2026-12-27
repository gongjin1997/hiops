import { expect, it } from 'vitest'
import { ApiError } from '@/lib/request/errors'
import type { StepTypeDescriptor, TemplateStep } from '../../api'
import { parseTemplate } from '../../versions/importVersion/parse'
import { accountIssue, changes, editPassword, forWrite, readHostSteps } from '../accounts'
import { hostIssues } from '../validate'
import { hostError } from '../errors'

const user = { hosts: ['host-one'], execUser: 'runner', userName: 'user' }
const step: TemplateStep = {
  type: 'addUser',
  key: 'one',
  name: '创建用户',
  config: { ...user, passwordSet: true },
}
const descriptors = (noKey = false) =>
  ['addUser', 'updateUser'].map((type): StepTypeDescriptor => ({
    type,
    category: 'host',
    targetsHosts: true,
    displayName: type,
    available: !noKey || type !== 'addUser',
    requires: ['host_channel', 'registered_script'],
    inputFields: [
      { key: 'hosts', type: 'hosts', required: true },
      { key: 'execUser', type: 'string', required: true },
      { key: 'userName', type: 'string', required: true },
      { key: 'groupName', type: 'string', required: false },
      {
        key: 'password',
        type: 'password',
        required: type === 'addUser',
        unavailableReason: noKey ? '无密钥' : undefined,
      },
    ],
  }))
const issue = (st: TemplateStep, component = false, noKey = false) =>
  hostIssues([st], [], descriptors(noKey), [step], component)
const change = (patch: object) => ({ ...step, config: { ...step.config, ...patch } })
const raw = () => crypto.randomUUID().replaceAll('-', '')

it.each(['root', 'RoOt', '0user', 'a'.repeat(33), '.user', 'x:y', 'a b'])(
  '拒绝无效名称 %#',
  (value) => {
    expect(accountIssue('userName', value, true)).toBeTruthy()
    expect(accountIssue('groupName', value, true)).toBeTruthy()
  },
)
it.each(['_a', 'X.y-0', 'a'.repeat(32)])('有效名称 %#', (value) => {
  expect(accountIssue('userName', value, true)).toBeUndefined()
})
it.each(['0', '00', '-1', '+1', '1.5', '65536', 6])('拒绝非十进制文本或越界组编号 %#', (value) => {
  expect(accountIssue('gid', value, false)).toBeTruthy()
})
it.each(['', '1', '65535'])('可选组编号 %#', (value) => {
  expect(accountIssue('gid', value, false)).toBeUndefined()
})
it('仅同一来源允许保留标记，复制、变更身份或跨主机拒绝', () => {
  expect(issue(step)).toEqual([])
  expect(hostIssues([step], [], descriptors())).toHaveLength(1)
  for (const next of [
    { ...step, key: 'two' },
    { ...step, type: 'updateUser' },
    change({ userName: 'other' }),
    change({ hosts: ['other'] }),
    change({ execUser: 'another' }),
  ])
    expect(issue(next)[0].field).toBe('steps[0].config.password')
  expect(forWrite({ steps: [step] }).steps[0].config).toEqual(step.config)
})
it('新值仅在提交时解引用，不进入幂等比较或错误', () => {
  const v = raw()
  const config = editPassword(step.config!, v)
  const st = { ...step, config }
  const draft = { steps: [st] }
  expect(issue(st)).toEqual([])
  expect(JSON.stringify(draft).includes(v)).toBe(false)
  expect(JSON.stringify(changes([st])).includes(v)).toBe(false)
  expect(changes([st])).not.toEqual(changes([{ ...st, config: editPassword(config, raw()) }]))
  const wire = forWrite(draft).steps[0].config!
  expect(wire.password === v && !('passwordSet' in wire)).toBe(true)
  const error = new ApiError(422, v, v, {
    fields: [
      { field: 'steps[0].config.password', message: v },
      { field: 'steps[0].config.' + v, message: v },
      { field: v, message: v },
    ],
  })
  const safe = hostError(error, [st]) as ApiError
  expect(safe.fieldErrors[0].field).toBe('steps[0].config.password')
  expect(JSON.stringify(safe).includes(v) || safe.message.includes(v)).toBe(false)
  expect(editPassword(config, '')).toEqual(step.config)
})
it('旧明文和掩码不回显，不随未编辑的步骤提交', () => {
  const old = change({ password: raw() })
  const result = readHostSteps({ steps: [old] }).steps[0]
  expect(result.config?.password === undefined && result.config?.passwordSet === undefined).toBe(
    true,
  )
  expect(issue(result)[0].field).toBe('steps[0].config.password')
  expect(issue({ ...result, config: editPassword(result.config!, raw()) })).toEqual([])
})
it('禁用写入口令时允许单独改组，组件无密码步骤', () => {
  const updated = { ...step, type: 'updateUser', config: { ...user, groupName: 'appops' } }
  const replacement = { ...step, config: editPassword(user, raw()) }
  expect(issue(step, true)).toHaveLength(1)
  expect(issue(step, false, true)).toHaveLength(1)
  expect(issue(replacement, false, true)).toHaveLength(1)
  expect(issue(replacement, true)).toHaveLength(1)
  expect(issue(updated, false, true)).toEqual([])
  expect(issue(updated, true)).toEqual([])
  expect(issue({ ...updated, config: user })).toHaveLength(1)
  expect(issue({ ...updated, config: editPassword(user, raw()) })).toEqual([])
})
it('旧格式和新格式导入均不能从文件继承标记或口令', () => {
  for (const cfg of [{ password: raw() }, { passwordSet: true }]) {
    for (const row of [
      { stepType: 'addUser', ...cfg },
      { type: 'updateUser', config: cfg },
    ]) {
      expect(() => parseTemplate(JSON.stringify({ steps: [row] }))).toThrow()
    }
  }
})
