import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { type Call, mountEnv, refuse } from '@/testing/env'
import { Component } from '../../../routes'
import T from '../../../exportFileMessages.json'
import V from '../../messages.json'
import L from '../messages.json'

const read = 'deploy.template:read'
const write = 'deploy.template:write'
const steps = [
  { key: 'prep', type: 'startStep', name: '第一步' },
  { key: 'later', type: 'startStep', name: '第二步', dependsOn: ['prep'] },
]
const parameters = [
  { key: 'flag', type: 'bool', defaultValue: 'false' },
  { key: 'nodes', type: 'host', required: true },
]
const source = {
  formatVersion: 1,
  template: { name: '不同名称', version: 'v2', steps, parameters, description: '新内容' },
}
const target = {
  id: 't',
  version: 'v1',
  name: '模板甲',
  description: '原内容',
  steps: steps.slice(0, 1),
  parameters: [{ key: 'first', type: 'string', defaultValue: 'old' }],
  revision: 'rev-old',
}
const saved = {
  ...target,
  version: 'v2',
  revision: 'rev-new',
  description: '新内容',
  steps,
  parameters,
}

function mount(o: { perms?: string[]; record?: object; post?: () => unknown } = {}) {
  let created = false
  const original = { ...target, ...o.record }
  const head = () => (created ? saved : original)
  const base = '/deploy/templates/t'
  return mountEnv({
    page: Component,
    at: 'apps/templates/t/edit',
    perms: o.perms ?? [read, write],
    routes: {
      [base]: () => head(),
      [base + '/versions']: () => ({
        templateId: 't',
        currentVersion: head().version,
        revision: head().revision,
        items: (created ? [saved, original] : [original]).map((r) => ({
          ...r,
          runGroups: [],
          current: r.version === head().version,
        })),
      }),
      [base + '/versions/v1']: original,
      [base + '/versions/v2']: () => (created ? saved : refuse(404)),
      [base + '/stack-ops']: ({ query }: Call) => ({
        templateId: 't',
        revision: 'ops-1',
        templateVersion: query.get('version'),
        commands: [],
        statusChecks: [],
      }),
      ['POST ' + base + '/versions']: () => {
        const answer = o.post?.()
        if (answer) return answer
        created = true
        return Response.json(saved, { status: 201 })
      },
      '/deploy/step-types': {
        items: [{ type: 'startStep', displayName: '开始', available: true, inputFields: [] }],
      },
    },
  })
}
const versionTab = async () => {
  await screen.findByDisplayValue(target.name)
  fireEvent.click(await screen.findByRole('tab', { name: /^版本/ }))
}
const panel = () => within(screen.getByRole('dialog'))
const submit = () => fireEvent.click(panel().getByRole('button', { name: L.submit }))
const upload = (text: string) =>
  fireEvent.change(panel().getByLabelText(L.file), {
    target: { files: [{ text: async () => text }] },
  })
async function choose() {
  await versionTab()
  fireEvent.click(await screen.findByRole('button', { name: L.title }))
  await screen.findByRole('dialog')
  upload(JSON.stringify(source))
  await panel().findByDisplayValue('v2')
}

it('用文件里的步骤、参数和说明建新版本，名称沿用当前模板', async () => {
  const { at, calls, writes } = mount()
  await choose()
  expect(panel().getByText('2 个步骤，2 个参数')).toBeTruthy()
  expect(writes()).toHaveLength(0)
  submit()
  await screen.findByDisplayValue('新内容')
  expect(at()).toBe('apps/templates/t/versions/v2')
  expect(writes()).toEqual([
    {
      method: 'POST',
      path: '/deploy/templates/t/versions',
      body: {
        name: target.name,
        version: 'v2',
        baseVersion: 'v1',
        expectedRevision: target.revision,
        steps,
        parameters,
        description: '新内容',
      },
    },
  ])
  expect(calls.find((c) => c.method === 'POST')?.key).toBeTruthy()
})

it('已用过的版本号在本地拦下，取消后什么都不写', async () => {
  const { writes } = mount()
  await choose()
  fireEvent.change(panel().getByLabelText(V.branchName), { target: { value: 'v1' } })
  submit()
  await panel().findByText(V.duplicate)
  fireEvent.click(panel().getByRole('button', { name: msg.common.cancel }))
  // 已经选了文件，先问要不要放弃
  fireEvent.click(await screen.findByRole('button', { name: msg.common.leave }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes()).toEqual([])
})

it.each([
  'not json',
  '{}',
  JSON.stringify({ steps }),
  JSON.stringify({ ...source, formatVersion: 9 }),
])('不是模板导出文件时说明原因，不能提交 %#', async (text) => {
  const { writes } = mount()
  await choose()
  upload(text)
  await panel().findByText(T.invalid)
  submit()
  await panel().findByText(L.required)
  expect(writes()).toEqual([])
})

it.each([{ perms: [read] }, { record: { readOnly: true } }])(
  '只读时没有导入入口 %#',
  async (opts) => {
    mount(opts)
    await versionTab()
    expect(screen.queryByRole('button', { name: L.title })).toBeNull()
  },
)

it('有没保存的修改时先不让导入', async () => {
  mount()
  fireEvent.change(await screen.findByDisplayValue('原内容'), { target: { value: '本地草稿' } })
  await versionTab()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: L.title }).disabled).toBe(true)
  expect(screen.getByText(L.dirty)).toBeTruthy()
})

it('服务端拒绝时写出原因，选好的文件还在；别人改过当前版本时可以重读', async () => {
  let n = 0
  const { at, writes, calls } = mount({
    post: () => (++n === 1 ? refuse(422, '步骤不符合要求') : refuse(409, '模板已被他人修改')),
  })
  await choose()
  submit()
  await panel().findByText(/步骤不符合要求/)
  expect(panel().queryByRole('button', { name: L.reload })).toBeNull()
  fireEvent.change(panel().getByLabelText(V.branchName), { target: { value: 'v3' } })
  submit()
  await panel().findByText(/模板已被他人修改/)
  expect(panel().getByDisplayValue('v3')).toBeTruthy()
  expect(writes()).toHaveLength(2)
  const keys = calls.filter((c) => c.method === 'POST').map((c) => c.key)
  expect(keys[0]).not.toBe(keys[1])
  fireEvent.click(panel().getByRole('button', { name: L.reload }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(at()).toBe('apps/templates/t/edit')
})
