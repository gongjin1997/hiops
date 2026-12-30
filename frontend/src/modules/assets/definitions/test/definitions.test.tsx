// 动态分组、进程管理、资产模型（页面设计里的同名小节）：列表、表单、删除、权限
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { type Call, list, mountEnv, refuse } from '@/testing/env'
import { fieldEl } from '@/testing/field'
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
  const WRITE = [...READ, 'cmdb.group:write']
  const group = {
    id: 'g1',
    name: '核心库',
    description: '数据库',
    conditions: [
      { field: 'topologyNode', op: 'equals', value: 'l' },
      { field: 'label', op: 'notEquals', key: 'env', value: 'dev' },
    ],
    hostCount: 2,
  }
  const at = (perms: string[], routes = {}) =>
    mount('groups', perms, {
      '/cmdb/dynamic-groups': list([group]),
      '/cmdb/dynamic-groups/g1/members': list(hosts.filter((h) => ['one', 'two'].includes(h.id))),
      ...routes,
    })

  it('只有资产读取权限时可以看分组，不请求基础数据', async () => {
    const { reads } = at(['cmdb.asset:read'])
    const r = await row(group.name)
    expect(r.getByText(G.matched(2))).toBeTruthy()
    expect(reads('/master-data')).toBe(0)
    expect(screen.queryByRole('button', { name: G.add })).toBeNull()
  })

  it('首次读取动态分组失败时保留重试入口', async () => {
    at(READ, { '/cmdb/dynamic-groups': () => refuse(503) })
    expect(await screen.findByText(msg.common.errors.readFailed)).toBeTruthy()
    expect(screen.queryByText(msg.common.staleRows)).toBeNull()
  })
  it('动态分组删到只剩一页后仍能从旧页码打开最后一页', async () => {
    mount('groups?page=3', READ, { '/cmdb/dynamic-groups': list([group]) })
    expect(await screen.findByText('核心库')).toBeTruthy()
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
    const form = await dialog(G.add)
    expect(form.getByText(G.previewWait)).toBeTruthy()
    fireEvent.click(form.getByRole('button', { name: msg.common.create }))
    expect(await form.findByText(G.required)).toBeTruthy()
    expect(form.getByText(G.valueRequired)).toBeTruthy()
    expect(writes()).toEqual([])
    type('name', ' 新分组 ')
    fireEvent.change(form.getByRole('textbox', { name: G.pattern }), { target: { value: 'free' } })
    expect(await form.findByText('host-free')).toBeTruthy()
    expect(form.getByText(G.matched(1))).toBeTruthy()
    fireEvent.click(form.getByRole('button', { name: msg.common.create }))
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

  it('条件改变立即清空旧命中，等待预览时只显示当前条件的结果', async () => {
    let finish!: () => void
    const pending = new Promise<void>((resolve) => {
      finish = resolve
    })
    let calls = 0
    at(WRITE, {
      'POST /cmdb/dynamic-groups/preview': async () => {
        if (++calls === 1) return list(hosts.filter((h) => h.id === 'free'))
        await pending
        return list(hosts.filter((h) => h.id === 'one'))
      },
    })
    await row('核心库')
    fireEvent.click(screen.getByRole('button', { name: G.add }))
    const form = await dialog(G.add)
    const change = (value: string) =>
      fireEvent.change(form.getByRole('textbox', { name: G.pattern }), { target: { value } })
    change('free')
    expect(await form.findByText('host-free')).toBeTruthy()
    try {
      change('o')
      // Form.useWatch 合并到下一轮通知。名单要在下一次网络请求前消失。
      await waitFor(() => expect(form.queryByText('host-free')).toBeNull())
      expect(calls).toBe(1)
      expect(form.queryByText(G.matched(1))).toBeNull()
      change('one')
      await waitFor(() => expect(calls).toBe(2))
      expect(form.queryByText('host-free')).toBeNull()
    } finally {
      finish()
    }
    expect(await form.findByText('host-one')).toBeTruthy()
    expect(calls).toBe(2)
  })

  it('换字段以后原来的值清掉，有固定取值的从列表里选', async () => {
    at(WRITE, { 'POST /cmdb/dynamic-groups/preview': list([]) })
    fireEvent.click((await row('核心库')).getByRole('button', { name: msg.common.edit }))
    const form = await dialog(G.editTitle('核心库'))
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
    fireEvent.click((await row('网关')).getByRole('button', { name: msg.common.edit }))
    const form = await dialog(P.editTitle('网关'))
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
    await dialog(P.editTitle('网关'))
    grant(READ)
    await closed()
    expect(screen.queryByRole('button', { name: P.add })).toBeNull()
  })
})

describe('内置资产模型', () => {
  const models = [
    {
      code: 'host',
      name: '主机',
      count: 3,
      description: '主机资产',
      fields: [{ key: 'hostName', name: '主机名', description: '执行时按它寻址' }],
      relations: [{ model: 'module', name: '归属于' }],
    },
    { code: 'module', name: '模块', count: 1, description: '业务模块', fields: [], relations: [] },
  ]
  it('只读展示内置字段、关联模型和实例入口，管理权限也不能修改模型', async () => {
    const { reads, writes } = mount('models', [...READ, 'cmdb.asset:write', 'cmdb.group:write'], {
      '/cmdb/models': list(models),
    })
    const r = await row('主机')
    expect(r.queryByRole('button', { name: msg.common.edit })).toBeNull()
    expect(screen.queryByRole('button', { name: /新建/ })).toBeNull()
    fireEvent.click(r.getByRole('button', { name: '主机' }))
    const drawer = await dialog('主机')
    expect(drawer.getByText('执行时按它寻址')).toBeTruthy()
    expect(drawer.getByRole('link', { name: M.count(3) }).getAttribute('href')).toBe(
      '/console/env/lab/assets/hosts',
    )
    fireEvent.click(drawer.getByRole('button', { name: '模块' }))
    expect(await dialog('模块')).toBeTruthy()
    expect(reads('/cmdb/models')).toBe(1)
    expect(writes()).toEqual([])
  })
})
