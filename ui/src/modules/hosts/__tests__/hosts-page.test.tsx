import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { choose, makeHost, makeMe, openApp } from '@/test/platform'

const GB = 2 ** 30
/** 两个环境；node-1 上装着东西，有两块盘；node-2 是空的，离线，没报过磁盘 */
function open(path = '/hosts', role: 'operator' | 'viewer' = 'operator') {
  const one = makeHost('h1', { installs: [{ id: 'i1', name: '搜索', package: 'es' }] })
  one.facts.disks = [
    { path: '/', total: 50 * GB, free: 10 * GB },
    { path: '/data', total: 500 * GB, free: 400 * GB },
  ]
  const two = makeHost('h2', { online: false })
  two.facts.disks = null
  const envs = [
    { id: 'e1', name: '测试' },
    { id: 'e2', name: '生产' },
  ]
  return openApp(
    path,
    { '/hosts?env=e1': [one, two], 'POST /hosts/join': { token: 't' } },
    makeMe(role, { envs }),
  )
}
const row = async (name: string) =>
  within((await screen.findByText(name)).closest<HTMLElement>('tr')!)

it('磁盘看剩得最多的分区，每个分区都写在提示里；装了什么点得开', async () => {
  await open()
  const config = await screen.findByText('4 核 · 8 GB · 磁盘剩 400 GB')
  expect(config.title).toBe('/ 剩 10 GB，共 50 GB\n/data 剩 400 GB，共 500 GB')
  expect(screen.getByText('4 核 · 8 GB')).toBeInTheDocument() // 还没报过磁盘的不瞎写
  expect(screen.getByRole('link', { name: '搜索' })).toHaveAttribute('href', '/installs/i1')
  expect(screen.getByText('1 台在线，共 2 台')).toBeInTheDocument()
})

it('按状态和名称找，条件记在地址里', async () => {
  await open('/hosts?state=offline')
  expect(await screen.findByText('node-2')).toBeInTheDocument()
  expect(screen.queryByText('node-1')).toBeNull()
  await userEvent.type(screen.getByPlaceholderText('搜主机名、IP、装的软件'), '搜索{enter}')
  expect(await screen.findByRole('button', { name: '清除筛选' })).toBeInTheDocument()
})

it('空的机器能换环境，装着东西的不能', async () => {
  const calls = await open()
  await userEvent.click((await row('node-1')).getByRole('button', { name: '修改' }))
  expect(await screen.findByText('装着 搜索，卸载以后才能换')).toBeInTheDocument()
  expect(screen.getByRole('combobox', { name: '环境' })).toBeDisabled()
  await userEvent.click(screen.getByRole('button', { name: '取消' }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await userEvent.click((await row('node-2')).getByRole('button', { name: '修改' }))
  await screen.findByRole('dialog')
  await choose('环境', '生产')
  await userEvent.click(screen.getByRole('button', { name: '保存' }))
  await waitFor(() =>
    expect(calls).toEqual([
      { method: 'PUT', url: '/hosts/h2', body: { env: 'e2', name: 'node-2', ip: '10.0.0.2' } },
    ]),
  )
})

it('装着东西的不让删，说清楚怎么办；离线的说明节点程序什么时候卸', async () => {
  const calls = await open()
  const remove = async (name: string) => {
    await userEvent.click((await row(name)).getByRole('button', { name: '更多操作' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: '删除' }))
  }
  await remove('node-1')
  expect(await screen.findByText(/上面还装着 搜索。先把它们卸载/)).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: '知道了' }))
  await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
  await remove('node-2')
  expect(await screen.findByText(/它现在离线，等连得上平台时再卸/)).toBeInTheDocument()
  expect(calls).toEqual([])
})

it('直接打开接入对话框时，原来就有的机器不算刚接进来的', async () => {
  await open('/hosts?join=true')
  await screen.findByRole('dialog')
  expect(screen.queryByText(/接进来了/)).toBeNull()
})

it('只读的人看得到机器，没有能动手的按钮，也打不开接入对话框', async () => {
  await open('/hosts?join=true', 'viewer')
  await screen.findByText('node-1')
  for (const name of ['接入机器', '修改', '更多操作'])
    expect(screen.queryByRole('button', { name })).toBeNull()
  expect(screen.queryByRole('dialog')).toBeNull()
})
