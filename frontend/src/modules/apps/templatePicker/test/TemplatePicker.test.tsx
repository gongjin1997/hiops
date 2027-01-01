// 选模板和版本：创建堆栈、组合模板成员共用。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import type { RunGroupMember } from '../../api'
import { mountEnv, type Call } from '@/testing/env'
import { Component } from '../../routes'
import M from '../messages.json'
import V from '../../versions/messages.json'

const T = msg.apps.templates
const template = (id: string, version = 'v2') => ({
  id,
  name: id === 'a' ? '支付' : '网关',
  version,
  revision: id + version,
  steps: [{ key: 's', name: id + '-' + version, type: 'startStep', config: {} }],
  parameters: [],
})
const versions = (id: string) => ({
  templateId: id,
  currentVersion: 'v2',
  revision: id + 'v2',
  items: ['v1', 'v2'].map((version) => ({
    version,
    revision: id + version,
    current: version === 'v2',
    stepCount: 1,
    runGroups: [],
  })),
})
const mount = (at: string, routes: Record<string, unknown> = {}) =>
  mountEnv({
    page: Component,
    at,
    perms: ['deploy.template:read', 'deploy.template:write', 'deploy.stack:execute'],
    routes: {
      '/deploy/step-types': {
        items: [{ type: 'startStep', available: true, displayName: '开始' }],
      },
      '/deploy/templates': ({ query }: Call) => {
        const items = ['a', 'b'].map((id) => {
          const { name, version, revision } = template(id)
          return { id, name, version, revision, stepCount: 1, parameterCount: 0, runnable: true }
        })
        const found = items.filter((t) => t.name.includes(query.get('q') ?? ''))
        return { items: found, total: found.length }
      },
      '/deploy/templates/*/versions': ({ path }: Call) => versions(path.split('/')[3]),
      '/deploy/templates/*/versions/*': ({ path }: Call) => {
        const [, , , id, , version] = path.split('/')
        return template(id, version)
      },
      ...routes,
    },
  })
/** 在打开的选择框里点一个模板的“选择”，就用它的当前版本 */
async function pick(name: string) {
  const box = within(
    (await screen.findByPlaceholderText(M.search)).closest<HTMLElement>('[role=dialog]')!,
  )
  await box.findByText(name)
  fireEvent.click(box.getByRole('button', { name: M.select + ' ' + name }))
}

it('建堆栈：搜索后点“选择”就用当前版本，地址带上模板和版本', async () => {
  const { at, lastQuery } = mount('apps/records/new')
  fireEvent.click(await screen.findByRole('button', { name: M.choose }))
  const row = (await screen.findByText('支付')).closest('tr')!
  expect(within(row).queryByText('1')).not.toBeNull()
  const search = screen.getByRole<HTMLInputElement>('searchbox')
  fireEvent.change(search, { target: { value: '网' } })
  await waitFor(() => expect(screen.queryByText('支付')).toBeNull())
  expect(lastQuery('/deploy/templates').q).toBe('网')
  expect(at()).toBe('apps/records/new')
  await pick('网关')
  await screen.findByText('b-v2')
  expect(at()).toBe('apps/records/new?templateId=b&templateVersion=v2&sourceRevision=bv2')
})

it('组合模板：两个成员可以用同一个模板的不同版本，只保存模板和版本号', async () => {
  const { writes: requests, reads } = mount('apps/templates/groups', {
    'POST /deploy/run-groups/preview': ({ body }: Call) => {
      const members = body.members as RunGroupMember[]
      return {
        revision: 'preview',
        members: members.map((m) => ({ ...m, templateRevision: 'rev', templateName: '支付' })),
        parameters: [],
        parameterMembers: {},
        steps: members.flatMap((m) =>
          template(m.templateId, m.templateVersion).steps.map((s) => ({
            ...s,
            key: m.key + ':' + s.key,
          })),
        ),
      }
    },
    'POST /deploy/run-groups': { id: 'g' },
  })
  const writes = () => requests().filter((r) => r.path === '/deploy/run-groups')
  fireEvent.click(await screen.findByRole('button', { name: T.addGroup }))
  const drawer = within(await screen.findByRole('dialog'))
  fireEvent.change(drawer.getAllByRole('textbox')[0], { target: { value: '两版' } })
  fireEvent.click(drawer.getByRole('button', { name: M.choose }))
  await pick('支付')
  await drawer.findByText('a-v2')
  // 换版本在成员自己的版本下拉里
  fireEvent.mouseDown(drawer.getByRole('combobox', { name: V.member + ' m1' }))
  fireEvent.click(await screen.findByRole('option', { name: 'v1' }))
  await drawer.findByText('a-v1')
  fireEvent.click(drawer.getByRole('button', { name: T.groupAddMember }))
  fireEvent.click(await drawer.findByRole('button', { name: M.choose }))
  await pick('支付')
  await drawer.findByText('a-v2')
  expect(drawer.getAllByRole('combobox', { name: new RegExp(V.member) })).toHaveLength(2)
  fireEvent.click(drawer.getByRole('button', { name: msg.common.create }))
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(reads('/deploy/templates/a/versions/v1') + reads('/deploy/templates/a/versions/v2')).toBe(
    0,
  )
  expect(
    requests()
      .filter((r) => r.path.endsWith('/preview'))
      .map((r) => r.body.members.length),
  ).toEqual([1, 1, 2])
  expect(writes()[0].body.members).toEqual([
    { key: 'm1', templateId: 'a', templateVersion: 'v1', dependsOn: [] },
    { key: 'm2', templateId: 'a', templateVersion: 'v2', dependsOn: [] },
  ])
})

it('在新建部署直接选择组合模板，同编号的单模板不会被误选', async () => {
  const g = { id: 'a', name: '准备环境', version: 'v2', revision: 'r', memberCount: 1 }
  const { at } = mount('apps/records/new?templateId=a&templateVersion=v2', {
    '/deploy/run-groups': { items: [g], total: 1 },
    '/deploy/run-groups/a/versions': versions('a'),
    '/deploy/run-groups/a': {
      ...g,
      members: [{ key: 'm', templateId: 'b', templateVersion: 'v1' }],
      deployment: {
        revision: 'resolved',
        members: [
          {
            key: 'm',
            templateId: 'b',
            templateName: '网关',
            templateVersion: 'v1',
            templateRevision: 'b1',
          },
        ],
        steps: [{ key: 'm:start', type: 'startStep', name: '准备数据库', disable: false }],
        parameters: [],
        parameterMembers: {},
      },
    },
  })
  await screen.findByText('a-v2')
  fireEvent.click(await screen.findByRole('button', { name: M.changeLabel }))
  const box = within(await screen.findByRole('dialog'))
  await box.findByText('网关')
  fireEvent.click(box.getByText(M.group))
  fireEvent.click(await box.findByRole('button', { name: M.select + ' ' + g.name }))
  expect(await screen.findByRole('img', { name: /组合模板编排图/ })).toBeTruthy()
  expect(screen.queryByText('a-v2')).toBeNull()
  expect(at()).toBe(
    'apps/records/new?templateId=a&templateVersion=v2&templateKind=group&sourceRevision=r',
  )
})

it('组合定义的修订不同于成员解析后的部署修订，重新核对后使用最新定义', async () => {
  const g = { id: 'g', name: '准备阶段', version: 'v2', revision: 'group-new', memberCount: 1 }
  const { at } = mount(
    'apps/records/new?templateId=g&templateVersion=v2&templateKind=group&sourceRevision=group-old',
    {
      '/deploy/run-groups/g/versions': { ...versions('g'), revision: g.revision },
      '/deploy/run-groups/g': {
        ...g,
        members: [{ key: 'm', templateId: 'b', templateVersion: 'v1' }],
        deployment: {
          revision: 'resolved-members',
          members: [
            {
              key: 'm',
              templateId: 'b',
              templateName: '网关',
              templateVersion: 'v1',
              templateRevision: 'b1',
            },
          ],
          steps: [{ key: 'm:start', type: 'startStep', name: '准备数据库' }],
          parameters: [],
          parameterMembers: {},
        },
      },
    },
  )
  await screen.findByText(M.changed)
  fireEvent.click(await screen.findByRole('button', { name: M.loadRevision }))
  expect(await screen.findByRole('img', { name: /组合模板编排图/ })).toBeTruthy()
  expect(at()).toContain('sourceRevision=group-new')
})
