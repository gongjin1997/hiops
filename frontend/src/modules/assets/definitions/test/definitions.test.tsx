// 动态分组、进程管理、资产模型（页面设计里的同名小节）：列表、表单、删除、权限
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, refuse } from '@/testing/env'
import { fieldEl } from '@/testing/field'
import { mountAssets, READ } from '../../testing/tree'

const G = msg.assets.groups
const P = msg.assets.processes
const M = msg.assets.models

const type = (name: string, value: string) =>
  fireEvent.change(fieldEl(name)!, { target: { value } })
const dialog = async (name: string) => within(await screen.findByRole('dialog', { name }))
const row = async (name: string) => within((await screen.findByText(name)).closest('tr')!)
const closed = () => waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
const choose = async (box: HTMLElement, option: string) => {
  fireEvent.mouseDown(box)
  fireEvent.click(await screen.findByRole('option', { name: option }))
}

describe('动态分组', () => {
  const WRITE = [...READ, 'cmdb.group:write']
  const saved = { updatedAt: '2026-10-01T08:00:00Z', updatedBy: 'u1' }
  const group = {
    id: 'g1',
    name: '核心库',
    description: '数据库',
    conditions: [
      { field: 'topologyNode', op: 'equals', value: 'l' },
      { field: 'label', op: 'notEquals', key: 'env', value: 'dev' },
    ],
    hostIds: ['one', 'two'],
    ...saved,
  }
  const at = (perms: string[], routes = {}) =>
    mountAssets('groups', perms, { '/cmdb/dynamic-groups': list([group]), ...routes })

  it('条件写成一句话，节点写名称不写编号；点名称看命中的主机', async () => {
    at(READ)
    const r = await row('核心库')
    expect(r.getByText(/业务节点 是 .*模块/)).toBeTruthy()
    expect(r.getByText('标签 env 不是 dev')).toBeTruthy()
    expect(r.getByText(G.matched(2))).toBeTruthy()
    expect(screen.queryByRole('button', { name: G.add })).toBeNull()
    fireEvent.click(r.getByRole('button', { name: '核心库' }))
    const drawer = await dialog(G.hostsTitle('核心库'))
    expect((await drawer.findByRole('link', { name: 'host-one' })).getAttribute('href')).toBe(
      '/console/env/lab/assets/hosts/one',
    )
    expect(drawer.queryByText('host-free')).toBeNull()
  })

  it('填条件时随时看到会圈定哪些主机；条件没填完不查也不能保存', async () => {
    const { writes } = at(WRITE, {
      'POST /cmdb/dynamic-groups/preview': { hostIds: ['free'] },
      'POST /cmdb/dynamic-groups': group,
    })
    await row('核心库')
    fireEvent.click(screen.getByRole('button', { name: G.add }))
    const form = await dialog(G.add)
    expect(form.getByText(G.previewWait)).toBeTruthy()
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    expect(await form.findByText(G.required)).toBeTruthy()
    expect(form.getByText(G.valueRequired)).toBeTruthy()
    expect(writes()).toEqual([])
    type('name', ' 新分组 ')
    fireEvent.change(form.getByRole('textbox', { name: G.pattern }), { target: { value: 'free' } })
    expect(await form.findByText('host-free')).toBeTruthy()
    expect(form.getByText(G.matched(1))).toBeTruthy()
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    await closed()
    const conditions = [{ field: 'hostName', op: 'contains', value: 'free' }]
    expect(writes()).toEqual([
      { method: 'POST', path: '/cmdb/dynamic-groups/preview', body: { conditions } },
      {
        method: 'POST',
        path: '/cmdb/dynamic-groups',
        body: { name: '新分组', description: '', conditions },
      },
    ])
  })

  it('换字段以后原来的值清掉，有固定取值的从列表里选', async () => {
    at(WRITE, { 'POST /cmdb/dynamic-groups/preview': { hostIds: [] } })
    fireEvent.click((await row('核心库')).getByRole('button', { name: msg.common.edit }))
    const form = await dialog(G.editTitle)
    const first = within(
      form.getByText(G.rowTitle(1)).closest('section,div[data-group],div')!
        .parentElement as HTMLElement,
    )
    await choose(first.getAllByRole('combobox', { name: G.field })[0]!, G.fields.region)
    const value = form.getAllByRole('combobox', { name: G.pattern })[0]!
    expect(value.textContent ?? '').not.toContain('模块')
    await choose(value, '区域甲')
    expect(await form.findByText(G.previewEmpty)).toBeTruthy()
  })

  it('正在被引用的分组删不掉，原因留在确认框里', async () => {
    const why = '部署规划“联调”还在用这个分组'
    at(WRITE, { 'DELETE /cmdb/dynamic-groups/g1': () => refuse(409, why) })
    fireEvent.click((await row('核心库')).getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: msg.common.delete }))
    const ask = await dialog(G.removeTitle('核心库'))
    fireEvent.click(ask.getByRole('button', { name: msg.common.delete }))
    expect(await ask.findByText(why)).toBeTruthy()
  })
})

describe('进程管理', () => {
  const WRITE = [...READ, 'cmdb.asset:write']
  const on = (id: string, state: string) => ({
    id,
    hostName: `host-${id}`,
    address: '192.0.2.1',
    state,
  })
  const processes = [
    {
      id: 'p1',
      name: '网关',
      processName: 'nginx',
      port: 80,
      workDir: '/opt/nginx',
      hosts: [on('one', 'running'), on('two', 'missing'), on('free', 'unknown')],
    },
    { id: 'p2', name: '调度', processName: 'java', port: 0, workDir: '', hosts: [] },
  ]
  const at = (perms: string[], routes = {}, query = '') =>
    mountAssets(`processes${query}`, perms, { '/cmdb/processes': list(processes), ...routes })

  it('写明几台在运行、几台没找到；按运行情况筛选', async () => {
    const { go } = at(READ)
    const r = await row('网关')
    for (const state of ['running', 'missing', 'unknown'] as const)
      expect(r.getByText(new RegExp(msg.status.process[state])).textContent).toContain('1')
    expect((await row('调度')).getByText(P.noHosts)).toBeTruthy()
    await go('assets/processes?state=missing')
    await waitFor(() => expect(screen.queryByText('调度')).toBeNull())
    fireEvent.click((await row('网关')).getByRole('button', { name: '网关' }))
    const drawer = await dialog(P.hostsTitle('网关'))
    expect(drawer.getByRole('link', { name: 'host-two' }).getAttribute('href')).toBe(
      '/console/env/lab/assets/hosts/two/processes',
    )
  })

  it('编辑时按主机编号提交；端口超范围不提交，填的内容不改', async () => {
    const { writes } = at(WRITE, { 'PUT /cmdb/processes/p1': processes[0] })
    fireEvent.click((await row('网关')).getByRole('button', { name: msg.common.edit }))
    const form = await dialog(P.editTitle)
    expect(await form.findByText('host-one')).toBeTruthy()
    type('port', '70000')
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    expect(await form.findByText(P.portRange)).toBeTruthy()
    expect(fieldEl('port')!.value).toBe('70000')
    expect(writes()).toEqual([])
    type('port', '8080')
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    await closed()
    expect(writes()[0]!.body).toEqual({
      name: '网关',
      processName: 'nginx',
      port: 8080,
      workDir: '/opt/nginx',
      hostIds: ['one', 'two', 'free'],
    })
  })

  it('收回权限时开着的表单一起撤掉', async () => {
    const { grant } = at(WRITE)
    fireEvent.click((await row('网关')).getByRole('button', { name: msg.common.edit }))
    await dialog(P.editTitle)
    grant(READ)
    await closed()
    expect(screen.queryByRole('button', { name: P.add })).toBeNull()
  })
})

describe('资产模型', () => {
  const model = (code: string, name: string, extra = {}) => ({
    code,
    name,
    description: `${name}的说明`,
    fields: [{ key: 'name', name: '名称', description: '' }],
    relations: [],
    count: 1,
    ...extra,
  })
  const models = [
    model('host', '主机', {
      count: 3,
      fields: [{ key: 'hostName', name: '主机名', description: '执行时按它寻址' }],
      relations: [{ model: 'module', name: '归属于' }],
    }),
    model('module', '模块'),
  ]

  it('看得到字段、关系和数量，点数量去对应的页面；没有新建和编辑', async () => {
    mountAssets('models', [...READ, 'cmdb.asset:write'], { '/cmdb/models': list(models) })
    const r = await row('主机')
    expect(screen.queryByRole('columnheader', { name: G.cols.actions })).toBeNull()
    fireEvent.click(r.getByRole('button', { name: '主机' }))
    const drawer = await dialog('主机')
    expect(drawer.getByText('执行时按它寻址')).toBeTruthy()
    expect(drawer.getByRole('link', { name: M.count(3) }).getAttribute('href')).toBe(
      '/console/env/lab/assets/hosts',
    )
    fireEvent.click(drawer.getByRole('button', { name: '模块' }))
    expect(await dialog('模块')).toBeTruthy()
  })
})
