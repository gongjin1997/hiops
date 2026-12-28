// 模板编辑页的“堆栈运维”：命令和检查的填写、保存和错误定位。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { list, mountEnv, refuse } from '@/testing/env'
import { Component } from '../../routes'
import S from '../../scripts/messages.json'
import L from '../messages.json'

const E = msg.apps.editor
const template = {
  id: 't',
  name: '支付',
  version: 'v1',
  revision: 'r1',
  parameters: [
    { key: 'PORT', type: 'string' },
    { key: 'PASSWORD', type: 'string', sensitive: true },
    { key: 'HOSTS', type: 'host' },
  ],
  steps: [{ key: 'a', name: '开始', type: 'startStep', config: {} }],
}
const script = (id: string, paramRules: Record<string, string> = {}, more: object = {}) => ({
  id,
  scriptName: id,
  type: 'shell',
  status: 'approved',
  sha256: 'ab',
  content: 'echo 1',
  paramRules,
  executeUser: 'app',
  ...more,
})
const mount = (ops: object = {}, put?: unknown, perms = ['deploy.template:write']) =>
  mountEnv({
    page: Component,
    at: 'apps/templates/t/versions/v1?tab=ops',
    perms: ['deploy.template:read', 'ops.record:read', ...perms],
    routes: {
      '/deploy/templates/t/versions/v1': template,
      '/deploy/templates/t/versions': {
        templateId: 't',
        currentVersion: 'v1',
        revision: 'r1',
        items: [{ version: 'v1', revision: 'r1', current: true, stepCount: 1, runGroups: [] }],
      },
      '/ops/scripts': list([
        script('restart', { FORCE: '^[01]$', PORT: '^\\d+$' }),
        script('gone', {}, { status: 'revoked' }),
      ]),
      '/deploy/templates/t/stack-ops': { commands: [], statusChecks: [], ...ops },
      'PUT /deploy/templates/t/stack-ops': put,
    },
  })
const type = (label: string, value: string, box = screen) =>
  fireEvent.change(box.getByLabelText(new RegExp('^' + label)), { target: { value } })
const choose = async (label: string, option: string) => {
  fireEvent.mouseDown(screen.getByRole('combobox', { name: new RegExp('^' + label) }))
  fireEvent.click(await screen.findByRole('option', { name: option }))
}
const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))

it('命令参数只列固定值、堆栈编号和可共享的参数，提交所有登记参数', async () => {
  const { writes } = mount({}, { commands: [], statusChecks: [] })
  await screen.findByText(L.noCommands)
  click(L.addCommand)
  type(L.commandName, '重启')
  await choose(L.script, 'restart (shell)')
  const source = S.source.replace('{name}', 'PORT')
  fireEvent.mouseDown(await screen.findByRole('combobox', { name: source }))
  const dynamic = L.parameter.replace('{name}', 'PORT')
  expect((await screen.findAllByRole('option')).map((o) => o.textContent)).toEqual([
    S.fixed,
    L.stackId,
    dynamic,
  ])
  fireEvent.click(screen.getByRole('option', { name: L.stackId }))
  expect(screen.queryByRole('textbox', { name: 'PORT' })).toBeNull()
  await choose(source, S.fixed)
  expect(await screen.findByRole('textbox', { name: 'PORT' })).toBeTruthy()
  expect(screen.getByText(S.user.replace('{user}', 'app'))).toBeTruthy()
  await choose(source, dynamic)
  click(L.save)
  await screen.findByText(L.saved)
  expect(writes()).toEqual([
    {
      method: 'PUT',
      path: '/deploy/templates/t/stack-ops',
      body: {
        commands: [
          {
            commandName: '重启',
            scriptId: 'restart',
            paramMappings: { FORCE: '', PORT: '${PORT}' },
            timeoutSeconds: 300,
          },
        ],
        statusChecks: [],
      },
    },
  ])
  // 保存后没有草稿
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.save }).disabled).toBe(true)
})

it('保存被拒时每一处都标在对应输入框，改掉一处只清一处', async () => {
  mount(
    {
      commands: [
        { commandName: '停止', scriptId: 'restart', paramMappings: { FORCE: '9', PORT: '' } },
      ],
      statusChecks: [{ name: '端口', checkType: 'tcp', config: { host: 'a' }, timeoutSeconds: 15 }],
    },
    refuse(422, '有错误', {
      'commands[0].paramMappings.FORCE': '不符合登记的格式',
      'statusChecks[0].config.port': '请填写端口',
    }),
  )
  await screen.findByDisplayValue('停止')
  type(L.commandName, '停')
  click(L.save)
  await screen.findByText(L.invalid.replace('{n}', '2'))
  const wrong = [screen.getByLabelText(/^FORCE/), screen.getByLabelText(new RegExp('^' + L.port))]
  expect(wrong.map((el) => el.getAttribute('aria-invalid'))).toEqual(['true', 'true'])
  expect(document.activeElement).toBe(wrong[0])
  expect(screen.getByText('不符合登记的格式')).toBeTruthy()
  type('FORCE', '1')
  await screen.findByText(L.invalid.replace('{n}', '1'))
  expect(screen.queryByText('不符合登记的格式')).toBeNull()
  expect(screen.getByText('请填写端口')).toBeTruthy()
})

it('换检查类型会清空已填的目标，先确认；没填过时直接换', async () => {
  const { writes } = mount({}, { commands: [], statusChecks: [] })
  await screen.findByText(L.noChecks)
  click(L.addCheck)
  type(L.checkName, '进程在')
  await choose(L.type, L.types.tcp)
  expect(screen.queryByText(L.switchType)).toBeNull()
  type(L.host, '${HOST}')
  await choose(L.type, L.types.process)
  const ask = within(await screen.findByRole('dialog'))
  fireEvent.click(ask.getByRole('button', { name: L.switch }))
  await screen.findByText(L.either)
  type(L.process, 'java')
  click(L.save)
  await screen.findByText(L.saved)
  expect(writes()[0].body.statusChecks).toEqual([
    {
      name: '进程在',
      checkType: 'process',
      config: { minInstances: 1, processName: 'java' },
      timeoutSeconds: 15,
    },
  ])
})

it('脚本作废或少了参数时写明，多出来的旧参数能移除', async () => {
  mount({
    commands: [{ commandName: '停', scriptId: 'gone', paramMappings: { OLD: '1' } }],
  })
  await screen.findByText('gone (shell)' + S.revoked)
  await screen.findByText(S.undeclared)
  click(S.remove.replace('{name}', 'OLD'))
  await waitFor(() => expect(screen.queryByText(S.undeclared)).toBeNull())
  click(L.discard)
  const ask = within(await screen.findByRole('dialog'))
  fireEvent.click(ask.getByRole('button', { name: L.discard }))
  await screen.findByText(S.undeclared)
})

it('没有写权限时只能看', async () => {
  mount({ commands: [{ commandName: '停止', scriptId: 'restart' }] }, undefined, [])
  expect((await screen.findByDisplayValue<HTMLInputElement>('停止')).disabled).toBe(true)
  expect(screen.queryByRole('button', { name: L.addCommand })).toBeNull()
  expect(screen.queryByRole('button', { name: L.save })).toBeNull()
  expect(screen.getByRole('tab', { name: new RegExp(E.tabs.ops) })).toBeTruthy()
})
