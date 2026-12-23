import { cleanup, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { makeMe, openApp } from '@/test/platform'
import type { InstallDetail, Role, Run, Task } from '@/types/api'

const task = (step: number, status: Task['status'], error = ''): Task => ({
  id: step + 1,
  step,
  hostId: 'h1',
  hostName: 'node-1',
  hostIp: '10.0.0.1',
  online: true,
  role: 'node',
  status,
  attempt: 1,
  error,
  startedAt: 1,
  finishedAt: 2,
})

/** 打开一套装过 1.0.0 的安装，最近一次执行由 run 决定 */
async function open(run: Partial<Run>, role: Role = 'operator', version = '1.0.0') {
  cleanup()
  const last: Run = {
    id: 'r1',
    action: 'upgrade',
    version: '1.1.0',
    oldVersion: version,
    steps: [
      { name: '下发', kind: 'prepare', timeout: 60 },
      { name: '启动', kind: 'run', timeout: 60 },
      { name: '能打开', kind: 'http', timeout: 60 },
    ],
    status: 'failed',
    createdBy: 'wang',
    createdAt: 1,
    finishedAt: 2,
    tasks: [task(0, 'success'), task(1, 'success'), task(2, 'failed', '连不上\n第二行')],
    ...run,
  }
  const detail: InstallDetail = {
    id: 'i1',
    env: 'e1',
    name: '某服务',
    package: 'svc',
    title: '某服务',
    kind: 'product',
    version,
    target: '1.1.0',
    status: 'failed',
    action: last.action,
    hosts: ['node-1'],
    latest: '',
    updatedAt: 1,
    checkedAt: null,
    roles: [],
    params: {},
    sources: [],
    outputs: [],
    usedBy: [],
    versions: ['1.1.0', '1.0.0'],
    canCheck: true,
    canUninstall: true,
    canBack: version !== '' && last.action !== 'uninstall' && last.action !== 'check',
    last: 'r1',
    run: last,
    runs: [last],
    createdBy: 'wang',
    createdAt: 1,
    address: '',
    outdated: false,
    removedAt: null,
  }
  const log = { text: '', next: 0, size: 0 }
  const logs = Object.fromEntries([1, 2, 3].map((id) => [`/tasks/${id}/log?from=0&attempt=1`, log]))
  const calls = await openApp('/installs/i1', { ...logs, '/installs/i1': detail }, makeMe(role))
  return () => calls.map((c) => `${c.method} ${c.url} ${JSON.stringify(c.body ?? null)}`)
}
/** 提示里能点的下一步 */
const choices = () =>
  screen
    .getAllByRole('button')
    .map((b) => b.textContent ?? '')
    .filter(
      (x) =>
        ['重试', '从头再做', '跳过', '接着做', '重新检查'].includes(x) || /^(回到|改回)/.test(x),
    )
const click = async (name: string) => userEvent.click(await screen.findByRole('button', { name }))

it('升级没做成：说清在哪台、为什么，给重试、从头再做、回退和跳过', async () => {
  const calls = await open({})
  expect(await screen.findByText('“能打开”在 node-1 上没做成')).toBeInTheDocument()
  expect(choices()).toEqual(['重试', '从头再做', '回到 1.0.0', '跳过'])
  await click('从头再做')
  await waitFor(() => expect(calls()).toEqual(['PUT /installs/i1 {"version":"1.1.0","base":"r1"}']))
})

it('能回到原来的样子，重试接着上次的执行', async () => {
  const back = await open({})
  await click('回到 1.0.0')
  await waitFor(() => expect(back()).toEqual(['PUT /installs/i1 {"back":true,"base":"r1"}']))
  await open({ action: 'update', version: '1.0.0' })
  expect(await screen.findByRole('button', { name: '改回原来的设置' })).toBeInTheDocument()
  const retry = await open({})
  await click('重试')
  await waitFor(() => expect(retry()).toHaveLength(1))
  expect(retry()[0]).toContain('POST /runs/r1/retry')
})

it('第一次安装没得回退，第一步就失败时没有从头再做', async () => {
  const run = { action: 'install', oldVersion: '', tasks: [task(0, 'failed', '磁盘不够')] } as const
  await open({ ...run, tasks: [...run.tasks] }, 'operator', '')
  expect(await screen.findByText('“下发”在 node-1 上没做成')).toBeInTheDocument()
  expect(choices()).toEqual(['重试', '跳过'])
})

it('检查没过只能重新检查；卸载没做完不能回退；停在半路可以接着做', async () => {
  await open({
    action: 'check',
    version: '1.0.0',
    tasks: [task(1, 'failed', '进程不在'), task(2, 'failed', '连不上')],
  })
  await screen.findByText('“能打开”在 node-1 上没过') // 每一项没过的都说出来
  expect(screen.getByText('“启动”在 node-1 上没过')).toBeInTheDocument()
  expect(choices()).toEqual(['重新检查', '从头再做'])
  await open({ action: 'uninstall' })
  await screen.findByText('“能打开”在 node-1 上没做成')
  expect(choices()).toEqual(['重试', '跳过'])
  await open({ status: 'stopped', tasks: [task(0, 'success'), task(1, 'canceled')] })
  await screen.findByText('停在半路，没有做完')
  expect(choices()).toEqual(['回到 1.0.0', '从头再做', '接着做'])
})

it('只读的人看得到原因，没有按钮', async () => {
  await open({}, 'viewer')
  expect(await screen.findAllByText(/连不上/)).not.toHaveLength(0)
  expect(choices()).toEqual([])
})
