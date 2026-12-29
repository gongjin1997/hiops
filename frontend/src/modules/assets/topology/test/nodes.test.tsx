// 业务拓扑的右栏和节点操作（页面设计「业务拓扑」）：概况、新建、编辑、移动、归入主机、删除
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { item, mountAssets, READ, seen, WRITE } from '../../testing/tree'

const B = msg.assets.topology.business
const main = () => within(document.querySelector<HTMLElement>('[data-split-pane=main]')!)
const type = (name: string, value: string) =>
  fireEvent.change(fieldEl(name)!, { target: { value } })
const dialog = async (name: string) => within(await screen.findByRole('dialog', { name }))
const menu = async (node: string, action: string) => {
  fireEvent.click(within(await seen(node)).getByRole('button'))
  fireEvent.click(await screen.findByRole('menuitem', { name: action }))
}

it('没选节点时写每一层有多少，选中后写上级和说明，下级和主机分两页', async () => {
  const { at } = mountAssets('topology')
  await seen('模块')
  const totals = document.querySelector<HTMLElement>('[data-stat-row]') ?? document.body
  expect(within(totals).getAllByText(msg.assets.hosts.unassigned).length).toBeGreaterThan(0)
  expect(await main().findByRole('button', { name: 'Alpha业务' })).toBeTruthy()
  fireEvent.click(item('集群'))
  expect(await main().findByRole('button', { name: 'Alpha业务' })).toBeTruthy()
  fireEvent.click(main().getByRole('tab', { name: new RegExp(B.facts.host) }))
  expect(await main().findByText('host-one')).toBeTruthy()
  expect(at()).toContain('show=hosts')
  // 最下层没有下级，直接是主机
  fireEvent.click(item('模块'))
  expect(await main().findByText('host-two')).toBeTruthy()
  expect(main().queryByRole('tab')).toBeNull()
})

it('在节点下新建：层级自动往下走一层，保存后选中它', async () => {
  const { writes, at } = mountAssets('topology', WRITE, {
    'POST /cmdb/topology': { id: 'new', name: '支付' },
  })
  await menu('Alpha业务', B.addChild)
  const form = await dialog(B.addChildTitle('Alpha业务'))
  fireEvent.click(form.getByRole('button', { name: msg.common.create }))
  expect(await form.findByText(B.required)).toBeTruthy()
  expect(writes()).toEqual([])
  type('name', ' 支付 ')
  type('description', '收单')
  fireEvent.click(form.getByRole('button', { name: msg.common.create }))
  await waitFor(() => expect(at()).toContain('node=new'))
  expect(writes()).toEqual([
    {
      method: 'POST',
      path: '/cmdb/topology',
      body: { name: '支付', parentId: 'p', level: 'cluster', description: '收单' },
    },
  ])
})

it('从根节点新建时换上级按新位置推荐层级，手工选择的层级不被覆盖', async () => {
  const { writes } = mountAssets('topology', WRITE, { 'POST /cmdb/topology': { id: 'new' } })
  await seen('Alpha业务')
  fireEvent.click(screen.getByRole('button', { name: B.add }))
  const form = await dialog(B.add)
  const select = async (label: string, choice: string) => {
    fireEvent.mouseDown(form.getByRole('combobox', { name: label }))
    fireEvent.click(await screen.findByRole('option', { name: choice }))
  }
  await select(B.facts.parent, 'Alpha业务')
  expect(form.getByText(B.levels.cluster)).toBeTruthy()
  await select(B.facts.parent, 'Alpha业务 / 集群')
  expect(form.getByText(B.levels.module)).toBeTruthy()
  await select(B.level, B.levels.business)
  await select(B.facts.parent, 'Beta业务')
  type('name', '手工选择层级')
  fireEvent.click(form.getByRole('button', { name: msg.common.create }))
  await waitFor(() => expect(writes()[0]?.body).toMatchObject({ parentId: 'b', level: 'business' }))
})

it('编辑可以换上级，不能选自己和自己的下级；带上打开时看到的更新时间', async () => {
  const { writes } = mountAssets('topology', WRITE, { 'PUT /cmdb/topology/c': { id: 'c' } })
  await menu('集群', msg.common.edit)
  const form = await dialog(B.editTitle('集群'))
  fireEvent.mouseDown(form.getByRole('combobox', { name: B.facts.parent }))
  await screen.findByRole('listbox')
  expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(['Alpha业务', 'Beta业务'])
  fireEvent.click(screen.getByRole('option', { name: 'Beta业务' }))
  type('name', '主集群')
  fireEvent.click(form.getByRole('button', { name: msg.common.save }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes()).toEqual([
    {
      method: 'PUT',
      path: '/cmdb/topology/c',
      body: {
        name: '主集群',
        parentId: 'b',
        level: 'cluster',
        description: '',
        expectedUpdatedAt: '2026-10-01T08:00:00Z',
      },
    },
  ])
})

it('服务端拒绝时原因写在表单里，填的内容保留', async () => {
  const why = '同一层已经有这个名称'
  mountAssets('topology', WRITE, {
    'PUT /cmdb/topology/p': () => refuse(422, '名称重复', { name: why }),
  })
  await menu('Alpha业务', msg.common.edit)
  const form = await dialog(B.editTitle('Alpha业务'))
  type('name', 'Beta业务')
  fireEvent.click(form.getByRole('button', { name: msg.common.save }))
  expect(await form.findByText(why)).toBeTruthy()
  await expectFieldFocus('name')
  expect(fieldEl('name')!.value).toBe('Beta业务')
})

it('归入主机：按所选主机提交，写明归了几台', async () => {
  const { writes } = mountAssets('topology?node=b', WRITE, {
    'POST /hosts/batch-assign': { changed: 1 },
  })
  await seen('模块')
  fireEvent.click(await main().findByRole('button', { name: B.addHosts }))
  const form = await dialog(B.addHostsTitle('Beta业务'))
  fireEvent.click(form.getByRole('button', { name: B.addHosts }))
  expect(await form.findByText(B.addHostsNone)).toBeTruthy()
  expect(writes()).toEqual([])
  fireEvent.click(form.getByRole('button', { name: /选择主机/ }))
  const picker = within((await screen.findAllByRole('dialog')).at(-1)!)
  fireEvent.click(
    within((await picker.findByText('host-free')).closest('tr')!).getByRole('checkbox'),
  )
  fireEvent.click(picker.getByRole('button', { name: msg.common.ok }))
  fireEvent.click(form.getByRole('button', { name: B.addHosts }))
  expect(await screen.findByText(B.addHostsDone(1, 'Beta业务'))).toBeTruthy()
  expect(writes()).toEqual([
    {
      method: 'POST',
      path: '/hosts/batch-assign',
      body: { hosts: [{ id: 'free', revision: 1 }], topologyNodeId: 'b' },
    },
  ])
})

it('删除先确认；有主机的删不掉，原因留在确认框里，树不变', async () => {
  const why = '节点下还有 2 台主机，先移走再删除'
  let blocked = true
  const { writes, at } = mountAssets('topology?node=l', WRITE, {
    'DELETE /cmdb/topology/l': () => (blocked ? refuse(409, why) : { deleted: true, id: 'l' }),
  })
  await menu('模块', msg.common.delete)
  const ask = await dialog(B.removeTitle('模块'))
  fireEvent.click(ask.getByRole('button', { name: msg.common.delete }))
  expect(await ask.findByText(why)).toBeTruthy()
  expect(screen.getByRole('treeitem', { name: '模块', hidden: true })).toBeTruthy()
  blocked = false
  fireEvent.click(ask.getByRole('button', { name: msg.common.delete }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await waitFor(() => expect(at()).not.toContain('node='))
  expect(writes()).toHaveLength(2)
})

it('最下层的模块没有“新建下级”；收回权限时开着的表单一起撤掉', async () => {
  const { grant } = mountAssets('topology', WRITE)
  fireEvent.click(within(await seen('模块')).getByRole('button'))
  const items = within(await screen.findByRole('menu'))
    .getAllByRole('menuitem')
    .map((m) => m.textContent)
  expect(items).toEqual([msg.common.edit, B.addHosts, msg.common.delete])
  fireEvent.click(screen.getByRole('menuitem', { name: msg.common.edit }))
  await dialog(B.editTitle('模块'))
  grant(READ)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})
