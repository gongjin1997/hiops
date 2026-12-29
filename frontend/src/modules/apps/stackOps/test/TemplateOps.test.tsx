// 模板编辑页的“堆栈运维”：命令和检查的填写、保存和错误定位。
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { type Call, list, mountEnv, refuse } from '@/testing/env'
import { Component } from '../../routes'
import S from '../../scripts/messages.json'
import L from '../messages.json'
import { opsKeys } from '../requests'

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
const path = '/deploy/templates/t/stack-ops'
const config = {
  revision: 'ops-1',
  templateId: 't',
  templateVersion: 'v1',
  commands: [],
  statusChecks: [],
}
const mount = (
  ops: object = {},
  put?: unknown,
  perms = ['deploy.template:write'],
  source: object = template,
) =>
  mountEnv({
    page: Component,
    at: 'apps/templates/t/versions/v1?tab=ops',
    perms: ['deploy.template:read', 'ops.record:read', ...perms],
    routes: {
      '/deploy/templates/t/versions/v1': source,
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
      [path]: { ...config, ...ops },
      ['PUT ' + path]: put ?? (({ body }: Call) => ({ ...config, ...body })),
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
  const { writes } = mount()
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
        expectedRevision: 'ops-1',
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
  const { writes } = mount()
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

function expectSelectable(field: HTMLElement) {
  expect(field).toHaveProperty('readOnly', true)
  field.focus()
  expect(document.activeElement).toBe(field)
}

it('没有写权限时能聚焦复制文字，不能新增、移除或保存', async () => {
  mount(
    {
      commands: [{ commandName: '停止', scriptId: 'restart', paramMappings: { PORT: '8910' } }],
      statusChecks: [
        {
          name: '进程检查',
          checkType: 'http',
          timeoutSeconds: 15,
          config: { url: 'https://orders.invalid/ready', headers: { Accept: 'text/plain' } },
        },
      ],
    },
    undefined,
    [],
  )
  for (const value of [
    '停止',
    '8910',
    '进程检查',
    'https://orders.invalid/ready',
    'Accept',
    'text/plain',
  ]) {
    expectSelectable(await screen.findByDisplayValue(value))
  }
  for (const label of [L.addCheck, L.removeCommand, L.removeCheck]) {
    expect(screen.queryByRole('button', { name: label })).toBeNull()
  }
  expect(screen.queryByRole('button', { name: L.addCommand })).toBeNull()
  expect(screen.queryByRole('button', { name: L.save })).toBeNull()
  expect(screen.getByRole('tab', { name: new RegExp(E.tabs.ops) })).toBeTruthy()
})

it.each([
  { revision: '' },
  { templateId: 'other' },
  { templateVersion: 'v2' },
  { commands: null },
  { statusChecks: {} },
  { commands: [null] },
  { commands: [{ commandName: 1, scriptId: 'restart' }] },
  { statusChecks: [{ name: '检查', checkType: 'other' }] },
  { statusChecks: [{ name: '检查', checkType: 'http', config: null }] },
])('读取的配置不完整或不属于这个版本时禁止编辑 %o', async (bad) => {
  const { answer, writes } = mount(bad)
  await screen.findByText('堆栈运维配置与当前模板版本不符或内容不完整，请重新读取。')
  expect(
    screen.queryByText(L.noCommands) ??
      screen.queryByText(L.addCommand) ??
      screen.queryByText(L.save) ??
      screen.queryByText(E.save),
  ).toBeNull()
  answer(path, config)
  click('重试')
  await screen.findByText(L.addCommand)
  expect(writes()).toEqual([])
})

it('刷新失败时收起运维保存，重新读取后仍保留当前版本的草稿', async () => {
  const { answer, client, writes } = mount()
  await screen.findByText(L.addCommand)
  click(L.addCommand)
  type(L.commandName, '草稿')
  answer(path, refuse(503, '暂时不能读取配置'))
  await act(async () => {
    await client.invalidateQueries({ queryKey: opsKeys.template('lab', 't', 'v1') })
  })
  await screen.findByRole('button', { name: '重试' })
  expect(screen.queryByText(L.save) ?? screen.queryByText(E.save)).toBeNull()
  answer(path, config)
  click('重试')
  await screen.findByDisplayValue('草稿')
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.save }).disabled).toBe(false)
  expect(writes()).toEqual([])
})

it.each([{ commands: [] }, { commands: [{ commandName: '别的命令', scriptId: 'restart' }] }])(
  '保存响应与提交的命令不一致时不丢弃草稿 %o',
  async ({ commands }) => {
    const { writes } = mount({}, { ...config, commands })
    await screen.findByText(L.addCommand)
    click(L.addCommand)
    type(L.commandName, '待核对')
    await choose(L.script, 'restart (shell)')
    click(L.save)
    await screen.findByText('未能核对保存结果，请重新读取堆栈运维配置。')
    expect(screen.queryByText(L.saved)).toBeNull()
    expect(screen.getByDisplayValue('待核对')).toBeTruthy()
    expect(writes()).toHaveLength(1)
  },
)

it.each([true, false])(
  '产品模板不请求本地配置，只在可以写入时提示另存为（写权限 %s）',
  async (write) => {
    const { reads } = mount({}, undefined, write ? ['deploy.template:write'] : [], {
      ...template,
      sourceVersionId: 'product-version',
      readOnly: true,
    })
    await screen.findByText(
      write
        ? '产品模板不单独配置堆栈运维。如需修改，请先另存为本地模板。'
        : '产品模板不单独配置堆栈运维。',
    )
    expect(
      screen.queryByText(E.readonlyNotice) ?? screen.queryByText('当前模板仅可查看。'),
    ).toBeNull()
    expect(!!screen.queryByRole('button', { name: '另存为' })).toBe(write)
    expect(reads(path)).toBe(0)
    expect(screen.queryByText(L.addCommand) ?? screen.queryByText(L.save)).toBeNull()
  },
)

it.each([true, false])(
  '后台刷新或保存冲突时保留原稿且不能覆盖另一人的修改（刷新 %s）',
  async (refresh) => {
    const { answer, client, writes } = mount({}, refuse(409, '配置已更新'))
    await screen.findByText(L.addCommand)
    click(L.addCommand)
    type(L.commandName, '我的草稿')
    await choose(L.script, 'restart (shell)')
    answer(path, {
      ...config,
      revision: 'ops-2',
      commands: [{ commandName: '他人保存', scriptId: 'restart' }],
    })
    if (refresh) {
      await act(async () => {
        await client.invalidateQueries({ queryKey: opsKeys.template('lab', 't', 'v1') })
      })
    } else {
      click(L.save)
    }
    await screen.findByText(
      '运维配置已更新。已保留你的草稿，请先复制需要的内容，再放弃运维修改以查看最新配置。',
    )
    expectSelectable(screen.getByDisplayValue('我的草稿'))
    expect(screen.getByRole<HTMLButtonElement>('button', { name: L.save }).disabled).toBe(true)
    expect(writes().map((w) => w.body.expectedRevision)).toEqual(refresh ? [] : ['ops-1'])
    click(L.discard)
    const ask = within(await screen.findByRole('dialog'))
    fireEvent.click(ask.getByRole('button', { name: L.discard }))
    await screen.findByDisplayValue('他人保存')
    expect(screen.queryByDisplayValue('我的草稿')).toBeNull()
  },
)
