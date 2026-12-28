// 区域规则（页面设计「业务拓扑」）：列表、表单校验、按行报错、启停、删除、重新归类
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { list, refuse } from '@/testing/env'
import { expectFieldFocus, fieldEl } from '@/testing/field'
import { mountAssets, READ } from '../../testing/tree'

const R = msg.assets.topology.rules
const WRITE = [...READ, 'cmdb.region:write']
const rule = {
  id: 'r1',
  name: '华东内网',
  priority: 10,
  enabled: true,
  cidrs: ['10.18.0.0/16', '10.19.0.0/16'],
  hostnamePatterns: ['hd-*'],
  labels: { env: 'prod' },
  regionId: 'r',
  securityZoneId: '',
  topologyNodeId: 'l',
  description: '',
  updatedAt: '2026-10-01T08:00:00Z',
  updatedBy: 'u1',
}
const mount = (perms = WRITE, routes = {}) =>
  mountAssets('topology/rules', perms, { '/region-rules': list([rule]), ...routes })
const type = (name: string, value: string) =>
  fireEvent.change(fieldEl(name)!, { target: { value } })
const row = async () => within((await screen.findByText(rule.name)).closest('tr')!)
const open = async (title: string) => within(await screen.findByRole('dialog', { name: title }))
const save = (form: ReturnType<typeof within>) =>
  fireEvent.click(form.getByRole('button', { name: msg.common.save }))

it('条件多时只写前几条，归类到哪写名称和全路径，不写编号', async () => {
  mount(READ)
  const r = await row()
  expect(r.getByText('10.18.0.0/16')).toBeTruthy()
  expect(r.getByText(R.more(1))).toBeTruthy()
  expect(r.getByText('区域甲')).toBeTruthy()
  expect(r.getByText('Alpha业务 / 集群 / 模块')).toBeTruthy()
  expect(screen.queryByText(R.cols.actions)).toBeNull()
  expect(screen.queryByRole('button', { name: R.add })).toBeNull()
})

it('没写条件、没选归类到哪时不提交；标签写错指出是第几行', async () => {
  const { writes } = mount()
  await row()
  fireEvent.click(screen.getByRole('button', { name: R.add }))
  const form = await open(R.add)
  save(form)
  expect(await form.findByText(R.required)).toBeTruthy()
  expect(form.getByText(R.needCondition)).toBeTruthy()
  expect(form.getByText(R.needTarget)).toBeTruthy()
  type('labels', 'env=prod\nbroken')
  save(form)
  expect(await form.findByText(msg.assets.hosts.form.labelLine('broken'))).toBeTruthy()
  expect(writes()).toEqual([])
})

it('新建：空行原样提交，服务端报的“第几项”就是输入框里的行', async () => {
  const why = '第 3 行不是网段'
  const { writes, answer } = mount(WRITE, {
    'POST /region-rules': () => refuse(422, '规则不合法', { 'cidrs[2]': why }),
  })
  await row()
  fireEvent.click(screen.getByRole('button', { name: R.add }))
  const form = await open(R.add)
  type('name', '新规则')
  type('cidrs', '10.1.0.0/16\n\n10.2')
  fireEvent.mouseDown(form.getByRole('combobox', { name: msg.assets.places.region }))
  fireEvent.click(await screen.findByRole('option', { name: '区域甲' }))
  save(form)
  expect(await form.findByText(why)).toBeTruthy()
  await expectFieldFocus('cidrs')
  answer('POST /region-rules', { ...rule, id: 'r2' })
  type('cidrs', '10.1.0.0/16\n\n10.2.0.0/16')
  save(form)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(writes()).toHaveLength(2)
  expect(writes()[1]!.body).toEqual({
    name: '新规则',
    priority: 100,
    enabled: true,
    cidrs: ['10.1.0.0/16', '', '10.2.0.0/16'],
    hostnamePatterns: [''],
    labels: {},
    regionId: 'r',
    description: '',
  })
})

it('编辑时换成安全域，区域跟着它走；列表里只写安全域，名称里带着区域', async () => {
  const zoned = { ...rule, regionId: '', securityZoneId: 'z' }
  const { writes } = mount(WRITE, {
    '/region-rules': list([zoned]),
    'PUT /region-rules/r1': zoned,
  })
  const r = await row()
  expect(r.getByText('区域甲 / 内网')).toBeTruthy()
  fireEvent.click(r.getByRole('button', { name: msg.common.edit }))
  save(await open(R.editTitle))
  await waitFor(() => expect(writes()).toHaveLength(1))
  expect(writes()[0]!.body).toMatchObject({
    securityZoneId: 'z',
    topologyNodeId: 'l',
    labels: { env: 'prod' },
  })
})

it('启停直接生效，其他内容不变；删除先确认', async () => {
  const { writes } = mount(WRITE, {
    'PUT /region-rules/r1': { ...rule, enabled: false },
    'DELETE /region-rules/r1': { deleted: 'r1' },
  })
  const more = async (label: string) => {
    fireEvent.click((await row()).getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: label }))
  }
  // 停用不危险，直接摆在行里
  fireEvent.click((await row()).getByRole('button', { name: R.disable }))
  expect(await screen.findByText(R.disabledDone)).toBeTruthy()
  expect(writes()[0]!.body).toMatchObject({ name: rule.name, enabled: false, cidrs: rule.cidrs })
  await more(msg.common.delete)
  const ask = await open(R.removeTitle(rule.name))
  expect(writes()).toHaveLength(1)
  fireEvent.click(ask.getByRole('button', { name: msg.common.delete }))
  await waitFor(() => expect(writes()).toHaveLength(2))
  expect(writes()[1]).toMatchObject({ method: 'DELETE', path: '/region-rules/r1' })
})

it('重新归类先看清楚改哪几台、从哪到哪，应用时才写', async () => {
  const place = { region: '', securityZone: '', topologyNode: '模块' }
  const report = {
    totalHosts: 3,
    matchedHosts: 2,
    items: [
      {
        hostId: 'free',
        hostName: 'host-free',
        address: '192.0.2.1',
        ruleName: rule.name,
        before: place,
        after: { ...place, region: '区域甲' },
      },
    ],
  }
  const { writes } = mount(WRITE, {
    'POST /region-rules/reclassify/preview': report,
    'POST /region-rules/reclassify/apply': report,
  })
  await row()
  fireEvent.click(screen.getByRole('button', { name: R.reclassify }))
  const modal = await open(R.reclassify)
  expect(await modal.findByText(R.previewIntro(3, 2, 1))).toBeTruthy()
  const changed = within(modal.getByText('host-free').closest('tr')!)
  expect(changed.getByText(R.blank)).toBeTruthy()
  expect(changed.getByText('区域甲')).toBeTruthy()
  // 没变的归属不列
  expect(changed.queryByText(/模块/)).toBeNull()
  fireEvent.click(modal.getByRole('button', { name: R.apply }))
  expect(await screen.findByText(R.applied(1))).toBeTruthy()
  expect(writes()).toHaveLength(2)
})

it('没有主机要改时说明，只能关掉', async () => {
  mount(WRITE, {
    'POST /region-rules/reclassify/preview': { totalHosts: 3, matchedHosts: 0, items: [] },
  })
  await row()
  fireEvent.click(screen.getByRole('button', { name: R.reclassify }))
  const modal = await open(R.reclassify)
  expect(await modal.findByText(R.previewEmpty)).toBeTruthy()
  expect(modal.queryByRole('button', { name: R.apply })).toBeNull()
})
