import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { blobBytes } from '@/testing/download'
import { mountEnv, refuse, type Call } from '@/testing/env'
import L from '../versions/messages.json'
import { Component } from '../routes'

const C = msg.apps.components
const E = msg.apps.editor
const T = msg.common
const read = 'deploy.template:read'
const maintain = 'deploy.component:write'
const write = 'deploy.template:write'
const origin = { id: 'c 1', code: 'pair', name: '两步组件', revision: 3 }
const first = { key: 'a', name: '准备', type: 'startStep' }
const second = {
  key: 'b',
  name: '收尾',
  type: 'startStep',
  disable: true,
  dependsOn: ['a'],
  policy: { retryCount: 2 },
}
const item = { ...origin, disabled: false, stepCount: 2, steps: [first, second] }
const base = '/deploy/components'
const path = base + '/c%201'
const tpl = '/deploy/templates/t'
/** 展开后的步骤：键由服务端分配，每次都不同 */
const expansion = (n: number) => [
  { ...first, key: 'x' + n, sourceComponent: origin },
  { ...second, key: 'y' + n, dependsOn: ['x' + n], sourceComponent: origin },
]
const conflict = () => refuse(409, '过期', { revision: '旧版' })

const mount = (
  perms: string[],
  routes: Record<string, unknown> = {},
  at = 'apps/templates/components',
) =>
  mountEnv({
    page: Component,
    at,
    perms: [read, ...perms],
    routes: {
      [base]: { items: [item], total: 1, page: 1, pageSize: 20 },
      [path]: item,
      [tpl]: {
        id: 't',
        version: 'v1',
        revision: 'r',
        name: '模板',
        parameters: [],
        steps: [{ ...first, name: '原有' }],
      },
      [tpl + '/versions']: {
        templateId: 't',
        currentVersion: 'v1',
        revision: 'r',
        items: [{ version: 'v1', revision: 'r', current: true, runGroups: [] }],
      },
      '/deploy/step-types': {
        items: [
          { type: 'startStep', displayName: '流程控制项', category: 'control', available: true },
        ],
      },
      ...routes,
    },
  })
const click = async (name: string | RegExp) =>
  fireEvent.click((await screen.findAllByRole('button', { name }))[0])
const change = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } })
const openSteps = async () => {
  await screen.findByDisplayValue('模板')
  fireEvent.click(screen.getByRole('tab', { name: /部署步骤/ }))
}
const insert = async () => {
  await click(E.steps.fromComponent)
  const picker = within(await screen.findByRole('dialog'))
  fireEvent.click(await picker.findByRole('button', { name: C.insert }))
  return picker
}

it('只读成员能看步骤，不能维护；搜索与分页由服务端做', async () => {
  const { calls, writes } = mount([write], {}, 'apps/templates/components?q=pair&pageSize=10')
  await screen.findByText('两步组件')
  expect(Object.fromEntries(calls.find((c) => c.path === base)!.query)).toEqual({
    q: 'pair',
    page: '1',
    pageSize: '10',
  })
  for (const name of [C.add, T.import, T.edit, T.copy])
    expect(screen.queryByRole('button', { name })).toBeNull()
  await click('两步组件')
  await screen.findByDisplayValue('准备')
  expect(screen.queryByRole('button', { name: E.steps.fromComponent })).toBeNull()
  expect(screen.getByLabelText<HTMLInputElement>(E.steps.name).disabled).toBe(true)
  expect(writes()).toEqual([])
})

it('新建组件：缺编码不提交，组件里不能再插入组件', async () => {
  const { writes } = mount([maintain])
  await click(C.add)
  change(C.name, ' 新组 ')
  await click(/添加步骤/)
  fireEvent.click(await screen.findByText('流程控制项'))
  expect(screen.queryByRole('button', { name: E.steps.fromComponent })).toBeNull()
  await click(C.save)
  expect(await screen.findByText(T.fieldRequired(C.code))).toBeTruthy()
  expect(writes()).toEqual([])
  change(C.code, ' X-1 ')
  await click(C.save)
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]).toMatchObject({
    method: 'POST',
    path: base,
    body: { name: '新组', code: 'X-1', steps: [{ type: 'startStep' }] },
  })
})

it('编辑带读到的修订；别人先改过时草稿留着，不能覆盖', async () => {
  const { writes } = mount([maintain], { ['PUT ' + path]: conflict })
  await click(T.edit)
  await screen.findByDisplayValue('两步组件')
  change(C.name, '本地草稿')
  await click(C.save)
  await screen.findByRole('button', { name: C.latest })
  expect(writes()).toEqual([
    {
      method: 'PUT',
      path,
      body: {
        code: 'pair',
        name: '本地草稿',
        description: '',
        category: '',
        revision: 3,
        disabled: false,
        steps: item.steps,
      },
    },
  ])
  expect(screen.getByDisplayValue('本地草稿')).toBeTruthy()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: C.save }).disabled).toBe(true)
})

it('组件编辑和复制可以直达，取消时保留列表条件', async () => {
  const { at, go } = mount([maintain], {}, 'apps/templates/components?q=pair')
  await click(T.edit)
  await screen.findByDisplayValue(item.code)
  expect(at()).toBe('apps/templates/components/c%201/edit')
  await click(T.cancel)
  await screen.findByText(C.add)
  expect(at()).toBe('apps/templates/components?q=pair')
  await go('apps/templates/components/new?from=c%201')
  await screen.findByText(C.copyHint)
  expect(screen.getByLabelText<HTMLInputElement>(C.code).value).toBe('')
})

it('复制时名称和编码要重新填，保存成一个新组件', async () => {
  const { writes } = mount([maintain])
  await click(T.copy)
  await screen.findByText(C.copyHint)
  expect(screen.getByLabelText<HTMLInputElement>(C.code).value).toBe('')
  change(C.name, '副本')
  change(C.code, 'pair-2')
  await click(C.save)
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]).toMatchObject({
    method: 'POST',
    path: base,
    body: { code: 'pair-2', steps: item.steps },
  })
})

it('导入：不是组件文件时说明原因；服务端指出的字段写出来', async () => {
  const { writes } = mount([maintain], {
    ['POST ' + base + '/import']: refuse(422, '校验失败', { 'steps[0].name': '请填写' }),
  })
  await click(T.import)
  const dialog = within(await screen.findByRole('dialog'))
  const upload = (text: string) =>
    fireEvent.change(document.querySelector('[role=dialog] input[type=file]')!, {
      target: { files: [Object.assign(new File([text], 'c.json'), { text: async () => text })] },
    })
  const submit = () => fireEvent.click(dialog.getByRole('button', { name: T.import }))
  upload('{"formatVersion":1}')
  submit()
  await dialog.findByText(C.invalidFile)
  expect(writes()).toEqual([])
  const component = { code: 'pair', name: '两步组件', steps: item.steps }
  const raw = JSON.stringify({ formatVersion: 1, component }).replace(
    '"pair"',
    '"pair","revision":9007199254740993',
  )
  upload(raw)
  submit()
  await dialog.findByText(/steps\[0\]\.name · 请填写/)
  expect(new TextDecoder().decode(await blobBytes(writes()[0].body as Blob))).toBe(raw)
})

it('能维护组件的人没有模板写权限时，模板里不能插入', async () => {
  mount([maintain], {}, 'apps/templates/t/edit')
  await openSteps()
  await screen.findByDisplayValue('原有')
  expect(screen.queryByRole('button', { name: E.steps.fromComponent })).toBeNull()
})

it('插入两次是两组独立的步骤，依赖、策略和来源原样保存', async () => {
  let n = 0
  const { calls, writes } = mount(
    [write],
    {
      ['POST ' + path + '/expand']: () => ({ steps: expansion(++n) }),
      ['PUT ' + tpl]: ({ body }: Call) => ({ ...body, id: 't', revision: 'r2' }),
    },
    'apps/templates/t/edit',
  )
  await openSteps()
  await insert()
  await screen.findByDisplayValue('收尾')
  change(E.steps.name, '仅改第一份')
  await insert()
  await waitFor(() => expect(screen.getAllByText(C.origin('两步组件', 3))).toHaveLength(4))
  expect(
    calls.filter((c) => c.path === base).every((c) => c.query.get('usableOnly') === 'true'),
  ).toBe(true)
  await click('保存模板')
  await click(L.confirm)
  await waitFor(() => expect(writes()).toHaveLength(3))
  expect(
    writes()
      .slice(0, 2)
      .map((x) => x.body),
  ).toEqual([{ revision: 3 }, { revision: 3 }])
  expect(writes()[2].body).toMatchObject({
    steps: [
      { ...first, name: '原有' },
      expansion(1)[0],
      { ...expansion(1)[1], name: '仅改第一份' },
      ...expansion(2),
    ],
  })
})

it('组件刚被改过时不插入，刷新候选后再选', async () => {
  const { reads } = mount(
    [write],
    { ['POST ' + path + '/expand']: conflict },
    'apps/templates/t/edit',
  )
  await openSteps()
  const dialog = await insert()
  await dialog.findByText(C.changed)
  fireEvent.click(dialog.getByRole('button', { name: T.refresh }))
  await waitFor(() => expect(reads(base)).toBe(2))
  await waitFor(() => expect(dialog.queryByText(C.changed)).toBeNull())
  expect(screen.queryByText(/来自组件/)).toBeNull()
})

it('展开出来的步骤标识和模板里的重复时，一步也不插入', async () => {
  mount(
    [write],
    { ['POST ' + path + '/expand']: { steps: [{ ...expansion(1)[0], key: 'a' }] } },
    'apps/templates/t/edit',
  )
  await openSteps()
  await insert()
  await screen.findByText(C.invalid)
  expect(screen.queryByText(/来自组件/)).toBeNull()
})
