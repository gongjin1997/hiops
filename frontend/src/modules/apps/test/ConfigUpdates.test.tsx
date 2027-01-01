// 部署模板和组件里的“更新配置”步骤。
import type { DeployStepType, TemplateParam } from '@/api/schema'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { list, mountEnv, refuse } from '@/testing/env'
import { findOption, queryOption } from '@/testing/select'
import type { TemplateStep } from '../api'
import { Component } from '../routes'
import M from '../stepMessages.json'
import { invalidPolicy, remainingIssues, scalarParams } from '../stepInputs'

const type: DeployStepType = {
  type: 'updateConfig',
  displayName: '更新配置',
  category: 'config',
  targetsHosts: false,
  available: true,
  inputFields: [{ key: 'configs', required: true, type: 'configUpdates' }],
}
const item = (id: string, more: object = {}) => ({
  id,
  key: 'key.' + id,
  value: '旧值',
  sensitive: false,
  description: '',
  labelId: 'l1',
  labelName: '数据库',
  revision: 1,
  updatedBy: '',
  updatedAt: '',
  ...more,
})
const flag: TemplateParam = { key: 'flag', label: '开关', type: 'bool' }
const params: TemplateParam[] = [
  flag,
  { key: 'private', label: '口令', type: 'string', sensitive: true },
  { key: 'nodes', label: '主机', type: 'host' },
]
const row = (id: string, value: string) => ({ itemId: id, key: 'key.' + id, value })
const step = (...configs: object[]): TemplateStep => ({
  key: 'one',
  name: '第一步',
  type: type.type,
  config: { configs },
})
const ACCESS = [
  'deploy.template:read',
  'deploy.template:write',
  'config.item:read',
  'config.item:write',
]
const open = async (first: TemplateStep, perms = ACCESS) => {
  const template = {
    id: 't',
    name: '配置模板',
    version: 'v1',
    revision: 'r1',
    parameters: params,
    steps: [first],
  }
  const page = mountEnv({
    page: Component,
    at: 'apps/templates/t/edit?tab=steps',
    perms,
    routes: {
      '/deploy/templates/t': template,
      '/deploy/templates/t/versions': {
        templateId: 't',
        currentVersion: 'v1',
        revision: 'r1',
        items: [{ version: 'v1', revision: 'r1', current: true }],
      },
      '/deploy/step-types': list([type]),
      '/config-center/items': list([item('a'), item('b')]),
      'PUT /deploy/templates/t': template,
    },
  })
  await screen.findByDisplayValue('配置模板')
  fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
  return page
}
const press = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const cell = (n: number, name: string) => screen.findByLabelText(`${M.configRow} ${n} ${name}`)
const save = async () => {
  await press('保存模板')
  await press('确认保存')
}

it('选配置项、填新值后整批保存；已经选过的不能再选', async () => {
  const page = await open(step(row('a', '新值')))
  await press(M.addRow)
  fireEvent.mouseDown(await cell(2, M.configItem))
  expect((await findOption('key.a')).getAttribute('aria-disabled')).toBe('true')
  expect(page.lastQuery('/config-center/items')).toMatchObject({ sensitive: 'false', page: '1' })
  fireEvent.click(queryOption('key.b')!)
  fireEvent.change(await cell(2, M.configValue), { target: { value: '第二个' } })
  await save()
  await waitFor(() => expect(page.writes()).toHaveLength(1))
  expect(page.writes()[0].body.steps[0].config).toEqual({
    configs: [row('a', '新值'), row('b', '第二个')],
  })
})

it('只能引用普通文本和开关参数，引用时换掉整个值', async () => {
  await open(step(row('a', '旧草稿')))
  fireEvent.mouseDown(await cell(1, M.configRef))
  await screen.findByRole('option', { name: '开关' })
  expect(screen.getAllByRole('option')).toHaveLength(1)
  fireEvent.click(screen.getByRole('option', { name: '开关' }))
  expect((await cell(1, M.configValue)).textContent).toBe('${flag}')
})

it('服务端说的错误标在那一行，改了那一格才消掉', async () => {
  const page = await open(step(row('a', '一'), row('b', '')))
  page.answer(
    'PUT /deploy/templates/t',
    refuse(422, '', {
      'steps[0].config.configs[0].itemId': '配置项已删除',
      'steps[0].config.configs[1].value': '请填写新值',
    }),
  )
  await save()
  const second = within(await screen.findByRole('group', { name: M.configRow + ' 2' }))
  await second.findByText('请填写新值')
  fireEvent.change(await cell(2, M.configValue), { target: { value: '二' } })
  await waitFor(() => expect(second.queryByText('请填写新值')).toBeNull())
  const first = within(screen.getByRole('group', { name: M.configRow + ' 1' }))
  expect(first.getByText('配置项已删除')).toBeTruthy()
})

it.each(['config.item:read', 'config.item:write'])('没有 %s 时这一步只能看', async (missing) => {
  const page = await open(
    step(row('a', '一')),
    ACCESS.filter((p) => p !== missing),
  )
  await screen.findByText(M.configDenied)
  expect((await cell(1, M.configValue)).hasAttribute('disabled')).toBe(true)
  expect(screen.queryByRole('button', { name: M.addRow })).toBeNull()
  expect(page.reads('/config-center/items')).toBe(0)
})

it('可引用的参数、执行策略和行错误的归属', () => {
  expect(scalarParams(params)).toEqual([flag])
  expect(scalarParams([flag, { ...flag, sensitive: true }])).toEqual([])
  expect(invalidPolicy({ ...step(), policy: { retryCount: 1 } })).toBe(true)
  expect(invalidPolicy({ ...step(), policy: { timeoutSeconds: 1 } })).toBe(false)
  const issue = { field: 'steps[0].config.configs[0].itemId', message: '配置项已删除' }
  const before = step(row('a', '一'))
  expect(remainingIssues([issue], [before], [step(row('a', '二'))])).toHaveLength(1)
  expect(remainingIssues([issue], [before], [step(row('b', '一'))])).toHaveLength(0)
})

it('在没有普通配置项的环境登记普通模板参数，只保存键，不选主机或敏感项', async () => {
  const page = await open(step())
  await press(M.registerParameter)
  fireEvent.mouseDown(await cell(1, M.registerParameter))
  const option = await screen.findByRole('option', { name: /flag/ })
  expect(screen.getAllByRole('option')).toHaveLength(1)
  fireEvent.click(option)
  expect(screen.getByText(M.registerHint)).toBeTruthy()
  await save()
  await waitFor(() => expect(page.writes()).toHaveLength(1))
  expect(page.writes()[0].body.steps[0].config).toEqual({ configs: [{ parameter: 'flag' }] })
})
