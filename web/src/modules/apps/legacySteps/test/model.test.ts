import { expect, it } from 'vitest'
import type { DeployTemplate, TemplateStep } from '../../api'
import { ApiError } from '@/lib/request/errors'
import { unavailable } from '../../hostOperations/validate'
import { readHostSteps } from '../../hostOperations/accounts'
import { parseTemplate } from '../../versions/importVersion/parse'
import { blocked, checkRemoval, legacyFailure, oldKeys, removal, removalIssues } from '../model'
import M from '../messages.json'

const old: TemplateStep = { key: 'old', name: '旧操作', type: 'delUser', legacyCustom: true }
const valid: TemplateStep = { key: 'wait', name: '等待', type: 'sleepStep', config: { seconds: 3 } }
const row = (steps: TemplateStep[]): DeployTemplate => ({
  id: 'source',
  version: '1.0',
  revision: 'source-revision',
  name: '原模板',
  parameters: [],
  steps,
  readOnly: false,
})
const source = row([old, valid])

it('显式移除带原步骤标识、原版和原修订，未处置者不能移除', () => {
  expect(removal(source, [valid], ['old'])).toEqual({
    baseRevision: source.revision,
    baseVersion: source.version,
    removedLegacyStepKeys: ['old'],
  })
  expect(() => removal(source, [valid], [])).toThrow(M.blocked)
  expect(() => removal(source, [old], [old.key])).toThrow(M.blocked)
  expect(removal(row([valid]), [valid], [])).toBeUndefined()
})
it.each(['', ' ', ' step', 'old\n', 'wait'])('禁止空缺或歧义标识 %#', (key) => {
  expect(oldKeys([{ ...old, key }, valid])).toBeUndefined()
  expect(() => removal(row([{ ...old, key }, valid]), [valid], [key])).toThrow(M.missing)
})
it('只接受全量原标识，顺序和禁用状态不能代替显式决定', () => {
  const second = { ...old, key: 'another', disable: true }
  const both = row([old, valid, second])
  expect(() => removal(both, [valid], ['old'])).toThrow()
  expect(() => removal(both, [second, valid, old], ['old', 'another'])).toThrow()
  expect(() => removal(both, [valid], ['old', 'old'])).toThrow()
  expect(removal(both, [valid], ['old', 'another'])?.removedLegacyStepKeys).toEqual([
    'old',
    'another',
  ])
})
it('替换要求显式不同标识，拒绝旧依赖和删标记', () => {
  for (const key of ['old', '', 'wait']) {
    expect(
      removalIssues(source, [{ ...old, key, legacyCustom: undefined }, valid], ['old'])[0].field,
    ).toBe('steps[0].key')
  }
  expect(removalIssues(source, [{ ...valid, dependsOn: ['old'] }], ['old'])[0].field).toBe(
    'steps[0].dependsOn',
  )
  expect(() => removal(source, [{ ...old, legacyCustom: undefined }, valid], [])).toThrow()
  expect(removalIssues(source, [{ ...valid, key: 'fresh' }, valid], ['old'])).toEqual([])
})
it('自定义内容仅用安全元数据展示，不可通过导入复制或展开', () => {
  const doc = readHostSteps(row([{ ...old, config: { private: 'not-visible' } }, valid]))
  expect(doc.steps[0].config).toBeUndefined()
  expect(doc.steps[0].legacyCustom).toBe(true)
  expect(doc.steps[1]).toEqual(valid)
  expect(() => parseTemplate(JSON.stringify(doc))).toThrow()
})
it('校验写回的处置结果', () => {
  const disposition = removal(source, [valid], ['old'])
  expect(() => checkRemoval(source, [valid], disposition)).toThrow(M.response)
  expect(() => checkRemoval(row([{ ...valid, key: 'other' }]), [valid], disposition)).toThrow(
    M.response,
  )
  expect(checkRemoval(row([valid]), [valid], disposition).steps).toEqual([valid])
})
it('旧步骤拒绝使用原始位置，不跳到移位后的普通步骤', () => {
  const error = new ApiError(422, 'rejected', '', { field: 'steps[0].type' })
  const result = legacyFailure(error, source.steps) as ApiError
  expect(result.message).toContain('old')
  expect(result.fieldErrors[0].field).toBe('steps')
  expect(legacyFailure(error, [valid])).toBe(error)
})
it.each(['', 'common', 'unknown', 'fileOps', 'userOps'])(
  '非法禁用项不能由有效步骤掩盖 %#',
  (type) => {
    const mixed = [valid, { ...valid, type, disable: true }]
    expect(blocked(mixed)).toBe(true)
    expect(unavailable(mixed)).toBe(true)
  },
)
it('自定义禁用项仍拒绝，合法禁用可跳过，零已启用项仍拒绝', () => {
  const disabled = { ...old, disable: true }
  const permitted = { ...disabled, legacyCustom: undefined }
  expect(blocked([valid, disabled])).toBe(true)
  expect(unavailable([valid, disabled])).toBe(true)
  expect(blocked([valid, permitted])).toBe(false)
  expect(unavailable([valid, permitted])).toBe(false)
  expect(blocked([permitted])).toBe(true)
  expect(blocked([])).toBe(true)
})
