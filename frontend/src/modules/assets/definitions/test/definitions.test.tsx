// 动态分组、进程管理、资产模型（页面设计里的同名小节）：列表、表单、删除、权限
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { type Call, list, mountEnv, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { hosts, master, nodes } from '../../testing/tree'
import { Component } from '../../routes'

const G = msg.assets.groups
const P = msg.assets.processes
const M = msg.assets.models
const READ = ['cmdb.asset:read', 'config.item:read']

const mount = (at: string, perms: string[], routes = {}) =>
  mountEnv({
    page: Component,
    at: `assets/${at}`,
    perms,
    routes: {
      '/hosts': list(hosts),
      '/cmdb/topology': list(nodes),
      '/master-data': list(master),
      ...routes,
    },
  })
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
  const WRITE = [...READ, 'cmdb.model:write']
  const group = {
    id: 'g1',
    name: '核心库',
    description: '数据库',
    conditions: [
      { field: 'topologyNode', op: 'equals', value: 'l' },
      { field: 'label', op: 'notEquals', key: 'env', value: 'dev' },
    ],
    matchedCount: 2,
  }
  const at = (perms: string[], routes = {}) =>
    mount('groups', perms, {
      '/cmdb/dynamic-groups': list([group]),
      '/cmdb/dynamic-groups/g1/members': list(hosts.filter((h) => ['one', 'two'].includes(h.id))),
      ...routes,
    })

  it('条件写成一句话，节点写名称不写编号；点名称看命中的主机', async () => {
    const { reads } = at(READ)
    const r = await row('核心库')
    expect(r.getByText(/业务节点 是 .*模块/)).toBeTruthy()
    expect(r.getByText('标签 env 不是 dev')).toBeTruthy()
    expect(r.getByText(G.matched(2))).toBeTruthy()
    expect(screen.queryByRole('button', { name: G.add })).toBeNull()
    expect(reads('/hosts')).toBe(0)
    expect(reads('/cmdb/dynamic-groups/g1/members')).toBe(0)
    fireEvent.click(r.getByRole('button', { name: '核心库' }))
    const drawer = await dialog(G.hostsTitle('核心库'))
    expect((await drawer.findByRole('link', { name: 'host-one' })).getAttribute('href')).toBe(
      '/console/env/lab/assets/hosts/one',
    )
    expect(drawer.queryByText('host-free')).toBeNull()
    expect(reads('/cmdb/dynamic-groups/g1/members')).toBe(1)
    expect(reads('/hosts')).toBe(0)
  })

  it('填条件时随时看到会圈定哪些主机；条件没填完不查也不能保存', async () => {
    const { writes } = at(WRITE, {
      'POST /cmdb/dynamic-groups/preview': list(hosts.filter((h) => h.id === 'free')),
      'POST /cmdb/dynamic-groups': group,
    })
    await row('核心库')
    fireEvent.click(screen.getByRole('button', { name: G.add }))
    const form = await dialog(G.addTitle)
    expect(form.getByText(G.previewWait)).toBeTruthy()
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    expect(await form.findByText(G.required)).toBeTruthy()
    expect(form.getByText(G.valueRequired)).toBeTruthy()
    expect(writes()).toEqual([])
    type('name', ' 新分组 ')
    fireEvent.change(form.getByRole('textbox', { name: G.pattern }), { target: { value: 'free' } })
    expect(await form.findByText('host-free')).toBeTruthy()
    expect(form.getByText(G.previewCount(1))).toBeTruthy()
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
    at(WRITE, { 'POST /cmdb/dynamic-groups/preview': list([]) })
    fireEvent.click((await row('核心库')).getByRole('button', { name: G.edit }))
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
    fireEvent.click(await screen.findByRole('menuitem', { name: G.remove }))
    const ask = await dialog(G.removeTitle('核心库'))
    fireEvent.click(ask.getByRole('button', { name: G.remove }))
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
    mount(`processes${query}`, perms, { '/cmdb/processes': list(processes), ...routes })

  it('写明几台在运行、几台没找到；按运行情况筛选', async () => {
    const path = '/cmdb/processes'
    const { go, lastQuery } = at(READ, {
      [path]: ({ query }: Call) =>
        list(query.get('filter[state]') === 'missing' ? processes.slice(0, 1) : processes),
    })
    const r = await row('网关')
    for (const state of ['running', 'missing', 'unknown'] as const)
      expect(r.getByText(new RegExp(msg.status.process[state])).textContent).toContain('1')
    expect((await row('调度')).getByText(P.noHosts)).toBeTruthy()
    await go('assets/processes?state=missing')
    await waitFor(() => expect(screen.queryByText('调度')).toBeNull())
    fireEvent.click((await row('网关')).getByRole('button', { name: '网关' }))
    expect(lastQuery(path)['filter[state]']).toBe('missing')
    const drawer = await dialog(P.hostsTitle('网关'))
    expect(drawer.getByRole('link', { name: 'host-two' }).getAttribute('href')).toBe(
      '/console/env/lab/assets/hosts/two/processes',
    )
  })

  it('翻到第 22 页后按全部匹配项导出，抽屉复用当前页', async () => {
    const path = '/cmdb/processes'
    const { calls, reads, lastQuery, writes } = at(
      READ,
      {
        [path]: { items: [processes[0]], total: 211 },
        ['POST ' + path + '/export']: () => refuse(422, '导出服务不可用'),
      },
      '?q=nginx&state=running&page=22&pageSize=10',
    )
    const gateway = await row('网关')
    const filter = { q: 'nginx', 'filter[state]': 'running' }
    expect(lastQuery(path)).toEqual({ ...filter, page: '22', pageSize: '10' })
    fireEvent.click(gateway.getByRole('button', { name: '网关' }))
    const drawer = await dialog(P.hostsTitle('网关'))
    expect(drawer.getByText('host-two')).toBeTruthy()
    expect(reads(path)).toBe(1)
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    await closed()
    fireEvent.click(screen.getByRole('button', { name: msg.common.more }))
    fireEvent.click(await screen.findByRole('menuitem', { name: msg.sheet.exportAll }))
    await waitFor(() => expect(writes()).toHaveLength(1))
    expect(writes()[0]).toEqual({ method: 'POST', path: path + '/export', body: {} })
    expect(Object.fromEntries(calls.find((c) => c.path === path + '/export')!.query)).toEqual(
      filter,
    )
  })

  it('编辑时按主机编号提交；端口超范围不提交，填的内容不改', async () => {
    const { writes } = at(WRITE, { 'PUT /cmdb/processes/p1': processes[0] })
    fireEvent.click((await row('网关')).getByRole('button', { name: P.edit }))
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
    fireEvent.click((await row('网关')).getByRole('button', { name: P.edit }))
    await dialog(P.editTitle)
    grant(READ)
    await closed()
    expect(screen.queryByRole('button', { name: P.add })).toBeNull()
  })
})

describe('资产模型', () => {
  const WRITE = [...READ, 'cmdb.model:write']
  const models = [
    {
      id: 'm_host',
      code: 'm_host',
      name: '主机',
      groupName: '资源',
      builtin: true,
      instances: 3,
      fields: [{ key: 'hostName', name: '主机名', description: '执行时按它寻址' }],
      relations: [{ model: 'm_module', name: '归属于' }],
    },
    { id: 'm_module', code: 'm_module', name: '模块', groupName: '业务', builtin: true },
    { id: 'x1', code: 'switch', name: '交换机', groupName: '资源', builtin: false },
  ]
  const at = (perms: string[], routes = {}) =>
    mount('models', perms, { '/cmdb/models': list(models), ...routes })

  it('内置模型看得到字段、关系和实例在哪，没有编辑', async () => {
    at(WRITE)
    const r = await row('主机')
    expect(r.getByText(M.builtin)).toBeTruthy()
    expect(r.queryByRole('button', { name: M.edit })).toBeNull()
    fireEvent.click(r.getByRole('button', { name: '主机' }))
    const drawer = await dialog('主机')
    expect(drawer.getByText('执行时按它寻址')).toBeTruthy()
    expect(drawer.getByRole('link', { name: M.count(3) }).getAttribute('href')).toBe(
      '/console/env/lab/assets/hosts',
    )
    fireEvent.click(drawer.getByRole('button', { name: '模块' }))
    expect(await dialog('模块')).toBeTruthy()
  })

  it('只请求匹配的一页，展开跨页关系时只补内置模型', async () => {
    const path = '/cmdb/models'
    const { reads, lastQuery } = mount('models?q=主机&group=资源&page=2&pageSize=10', READ, {
      [path]: ({ query }: Call) =>
        query.get('filter[builtin]') === 'true'
          ? list(models.slice(0, 2))
          : { items: [models[0]], total: 212, groups: ['资源', '业务'] },
    })
    const host = await row('主机')
    expect(reads(path)).toBe(1)
    expect(lastQuery(path)).toEqual({
      q: '主机',
      'filter[group]': '资源',
      page: '2',
      pageSize: '10',
    })
    fireEvent.click(host.getByRole('button', { name: '主机' }))
    const drawer = await dialog('主机')
    fireEvent.click(await drawer.findByRole('button', { name: '模块' }))
    expect(await dialog('模块')).toBeTruthy()
    expect(reads(path)).toBe(2)
    expect(lastQuery(path)).toEqual({ 'filter[builtin]': 'true' })
  })

  it('分享的页码超出结果范围时回到最后一页', async () => {
    const path = '/cmdb/models'
    const { reads, lastQuery } = mount('models?page=4&pageSize=10', READ, {
      [path]: ({ query }: Call) => ({
        total: 13,
        items: query.get('page') === '2' ? [models[2]] : [],
        groups: ['资源'],
      }),
    })
    await row('交换机')
    expect(reads(path)).toBe(2)
    expect(lastQuery(path).page).toBe('2')
  })

  it('新建：编码写法在页面上先核对，服务端说编码重复时对到字段', async () => {
    const why = '编码已经被别的模型用了'
    const { writes } = at(WRITE, {
      'POST /cmdb/models': () => refuse(422, '不能保存', { code: why }),
    })
    await row('交换机')
    fireEvent.click(screen.getByRole('button', { name: M.add }))
    const form = await dialog(M.addTitle)
    type('name', '路由器')
    type('code', '1-router')
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    expect(await form.findByText(M.invalidCode)).toBeTruthy()
    expect(writes()).toEqual([])
    type('code', 'switch')
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    expect(await form.findByText(why)).toBeTruthy()
    await expectFieldFocus('code')
    expect(writes()[0]!.body).toEqual({
      name: '路由器',
      code: 'switch',
      groupName: '',
      description: '',
    })
  })

  it('修改名称时只读原有模型编码', async () => {
    const { writes } = at(WRITE)
    const item = await row('交换机')
    fireEvent.click(item.getByRole('button', { name: M.edit }))
    const form = await dialog(M.editTitle)
    expect(fieldEl('code')?.hasAttribute('readonly')).toBe(true)
    type('name', '边缘交换机')
    fireEvent.click(form.getByRole('button', { name: msg.common.save }))
    await closed()
    expect(writes()[0]?.body).toMatchObject({ name: '边缘交换机', code: 'switch' })
  })

  it('只读成员没有新建和操作列', async () => {
    at(READ)
    await row('交换机')
    expect(screen.queryByRole('button', { name: M.add })).toBeNull()
    expect(screen.queryByRole('columnheader', { name: M.cols.actions })).toBeNull()
  })
})
