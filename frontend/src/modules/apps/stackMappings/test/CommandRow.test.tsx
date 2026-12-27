import { expect, it } from 'vitest'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { msg } from '@/i18n'
import L from '../messages.json'
import K from '../../stackChecks/messages.json'
import H from '../../stackChecks/http/messages.json'
import V from '../../versions/messages.json'
import {
  change,
  choose,
  click,
  command,
  E,
  mount,
  next,
  ops,
  path,
  rights,
  save,
  script,
} from '../testkit/fixture'

const open = () => click(L.open)
const value = L.value + ' 1'
it('从未用声明选择固定文本和字段，只有整组保存时写一次并保留检查', async () => {
  const { writes, calls } = await mount()
  await open()
  await choose(L.source + ' 1', L.field)
  await choose(L.field + ' 1', L.fields.hostIp + ' · hostIp')
  await click(L.add)
  await choose(L.key + ' 2', 'extra')
  change(L.value + ' 2', ' text ')
  await click(L.apply)
  expect(writes).toHaveLength(0)
  await save()
  await waitFor(() =>
    expect(writes).toEqual([
      {
        templateVersion: 'v2',
        statusChecks: ops.statusChecks,
        commands: [{ ...command, paramMappings: { region: '$' + '{hostIp}', extra: ' text ' } }],
      },
    ]),
  )
  expect(calls.filter((c) => !c.startsWith('GET'))).toEqual(['PUT ' + path])
})
it('固定值不得伪装堆栈表达式，取消保留先前映射', async () => {
  const { writes } = await mount()
  await open()
  change(value, 'pre-$' + '{port}')
  await click(L.apply)
  await screen.findByText(L.expression)
  await click(msg.common.cancel)
  await click(msg.common.continueEditing)
  expect(screen.getByLabelText<HTMLInputElement>(value).value).toBe('pre-$' + '{port}')
  await click(msg.common.cancel)
  await click(msg.common.leave)
  await save()
  await waitFor(() => expect(writes[0]?.commands).toEqual([command]))
})
it('改选脚本时保留值，失效键必须重新选择', async () => {
  const { writes } = await mount()
  await screen.findByText(L.open)
  await choose(E.script, next.scriptName)
  await screen.findByText(L.missing)
  await click(L.apply)
  expect(writes).toHaveLength(0)
  await choose(L.key + ' 1', 'target')
  await click(L.apply)
  await save()
  await waitFor(() =>
    expect(writes[0]?.commands).toEqual([
      {
        ...command,
        scriptId: next.id,
        scriptName: next.scriptName,
        paramMappings: { target: 'blue' },
      },
    ]),
  )
})
it('422 后不重发，重开映射保留修改', async () => {
  const { writes } = await mount({
    put: async () => Response.json({ error: { message: 'rejected' } }, { status: 422 }),
  })
  await open()
  change(value, 'next')
  await click(L.apply)
  await save()
  await screen.findByText(L.rejected)
  await open()
  expect(screen.getByLabelText<HTMLTextAreaElement>(value).value).toBe('next')
  expect(writes).toHaveLength(1)
})
it.each([{ appId: 'other' }, { status: 'revoked' }, { digestMismatch: true }])(
  '失效脚本不允许保存 %#',
  async (patch) => {
    const { writes } = await mount({ items: [{ ...script, ...patch }] })
    await screen.findByText(L.unavailable)
    await save()
    expect(writes).toEqual([])
  },
)
it('缺脚本读权不读候选，原命令禁止覆盖', async () => {
  const { calls, writes } = await mount({ permissions: rights.slice(0, 2) })
  await screen.findByText(L.denied)
  await save()
  expect(writes).toEqual([])
  expect(calls.some((c) => c.endsWith('/ops/scripts'))).toBe(false)
})
it.each([
  { product: true },
  { common: true },
  { version: 'v1' },
  { permissions: [rights[0], rights[2]] },
])('只读入口不改配置 %#', async (options) => {
  const { calls } = await mount(options)
  await screen.findByDisplayValue(command.commandName)
  expect(screen.queryByText(L.open)).toBeNull()
  expect(screen.queryByText(E.saveOps)).toBeNull()
  expect(calls.some((c) => c.endsWith('/ops/scripts'))).toBe(false)
})
it('脚本读取权撤销关闭抽屉，回授后没有未确认值', async () => {
  const { grant, writes } = await mount()
  await open()
  change(value, 'stale')
  await grant(rights.slice(0, 2))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await grant(rights)
  await open()
  expect(screen.getByLabelText<HTMLTextAreaElement>(value).value).toBe('blue')
  expect(writes).toEqual([])
})
it('撤销维护权限后旧成功不覆盖运维稿', async () => {
  let release!: (v: Response) => void
  const { grant, writes } = await mount({
    put: () =>
      new Promise((resolve) => {
        release = resolve
      }),
  })
  await open()
  await click(msg.common.cancel)
  change(E.commandName, 'kept')
  await save()
  await waitFor(() => expect(writes).toHaveLength(1))
  await grant([rights[0], rights[2]])
  await waitFor(() => expect(screen.queryByText(E.saveOps)).toBeNull())
  await act(async () => release(Response.json(ops)))
  await screen.findByDisplayValue('kept')
})
it('返回其他版本不会接受或自动重发', async () => {
  const { writes } = await mount({
    put: async () => Response.json({ ...ops, templateVersion: 'v1' }),
  })
  await screen.findByText(L.open)
  change(E.commandName, 'kept')
  await save()
  await screen.findByText(L.savedError)
  await screen.findByDisplayValue('kept')
  expect(writes).toHaveLength(1)
})
it('堆栈运维页签的页脚只有一个主按钮“保存运维配置”，放弃修改也在页脚', async () => {
  await mount()
  await screen.findByText(L.open)
  // 一个视图一个主按钮（DESIGN.md「步骤编排器」、D52）：这个页签里不再出现“保存模板”
  expect(screen.queryByRole('button', { name: msg.apps.editor.save })).toBeNull()
  const solid = () => [...document.querySelectorAll('button.bg-primary')].map((b) => b.textContent)
  expect(solid()).toEqual([E.saveOps])
  expect(screen.queryByRole('button', { name: V.discard })).toBeNull()
  change(E.commandName, 'second')
  expect(await screen.findByRole('button', { name: V.discard })).toBeTruthy()
  expect(solid()).toEqual([E.saveOps])
})
it('新加的命令和检查项没输入前不报错，改过一个字段后才提示', async () => {
  const { writes } = await mount()
  await screen.findByText(L.open)
  await click(E.addCommand)
  expect(screen.queryByText(L.unavailable)).toBeNull()
  fireEvent.change(screen.getAllByLabelText(E.commandName)[1], { target: { value: 'restart' } })
  expect(await screen.findByText(L.unavailable)).toBeTruthy()
  await click(E.addCheck)
  expect(screen.queryByText(K.nameError)).toBeNull()
  expect(screen.queryByText(H.urlError)).toBeNull()
  fireEvent.change(screen.getAllByLabelText(E.checkName)[1], { target: { value: 'web' } })
  expect(await screen.findByText(H.urlError)).toBeTruthy()
  expect(screen.queryByText(K.nameError)).toBeNull()
  expect(screen.getByRole('button', { name: E.saveOps }).hasAttribute('disabled')).toBe(true)
  expect(writes).toHaveLength(0)
})
it('新加的映射行没选参数前不报错，点确认映射后才提示', async () => {
  const { writes } = await mount()
  await open()
  await click(L.add)
  expect(screen.queryByText(L.missing)).toBeNull()
  await click(L.apply)
  expect(await screen.findByText(L.missing)).toBeTruthy()
  expect(writes).toHaveLength(0)
})

it('新建运维命令时保留所选脚本的登记账号，保存后可供整栈执行核对', async () => {
  const { writes } = await mount({
    data: { ...ops, commands: [] },
    items: [{ ...script, executeUser: 'deploy_user', paramRules: {} }],
  })
  await screen.findByText(E.emptyCommands)
  await click(E.addCommand)
  change(E.commandName, 'probe-check')
  await waitFor(() =>
    expect(screen.getByRole('combobox', { name: E.script }).hasAttribute('disabled')).toBe(false),
  )
  await choose(E.script, script.scriptName)
  await save()
  await waitFor(() => expect(writes).toHaveLength(1))
  expect(writes[0]?.commands[0]).toMatchObject({ scriptId: script.id, execUser: 'deploy_user' })
})

it('已有命令保留原账号，显式选择后才绑定脚本登记账号', async () => {
  const { writes } = await mount({ items: [{ ...script, executeUser: 'registered' }] })
  const bind = L.bindUser.replace('{user}', 'registered')
  await screen.findByRole('button', { name: bind })
  await open()
  await click(L.apply)
  await save()
  await waitFor(() => expect(writes[0]?.commands[0]?.execUser).toBe(command.execUser))
  await click(bind)
  await waitFor(() => expect(screen.queryByRole('button', { name: bind })).toBeNull())
  await save()
  await waitFor(() => expect(writes[1]?.commands[0]?.execUser).toBe('registered'))
})

it('切换已登记脚本时确认使用新脚本的账号', async () => {
  const { writes } = await mount({ items: [script, { ...next, executeUser: 'next_user' }] })
  await screen.findByText(L.open)
  await choose(E.script, next.scriptName)
  await screen.findByText(L.missing)
  await choose(L.key + ' 1', 'target')
  await click(L.apply)
  await save()
  await waitFor(() =>
    expect(writes[0]?.commands[0]).toMatchObject({ scriptId: next.id, execUser: 'next_user' }),
  )
})
