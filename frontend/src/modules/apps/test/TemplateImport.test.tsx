import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { blobBytes } from '@/testing/download'
import { type Call, mountEnv, refuse } from '@/testing/env'
import { Component } from '../routes'
import T from '../exportFileMessages.json'
import V from '../versions/messages.json'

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

function mount(o: { perms?: string[]; fresh?: boolean; post?: () => unknown } = {}) {
  let created = false
  const original = target
  const head = () => (created ? saved : original)
  const base = '/deploy/templates/t'
  return mountEnv({
    page: Component,
    at: o.fresh ? 'apps/templates/new' : 'apps/templates/t/edit',
    perms: o.perms ?? [read, write],
    routes: {
      'POST /deploy/templates/preview': source,
      'POST /deploy/templates': () =>
        Response.json({ ...target, ...source.template }, { status: 201 }),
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
const E = msg.apps.editor
const preview = '/deploy/templates/preview'
const body = '\uFEFF' + JSON.stringify(source)
const upload = async (text = body) =>
  fireEvent.change(await screen.findByLabelText(T.file), {
    target: { files: [{ text: async () => text }] },
  })
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
async function choose() {
  await versionTab()
  await upload()
  await screen.findByText(T.target.replace('{name}', target.name))
  await click(V.branch)
  return within(await screen.findByRole('dialog'))
}
it('新建时只读预览，可编辑后按本环境普通模板保存', async () => {
  const { at, writes, calls } = mount({ fresh: true })
  await upload()
  await screen.findByText(T.review)
  expect(writes().map((c) => c.path)).toEqual([preview])
  expect(new TextDecoder().decode(await blobBytes(writes()[0].body as Blob))).toBe(
    JSON.stringify(source),
  )
  fireEvent.change(screen.getByDisplayValue(source.template.name), {
    target: { value: '实施环境数据库' },
  })
  await click(E.save)
  await waitFor(() => expect(at()).toBe('apps/templates/t/edit'))
  expect(writes()[1]).toEqual({
    method: 'POST',
    path: '/deploy/templates',
    body: { ...source.template, name: '实施环境数据库' },
  })
  expect(calls.find((c) => c.method === 'POST' && c.path !== preview)?.key).toBeTruthy()
})
it('原模板的版本页先载入文件草稿，沿用名称，不能覆盖当前版本', async () => {
  const { at, calls, writes } = mount()
  const panel = await choose()
  expect(screen.getByDisplayValue<HTMLInputElement>(target.name).disabled).toBe(true)
  expect(screen.queryByRole('button', { name: E.save })).toBeNull()
  expect(writes().map((c) => c.path)).toEqual([preview])
  expect(panel.getByDisplayValue('v2')).toBeTruthy()
  fireEvent.click(panel.getByRole('button', { name: V.branchSubmit }))
  await waitFor(() => expect(at()).toBe('apps/templates/t/versions/v2'))
  expect(writes()[1]).toEqual({
    method: 'POST',
    path: '/deploy/templates/t/versions',
    body: {
      name: target.name,
      version: 'v2',
      baseVersion: 'v1',
      baseRevision: target.revision,
      expectedRevision: target.revision,
      steps,
      parameters,
      description: '新内容',
    },
  })
  expect(calls.find((c) => c.method === 'POST' && c.path !== preview)?.key).toBeTruthy()
})
it('已经使用的版本号不提交，放弃文件需要确认', async () => {
  const { writes } = mount()
  const panel = await choose()
  fireEvent.change(panel.getByLabelText(V.branchName), { target: { value: 'v1' } })
  fireEvent.click(panel.getByRole('button', { name: V.branchSubmit }))
  await panel.findByText(V.duplicate)
  fireEvent.click(panel.getByRole('button', { name: msg.common.cancel }))
  await click(msg.common.leave)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await click(T.discard)
  await click(V.discardRead)
  await screen.findByDisplayValue(target.description)
  expect(writes().map((c) => c.path)).toEqual([preview])
})
it.each([
  'not json',
  '{}',
  JSON.stringify({ steps }),
  JSON.stringify({ ...source, formatVersion: 9 }),
])('错误文件不上传，也不变更当前模板 %#', async (text) => {
  const { writes } = mount()
  await versionTab()
  await upload(text)
  await screen.findByText(T.invalid)
  expect(writes()).toHaveLength(0)
})
it('只读时没有导入入口', async () => {
  mount({ perms: [read] })
  await versionTab()
  expect(screen.queryByRole('button', { name: T.version })).toBeNull()
})
it('已有本地草稿时不能覆盖', async () => {
  mount()
  fireEvent.change(await screen.findByDisplayValue(target.description), {
    target: { value: '本地草稿' },
  })
  await versionTab()
  expect(screen.getByRole<HTMLButtonElement>('button', { name: T.version }).disabled).toBe(true)
  expect(screen.getByText(T.dirty)).toBeTruthy()
})
it('保存失败后保留文件，修改版本号会更换幂等键', async () => {
  let n = 0
  const { calls } = mount({
    post: () => (++n === 1 ? refuse(422, '步骤不符合要求') : refuse(409, '模板已被他人修改')),
  })
  const panel = await choose()
  const submit = () => fireEvent.click(panel.getByRole('button', { name: V.branchSubmit }))
  submit()
  await panel.findByText(/步骤不符合要求/)
  fireEvent.change(panel.getByLabelText(V.branchName), { target: { value: 'v3' } })
  submit()
  await panel.findByText(/模板已被他人修改/)
  expect(panel.getByDisplayValue('v3')).toBeTruthy()
  const keys = calls.filter((c) => c.method === 'POST' && c.path !== preview).map((c) => c.key)
  expect(new Set(keys).size).toBe(2)
})
it('预览指出目标环境引用缺失时直接进入步骤页，修改后保存', async () => {
  const { answer, writes } = mount({ fresh: true })
  const message = '请在当前环境重新选择'
  answer('POST ' + preview, { ...source, issues: [{ field: 'steps[0].name', message }] })
  await upload()
  expect((await screen.findAllByText(message)).length).toBeGreaterThan(0)
  fireEvent.change(screen.getByDisplayValue('第一步'), { target: { value: '准备环境' } })
  await click(E.save)
  await waitFor(() => expect(writes()).toHaveLength(2))
  expect(writes()[1].body).toMatchObject({ steps: [{ ...steps[0], name: '准备环境' }, steps[1]] })
})

it('导入后步骤被拒绝，改正并再次确认版本时保留新的说明', async () => {
  let first = true
  const { writes, at } = mount({
    post: () => {
      if (!first) return
      first = false
      return refuse(422, '需要修改', { 'steps[0].name': '请改名' })
    },
  })
  const panel = await choose()
  fireEvent.change(panel.getByLabelText(V.branchName), { target: { value: 'v3' } })
  fireEvent.change(panel.getByDisplayValue('新内容'), { target: { value: '第二次部署' } })
  fireEvent.click(panel.getByRole('button', { name: V.branchSubmit }))
  await screen.findAllByText('请改名')
  fireEvent.change(screen.getByDisplayValue('第一步'), { target: { value: '初始化' } })
  fireEvent.click(screen.getByRole('tab', { name: E.tabs.basic }))
  fireEvent.change(screen.getByDisplayValue('第二次部署'), { target: { value: '更正后的部署' } })
  await click(V.branch)
  const second = within(await screen.findByRole('dialog'))
  expect(second.getByDisplayValue('v3')).toBeTruthy()
  expect(second.getByDisplayValue('更正后的部署')).toBeTruthy()
  expect(writes()[1].path).toBe('/deploy/templates/t/versions')
  expect(at()).toBe('apps/templates/t/edit')
})

it('预览返回文件错误时列明字段且不加载错误草稿', async () => {
  const { answer, writes } = mount({ fresh: true })
  const problem = 'parameters[0].defaultValue'
  answer('POST ' + preview, refuse(422, '校验未通过', { [problem]: '布尔值填写有误' }))
  await upload()
  await screen.findByText(/parameters\[0\].defaultValue.*布尔值填写有误/)
  expect(writes().map((call) => call.path)).toEqual([preview])
  expect(screen.queryByDisplayValue(source.template.name)).toBeNull()
})
