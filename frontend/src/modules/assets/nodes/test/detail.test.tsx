// 节点详情（页面设计「执行节点」）：概览、Agent 维护、本地服务、节点间连通
import { describe, expect, it } from 'vitest'
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { msg } from '@/i18n'
import { accepted, list, mountEnv, refuse } from '@/testing/env'
import { fieldEl } from '@/testing/field'
import { assetKeys } from '../../api'
import { Component } from '../../routes'

const N = msg.assets.nodes
const READ = ['node.agent:read']
const ADMIN = [...READ, 'node.agent:write', 'node.service:control']
const node = (id: string, name: string, extra: object = {}) => ({
  id,
  projectId: 'lab',
  name,
  address: '10.0.0.1',
  status: 'online',
  agentVersion: '1.0.0',
  lastSeen: '2026-12-19T01:00:00Z',
  ...extra,
})
const nodes = [
  node('src', '源节点'),
  node('dst-a', '甲节点', { address: '10.0.0.2' }),
  node('dst-b', '乙节点', { address: '10.0.0.3', status: 'offline' }),
  node('off', '停用节点', { disabledAt: '2026-01-01T00:00:00Z' }),
  node('bare', '无地址节点', { address: '' }),
  node('far', '别处节点', { projectId: 'other' }),
]
const pane = '[data-split-pane=main]'
const mount = async (at: string, perms = READ, routes = {}) => {
  const app = mountEnv({
    page: Component,
    at: `assets/nodes/agents/${at}`,
    perms,
    routes: { '/nodes': list(nodes), '/nodes/*/managed-files': { managedFiles: [] }, ...routes },
  })
  // 整页加载也是左右两栏，左栏有字才是读到了节点
  await waitFor(() =>
    expect(document.querySelector('[data-split-pane=side]')?.textContent).toBeTruthy(),
  )
  return app
}
const main = () => within(document.querySelector<HTMLElement>(pane)!)
const ask = async (title: string) => within(await screen.findByRole('dialog', { name: title }))

describe('概览', () => {
  const D = N.detail
  it('写明对应的主机、版本和平台装的应用', async () => {
    const app = await mount('src', [...READ, 'cmdb.asset:read'], {
      '/nodes': list([node('src', '源节点', { hostId: 'h1', hostName: 'web-01' })]),
      '/nodes/src/runtime': { version: '1.0.1', revision: 'abc1234' },
      '/nodes/src/managed-files': {
        nodeId: 'src',
        managedFiles: [
          {
            application: 'erp',
            status: 'present',
            artifactBytes: 2048,
            configurationBytes: 10,
          },
          { application: 'hcm', status: 'absent', artifactBytes: 0 },
        ],
      },
    })
    const host = await screen.findByRole('link', { name: 'web-01' })
    expect(app.reads('/hosts')).toBe(0)
    expect(app.lastQuery('/nodes')).toEqual({ nodeId: 'src' })
    expect(host.getAttribute('href')).toBe('/console/env/lab/assets/hosts/h1')
    expect(await main().findByText('1.0.1')).toBeTruthy()
    expect(await main().findByText('erp')).toBeTruthy()
    expect(main().getByText(msg.status.managedFile.present)).toBeTruthy()
    expect(main().getByText(msg.status.managedFile.absent)).toBeTruthy()
  })

  it('没有最近上报时用列表里记下的版本，并说明不知道文件是否齐全', async () => {
    await mount('src', READ, {
      '/nodes/src/runtime': () => refuse(404),
      '/nodes/src/managed-files': () => refuse(404),
    })
    expect(await main().findByText(D.filesStale)).toBeTruthy()
    expect(main().getByText('1.0.0')).toBeTruthy()
    expect(screen.queryByText(D.host)).toBeNull()
  })

  it.each([403, 404])('重新读取返回 %d 时收起上一份节点和写操作', async (status) => {
    let failed = false
    const { client } = await mount('src', ADMIN, {
      '/nodes': () => (failed ? refuse(status, '节点无法访问') : list(nodes)),
      '/nodes/src/runtime': { version: '1.0.0' },
    })
    expect(await screen.findByRole('button', { name: N.agents.rotate })).toBeTruthy()
    failed = true
    await act(() =>
      client.refetchQueries({ queryKey: [...assetKeys.nodes('lab'), 'src'], exact: true }),
    )
    await waitFor(() => expect(screen.queryByText('源节点')).toBeNull())
    expect(screen.queryByRole('button', { name: N.agents.rotate })).toBeNull()
    if (status === 404)
      expect(screen.getByRole('button', { name: new RegExp(D.list) })).toBeTruthy()
    else expect(screen.getByText('节点无法访问')).toBeTruthy()
  })

  it('刷新失败时说明读到的是上次内容，重试后显示最新节点', async () => {
    let state = 'ready'
    const { client } = await mount('src', READ, {
      '/nodes': () =>
        state === 'error'
          ? refuse(503)
          : list([node('src', state === 'ready' ? '源节点' : '新节点')]),
      '/nodes/src/runtime': { version: '1.0.0' },
    })
    expect(await screen.findByText('源节点')).toBeTruthy()
    state = 'error'
    await act(() =>
      client.refetchQueries({ queryKey: [...assetKeys.nodes('lab'), 'src'], exact: true }),
    )
    expect(await screen.findByText(msg.common.staleRows)).toBeTruthy()
    expect(screen.getByText('源节点')).toBeTruthy()
    state = 'fresh'
    fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
    expect(await screen.findByText('新节点')).toBeTruthy()
    expect(screen.queryByText(msg.common.staleRows)).toBeNull()
  })

  it('停用、离线、不存在和写错的分区各有说明', async () => {
    const { go } = await mount('off')
    expect(await screen.findByText(/停用，不再领取任务/)).toBeTruthy()
    await go('assets/nodes/agents/dst-b')
    expect(await screen.findByText(D.offlineNote)).toBeTruthy()
    expect(await main().findByText(D.filesNone)).toBeTruthy()
    // 别的环境的节点等于不存在
    await go('assets/nodes/agents/far')
    expect(await screen.findByRole('button', { name: new RegExp(D.list) })).toBeTruthy()
    await go('assets/nodes/agents/src/nope')
    await waitFor(() => expect(screen.queryByText('源节点')).toBeNull())
  })
})

describe('Agent 维护', () => {
  const M = N.maintain
  const path = '/nodes/src/provision'
  const sha = 'a'.repeat(64)
  const work = (id: string, action: string, status: string) => ({
    id,
    action,
    status,
    version: action === 'uninstall' ? undefined : '1.0.0',
    actor: '管理员',
    createdAt: '2026-12-19T01:00:00Z',
  })
  const state = (items: object[] = [work('w1', 'install', 'succeeded')]) => ({
    nodeId: 'src',
    candidates: ['1.0.0', '1.0.1'].map((version) => ({
      version,
      sha256: sha,
      receivedAt: '2026-12-19T01:00:00Z',
    })),
    items,
  })
  it('维护资料首次读取失败只提示一次，重试成功后才显示操作', async () => {
    const { answer } = await mount('src/maintenance', ADMIN, { [path]: () => refuse(503) })
    expect(await main().findByText(msg.common.errors.readFailed)).toBeTruthy()
    expect(main().queryByText(M.noCandidates)).toBeNull()
    expect(main().queryByText(M.noHistory)).toBeNull()
    expect(main().queryByRole('button', { name: M.uninstall })).toBeNull()
    answer(path, state())
    fireEvent.click(main().getByRole('button', { name: msg.common.retry }))
    expect(await main().findByRole('button', { name: M.uninstall })).toBeTruthy()
  })

  const row = async (version: string) => {
    const cells = await main().findAllByText(version)
    return within(cells[0]!.closest('tr')!)
  }

  it('版本从节点下载好的里面选，正在运行的不能再升级', async () => {
    const { writes, answer } = await mount('src/maintenance', ADMIN, {
      [path]: state(),
      [`POST ${path}`]: () => {
        answer(path, state([work('w2', 'upgrade', 'queued'), work('w1', 'install', 'succeeded')]))
        return accepted({ id: 'w2' })
      },
    })
    const current = await row('1.0.0')
    expect(current.getByText(M.current)).toBeTruthy()
    expect(
      current.getByRole('button', { name: M.actions.upgrade }).getAttribute('aria-disabled') ??
        String(
          current.getByRole<HTMLButtonElement>('button', { name: M.actions.upgrade }).disabled,
        ),
    ).toBe('true')
    fireEvent.click((await row('1.0.1')).getByRole('button', { name: M.actions.upgrade }))
    fireEvent.click(
      (await ask(M.upgradeTitle('源节点', '1.0.1'))).getByRole('button', {
        name: M.actions.upgrade,
      }),
    )
    expect(await main().findByText(msg.status.nodeMaintenance.queued)).toBeTruthy()
    expect(writes()).toEqual([
      { method: 'POST', path, body: { action: 'upgrade', version: '1.0.1' } },
    ])
  })

  it('卸载不带版本：服务端不收', async () => {
    const { writes } = await mount('src/maintenance', ADMIN, {
      [path]: state(),
      [`POST ${path}`]: () => accepted({ id: 'w2' }),
    })
    fireEvent.click(await main().findByRole('button', { name: M.uninstall }))
    fireEvent.click(
      (await ask(M.uninstallTitle('源节点'))).getByRole('button', { name: M.actions.uninstall }),
    )
    await waitFor(() =>
      expect(writes()).toEqual([{ method: 'POST', path, body: { action: 'uninstall' } }]),
    )
  })

  it('卸载之后给的是“安装”，不能再卸载', async () => {
    await mount('src/maintenance', ADMIN, { [path]: state([work('w1', 'uninstall', 'succeeded')]) })
    expect((await row('1.0.1')).getByRole('button', { name: M.actions.install })).toBeTruthy()
    expect(main().queryByRole('button', { name: M.uninstall })).toBeNull()
  })

  it('只读成员看得到版本和记录，没有操作', async () => {
    await mount('src/maintenance', READ, { [path]: state() })
    await row('1.0.1')
    expect(main().getByText('管理员')).toBeTruthy()
    expect(main().queryByRole('button', { name: M.actions.upgrade })).toBeNull()
    expect(main().queryByRole('button', { name: M.uninstall })).toBeNull()
  })
})

describe('本地服务', () => {
  const S = N.service
  const path = '/nodes/src/lifecycle'
  it('本地服务首次读取失败时不显示空提示或控制按钮', async () => {
    await mount('src/service', ADMIN, { [path]: () => refuse(503) })
    expect(await main().findByText(msg.common.errors.readFailed)).toBeTruthy()
    expect(main().queryByText(S.empty)).toBeNull()
    for (const name of Object.values(S.actions))
      expect(main().queryByRole('button', { name })).toBeNull()
  })
  const op = (id: string, action: string, status: string, state?: string) => ({
    id,
    nodeId: 'src',
    application: 'lab',
    action,
    status,
    state,
    actor: '管理员',
    createdAt: '2026-12-19T01:00:00Z',
  })
  const old = op('o1', 'status', 'succeeded', 'active')
  const button = (name: string) => main().getByRole<HTMLButtonElement>('button', { name })

  it('提交后等节点回执：没结束时按钮不可用，回执后显示结果', async () => {
    const { writes, answer, reads } = await mount('src/service', ADMIN, {
      [path]: { nodeId: 'src', items: [old] },
      'POST /node-lifecycle': () => {
        answer(path, () => ({
          nodeId: 'src',
          items: [
            reads(path) < 4
              ? op('o2', 'start', 'queued')
              : op('o2', 'start', 'succeeded', 'active'),
            old,
          ],
        }))
        return accepted({ id: 'o2' })
      },
    })
    await main().findByText('管理员')
    fireEvent.click(button(S.actions.start!))
    expect(await main().findByText(S.pending)).toBeTruthy()
    expect(button(S.actions.stop!).disabled).toBe(true)
    await waitFor(() => expect(button(S.actions.stop!).disabled).toBe(false), { timeout: 5000 })
    expect(writes()).toEqual([
      { method: 'POST', path: '/node-lifecycle', body: { nodeId: 'src', action: 'start' } },
    ])
  })

  it('停止要先确认；服务端拒绝时显示原因', async () => {
    const { writes } = await mount('src/service', ADMIN, {
      [path]: { nodeId: 'src', items: [old] },
      'POST /node-lifecycle': () => refuse(403, '本地服务控制需要当前环境管理员权限'),
    })
    await main().findByText('管理员')
    fireEvent.click(button(S.actions.stop!))
    const dialog = await ask(S.stopTitle('源节点'))
    expect(writes()).toEqual([])
    fireEvent.click(dialog.getByRole('button', { name: S.actions.stop }))
    expect(await dialog.findByText('本地服务控制需要当前环境管理员权限')).toBeTruthy()
  })

  it('只读成员看得到最近动作，没有提交按钮', async () => {
    await mount('src/service', READ, { [path]: { nodeId: 'src', items: [old] } })
    expect(await main().findByText('管理员')).toBeTruthy()
    expect(main().getByText(msg.status.serviceUnit.active)).toBeTruthy()
    for (const name of Object.values(S.actions))
      expect(main().queryByRole('button', { name })).toBeNull()
  })
})

describe('节点间连通', () => {
  const P = N.peer
  const path = '/nodes/src/peer-permits'
  it('许可列表没有读到时不把错误当成空列表', async () => {
    await mount('src/peers', ADMIN, { [path]: () => refuse(503) })
    expect(await main().findByText(msg.common.errors.readFailed)).toBeTruthy()
    expect(main().queryByText(P.empty)).toBeNull()
    expect(main().queryByRole('button', { name: P.grant })).toBeNull()
  })

  const permit = (target: string, name: string, address: string, port: number, extra = {}) => ({
    targetNode: target,
    targetName: name,
    targetAddress: address,
    port,
    createdBy: 'admin',
    createdAt: '2026-12-19T01:00:00Z',
    ...extra,
  })
  const checked = {
    lastProbeId: 'p0',
    lastStatus: 'reachable',
    lastCheckedAt: '2026-12-19T02:00:00Z',
  }
  const permits = (b: object = {}, sourceOnline = true) => ({
    sourceNode: 'src',
    sourceOnline,
    items: [
      permit('dst-a', '甲节点', '10.0.0.2', 443, checked),
      permit('dst-b', '乙节点', '10.0.0.3', 22, b),
    ],
  })
  const row = async (name: string) => within((await main().findByText(name)).closest('tr')!)

  it('按许可发起检查，读到结果后刷新许可表', async () => {
    let probes = 0
    const { writes, answer } = await mount('src/peers', ADMIN, {
      [path]: permits(),
      'POST /nodes/src/peer-probes': () => accepted({ id: 'p1', status: 'queued' }),
      '/peer-probes/p1': () => {
        if (++probes < 2) return { id: 'p1', status: 'queued' }
        answer(path, permits({ ...checked, lastProbeId: 'p1', lastStatus: 'unreachable' }))
        return { id: 'p1', status: 'unreachable' }
      },
    })
    expect((await row('乙节点')).getByText(P.never)).toBeTruthy()
    fireEvent.click((await row('乙节点')).getByRole('button', { name: P.check }))
    expect(await (await row('乙节点')).findByText(msg.status.peerProbe.queued)).toBeTruthy()
    expect(
      await (
        await row('乙节点')
      ).findByText(msg.status.peerProbe.unreachable, {}, { timeout: 4000 }),
    ).toBeTruthy()
    expect(writes()).toEqual([
      { method: 'POST', path: '/nodes/src/peer-probes', body: { targetNode: 'dst-b', port: 22 } },
    ])
  })

  it('目标只列同环境其他可用、有地址的节点；没填端口不提交', async () => {
    const { writes } = await mount('src/peers', ADMIN, { [path]: permits() })
    await row('甲节点')
    fireEvent.click(main().getByRole('button', { name: P.grant }))
    const form = await ask(P.grantTitle('源节点'))
    fireEvent.click(form.getByRole('button', { name: P.grant }))
    expect(await form.findByText(P.portRequired)).toBeTruthy()
    fireEvent.mouseDown(form.getByRole('combobox'))
    await screen.findByRole('listbox')
    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual([
      '甲节点 · 10.0.0.2',
      '乙节点 · 10.0.0.3',
    ])
    fireEvent.click(screen.getAllByRole('option')[0]!)
    fireEvent.change(fieldEl('port')!, { target: { value: '8080' } })
    fireEvent.click(form.getByRole('button', { name: P.grant }))
    await waitFor(() =>
      expect(writes()).toEqual([
        { method: 'PUT', path, body: { targetNode: 'dst-a', port: 8080 } },
      ]),
    )
  })

  it('撤销要先确认', async () => {
    const { writes } = await mount('src/peers', ADMIN, { [path]: permits() })
    fireEvent.click((await row('甲节点')).getByRole('button', { name: /更多/ }))
    fireEvent.click(await screen.findByRole('menuitem', { name: P.revoke }))
    const dialog = await ask(P.revokeTitle('甲节点', 443))
    expect(writes()).toEqual([])
    fireEvent.click(dialog.getByRole('button', { name: P.revoke }))
    await waitFor(() =>
      expect(writes()).toEqual([
        { method: 'DELETE', path, body: { targetNode: 'dst-a', port: 443 } },
      ]),
    )
  })

  it('源节点不在线时提示；只读成员只看结果', async () => {
    await mount('src/peers', READ, { [path]: permits({}, false) })
    expect((await row('甲节点')).getByText(msg.status.peerProbe.reachable)).toBeTruthy()
    expect(screen.getByText(P.offline)).toBeTruthy()
    expect(main().queryByRole('button', { name: P.check })).toBeNull()
    expect(main().queryByRole('button', { name: P.grant })).toBeNull()
  })
})
