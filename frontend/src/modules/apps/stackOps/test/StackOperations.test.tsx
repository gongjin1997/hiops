// 堆栈详情的“堆栈运维”：看检查结果、发起检查、执行命令、查作业。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'

import { msg } from '@/i18n'
import { mountEnv, refuse } from '@/testing/env'
import { Component } from '../../routes'
import L from '../messages.json'

const all = [
  'deploy.record:read',
  'deploy.template:read',
  'deploy.stackops:execute',
  'ops.record:read',
]
const view = {
  stackId: 's',
  templateId: 't',
  templateVersion: 'v1',
  hasNewerOpsConfig: false,
  checkBinding: 'check-1',
  commandBinding: 'command-1',
  checkState: 'complete',
  checkSequence: 3,
  members: [
    { memberId: 'm1', hostName: 'web-01' },
    { memberId: 'm2', hostName: 'web-02' },
  ],
  statusChecks: [{ id: 'c1', name: '端口在听', checkType: 'tcp', timeoutSeconds: 15 }],
  statusCheckResults: [
    { memberId: 'm1', checkId: 'c1', verdict: 'passed', checkedAt: '2026-12-11T10:00:00Z' },
  ],
  commands: [
    { id: 'k1', commandName: '重启', scriptStatus: 'approved' },
    { id: 'k2', commandName: '清理', scriptStatus: 'revoked' },
  ],
}
const ops = '/deploy/stacks/s/ops'
const mount = (routes: Record<string, unknown>, o: { perms?: string[]; class?: string } = {}) => {
  const page = mountEnv({
    page: Component,
    at: 'apps/records/stacks/s',
    perms: o.perms ?? all,
    env: { class: o.class, name: '生产一区' },
    routes: {
      '/deploy/stacks/s': { id: 's', name: '支付', status: 'succeeded', templateId: 't' },
      [ops]: view,
      ...routes,
    },
  })
  return page
}
const open = async () =>
  fireEvent.click(await screen.findByRole('tab', { name: msg.apps.stacks.detailPage.tabs.ops }))
const runName = (name: string) => L.run.replace('{name}', name)
const dialog = async () => within(await screen.findByRole('dialog'))

it('每台主机每项检查一行，没有结果的写明；没有登记脚本的命令不能执行', async () => {
  mount({})
  await open()
  const rows = (await screen.findAllByRole('row')).slice(1).map((row) => row.textContent)
  expect(rows[0]).toContain(msg.status.stackCheck.passed)
  expect(rows[1]).toContain('web-02')
  expect(rows[1]).toContain(msg.status.stackCheck.missing)
  const off = screen.getByRole<HTMLButtonElement>('button', { name: runName('清理') })
  expect([off.disabled, off.title]).toEqual([true, L.unregistered])
})

it('立即检查带上读到的绑定和序号；被拒后重读，按钮恢复可点', async () => {
  const { writes, reads } = mount({
    [`POST ${ops}/status/check`]: () => refuse(409, '堆栈主机已变，请刷新'),
  })
  await open()
  const start = await screen.findByRole('button', { name: L.checkNow })
  fireEvent.click(start)
  await screen.findByText('堆栈主机已变，请刷新')
  expect(writes()[0].body).toEqual({ expectedBinding: 'check-1', expectedCheckSequence: 3 })
  await waitFor(() => expect(reads(ops)).toBe(2))
})

it('生产环境执行命令要输入环境名，列出全部主机；作业完成前每 3 秒再读一次', async () => {
  let asked = 0
  const { writes } = mount(
    {
      [`POST ${ops}/commands/%E9%87%8D%E5%90%AF/run`]: { jobId: 'job-9' },
      [`${ops}/commands/%E9%87%8D%E5%90%AF/jobs/job-9`]: () => {
        asked++
        const status = asked === 1 ? 'running' : 'success'
        const target = { targetId: 'x', memberId: 'm1', hostName: 'web-01', status, exitCode: 0 }
        return { jobId: 'job-9', status, targets: [target] }
      },
    },
    { class: 'production' },
  )
  await open()
  fireEvent.click(await screen.findByRole('button', { name: runName('重启') }))
  const ask = await dialog()
  expect(ask.getByText(/web-01、web-02/)).toBeTruthy()
  const ok = ask.getByRole<HTMLButtonElement>('button', { name: runName('重启') })
  expect(ok.disabled).toBe(true)
  fireEvent.change(ask.getByRole('textbox'), { target: { value: '生产一区' } })
  fireEvent.click(ok)
  await screen.findByText('job-9')
  expect(writes()[0].body).toEqual({
    expectedBinding: 'command-1',
    confirmEnvironment: '生产一区',
  })
  await waitFor(() => expect(asked).toBe(2), { timeout: 5000 })
  const row = within(await screen.findByRole('row', { name: /^web-01 .* 0 / }))
  await row.findByText(msg.status.stackCommandJob.success)
}, 10_000)

it('能按作业号查以前的作业；没有运维记录权限时不能查', async () => {
  const { grant } = mount({
    [`${ops}/commands/%E9%87%8D%E5%90%AF/jobs/old`]: { jobId: 'old', status: 'fail', targets: [] },
  })
  await open()
  fireEvent.click(await screen.findByRole('button', { name: L.lookup }))
  const form = await dialog()
  fireEvent.click(form.getByRole('button', { name: L.query }))
  await form.findByText(msg.common.fieldRequired(L.job))
  fireEvent.change(form.getByRole('textbox'), { target: { value: ' old ' } })
  fireEvent.click(form.getByRole('button', { name: L.query }))
  await screen.findByText(msg.status.stackCommandJob.fail)
  grant(['deploy.record:read'])
  await waitFor(() => expect(screen.queryByRole('button', { name: L.lookup })).toBeNull())
  expect(screen.getByRole<HTMLButtonElement>('button', { name: runName('重启') }).disabled).toBe(
    true,
  )
})

it('没有配置检查项时给出去配置的入口', async () => {
  mount({ [ops]: { ...view, statusChecks: [], commands: [], unavailableReason: '主机已退役' } })
  await open()
  await screen.findByText('主机已退役')
  expect(screen.getByRole('link', { name: L.open }).getAttribute('href')).toContain(
    '/apps/templates/t/versions/v1?tab=ops',
  )
})
