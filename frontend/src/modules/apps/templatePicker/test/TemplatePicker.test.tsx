// 选模板和版本：创建堆栈、运行组成员共用。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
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
/** 在打开的选择框里选一个模板，可以换版本 */
async function pick(name: string, version?: string) {
  const box = within((await screen.findByText(M.hint)).closest<HTMLElement>('[role=dialog]')!)
  const ok = box.getByRole<HTMLButtonElement>('button', { name: M.confirm })
  expect(ok.disabled).toBe(true)
  const row = within((await box.findByText(name)).closest('tr')!)
  fireEvent.click(row.getByRole('button', { name: M.select }))
  await waitFor(() => expect(ok.disabled).toBe(false))
  if (version) {
    fireEvent.mouseDown(box.getByRole('combobox', { name: M.version }))
    fireEvent.click(await screen.findByRole('option', { name: version }))
  }
  fireEvent.click(ok)
}

it('建堆栈：搜索后选模板，确认才替换，地址带上模板和版本', async () => {
  const { at, lastQuery } = mount('apps/stacks/new')
  fireEvent.click(await screen.findByRole('button', { name: M.choose }))
  await screen.findByText('支付')
  const search = screen.getByRole<HTMLInputElement>('searchbox')
  fireEvent.change(search, { target: { value: '网' } })
  await waitFor(() => expect(screen.queryByText('支付')).toBeNull())
  expect(lastQuery('/deploy/templates').q).toBe('网')
  expect(at()).toBe('apps/stacks/new')
  await pick('网关')
  await screen.findByText('b-v2')
  expect(at()).toBe('apps/stacks/new?templateId=b&templateVersion=v2')
})

it('运行组：两个成员可以用同一个模板的不同版本，只保存模板和版本号', async () => {
  const { writes } = mount('apps/run-groups', { 'POST /deploy/run-groups': { id: 'g' } })
  fireEvent.click(await screen.findByRole('button', { name: T.addGroup }))
  const drawer = within(await screen.findByRole('dialog'))
  fireEvent.change(drawer.getAllByRole('textbox')[0], { target: { value: '两版' } })
  fireEvent.click(drawer.getByRole('button', { name: M.choose }))
  await pick('支付', 'v1')
  await drawer.findByText('a-v1')
  fireEvent.click(drawer.getByRole('button', { name: T.groupAddMember }))
  fireEvent.click(await drawer.findByRole('button', { name: M.choose }))
  await pick('支付')
  await drawer.findByText('a-v2')
  expect(drawer.getAllByRole('combobox', { name: new RegExp(V.member) })).toHaveLength(2)
  fireEvent.click(drawer.getByRole('button', { name: msg.common.save }))
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0].body.members).toEqual([
    { key: 'm1', templateId: 'a', templateVersion: 'v1', dependsOn: [] },
    { key: 'm2', templateId: 'a', templateVersion: 'v2', dependsOn: [] },
  ])
})
