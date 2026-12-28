import type { DeployStepType } from '@/api/schema'
import { expect, it } from 'vitest'
import type { TemplateStep } from '../../api'
import { accountIssue, changes, editPassword, forWrite } from '../accounts'
import { hostIssues } from '../validate'

const user = { hosts: ['host-one'], execUser: 'runner', userName: 'user' }
const step: TemplateStep = {
  type: 'addUser',
  key: 'one',
  name: '创建用户',
  config: { ...user, passwordSet: true },
}
const descriptors = (noKey = false) =>
  ['addUser', 'updateUser'].map((type): DeployStepType => ({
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
it('新值仅在提交时解引用，不进入幂等比较', () => {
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
  expect(editPassword(config, '')).toEqual(step.config)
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
