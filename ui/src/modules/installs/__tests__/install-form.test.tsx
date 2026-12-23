import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { router } from '@/app/router'
import { choose, fail, makeHost, openApp } from '@/test/platform'
import type { InstallDetail, Package, Param } from '@/types/api'

const param = (name: string, title: string, over: Partial<Param>): Param => ({
  name,
  title,
  type: 'text',
  default: null,
  optional: false,
  help: '',
  options: null,
  generate: false,
  from: '',
  on: null,
  ...over,
})
const pack = (version: string, upgrade: boolean) =>
  ({
    name: 'db',
    version,
    spec: {
      name: 'db',
      title: '数据库',
      version,
      kind: 'base',
      description: '',
      requires: { arch: null, cpu: 0, memory: 0, disk: 0 },
      hosts: [{ role: 'node', title: '机器', help: '', min: 1, max: 0 }],
      params: [
        param('PORT', '端口', { type: 'port', default: '3306' }),
        param('PASSWORD', '密码', { type: 'password' }),
      ],
      install: [{ name: '装' }],
      upgrade: upgrade ? [{ name: '升' }] : null,
      uninstall: null,
      check: null,
      outputs: null,
    },
  }) as unknown as Package

/** 库里有 1.0、1.1 两个版本，h1 上装着 1.0 */
function open(
  path: string,
  over: Partial<InstallDetail> = {},
  { upgrade = true, answers = {} }: { upgrade?: boolean; answers?: Record<string, unknown> } = {},
) {
  const detail = {
    id: 'i1',
    name: '旧库',
    package: 'db',
    title: '数据库',
    kind: 'base',
    version: '1.0',
    target: '1.0',
    status: 'ok',
    action: 'install',
    hosts: ['node-1'],
    latest: '1.1',
    roles: [
      {
        role: 'node',
        title: '机器',
        hosts: [{ id: 'h1', name: 'node-1', ip: '10.0.0.1', online: true, deleted: false }],
      },
    ],
    params: { PORT: '3307', PASSWORD: '' },
    sources: [],
    outputs: [],
    usedBy: [],
    versions: ['1.1', '1.0'],
    last: 'r9',
    removedAt: null,
    ...over,
  }
  return openApp(path, {
    '/packages': [pack('1.1', upgrade), pack('1.0', upgrade)],
    '/hosts?env=e1': [makeHost('h1'), makeHost('h2')],
    '/installs/i1': detail,
    '/installs?env=e1': detail.removedAt ? [] : [detail],
    'PUT /installs/i1': fail(409, '先到这里'),
    'POST /installs': fail(409, '先到这里'),
    ...answers,
  })
}
const version = () => screen.getByRole('combobox', { name: '版本' })
const submit = (name: string) => userEvent.click(screen.getByRole('button', { name }))

it('升级没做完时改设置：接着上次要装的版本，不能同时换机器，带上是照着哪次填的', async () => {
  const calls = await open('/installs/i1/change', {
    status: 'failed',
    action: 'upgrade',
    target: '1.1',
  })
  await waitFor(() => expect(version()).toHaveTextContent('1.1（上次没装完的）'))
  expect(screen.getByText(/这次只换版本/)).toBeInTheDocument()
  expect(screen.getByRole('combobox', { name: '机器' })).toBeDisabled()
  await submit('保存并执行')
  expect(await screen.findByText('先到这里')).toBeInTheDocument() // 平台不收时原因留在页面上
  expect(calls[0]).toEqual({
    method: 'PUT',
    url: '/installs/i1',
    body: {
      version: '1.1',
      base: 'r9',
      hosts: { node: ['h1'] },
      params: { PORT: '3307', PASSWORD: '' },
      sources: {},
    },
  })
})

it('升级没做完时选回原来的版本，执行的也是升级步骤', async () => {
  await open('/installs/i1/change?version="1.0"', {
    status: 'failed',
    action: 'upgrade',
    target: '1.1',
  })
  await waitFor(() => expect(version()).toHaveTextContent('1.0（原来的）'))
  expect(screen.getByText(/这次只换版本/)).toBeInTheDocument()
  expect(screen.getByText('升')).toBeInTheDocument()
  expect(screen.queryByText('装')).toBeNull()
})

it('回退提醒数据不会还原；没有专门的升级步骤时可以一起换机器', async () => {
  await open(
    '/installs/i1/change?version="1.0"',
    { version: '1.1', target: '1.1' },
    { upgrade: false },
  )
  expect(await screen.findByText(/升级时改过的数据不会还原/)).toBeInTheDocument()
  expect(screen.getByRole('button', { name: '回退到 1.0' })).toBeInTheDocument()
  expect(screen.queryByText(/这次只换版本/)).toBeNull()
})

it('换版本后，右边写清要改什么、依次做什么', async () => {
  await open('/installs/i1/change')
  await choose('版本', '1.1')
  expect(await screen.findByText('版本 1.0 → 1.1')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: '升级到 1.1' })).toBeInTheDocument()
  expect(screen.getByText('升')).toBeInTheDocument()
})

it('再装一次：照原来的名字、机器、参数填好，密码空着用以前的', async () => {
  const calls = await open('/installs/new?package=db&like=i1', { status: 'removed', removedAt: 1 })
  expect(await screen.findByLabelText('名称')).toHaveValue('旧库')
  expect(screen.getByPlaceholderText('空着就用以前的')).toBeInTheDocument()
  await submit('安装')
  await screen.findByText('先到这里')
  expect(calls[0]).toMatchObject({
    method: 'POST',
    url: '/installs',
    body: {
      env: 'e1',
      name: '旧库',
      package: 'db',
      version: '1.0',
      like: 'i1',
      hosts: { node: ['h1'] },
      params: { PORT: '3307', PASSWORD: '' },
    },
  })
})

it('新装时密码要填；机器上已经有同一个软件会提醒；装完打开那一套', async () => {
  const calls = await open(
    '/installs/new?package=db',
    {},
    { answers: { 'POST /installs': { id: 'i1' } } },
  )
  await choose('机器', /node-1/)
  await userEvent.keyboard('{Escape}')
  expect(await screen.findByText(/node-1 上已经装着“旧库”/)).toBeInTheDocument()
  await submit('安装')
  expect(await screen.findByText('请填“密码”')).toBeInTheDocument()
  expect(calls).toEqual([])
  await userEvent.type(screen.getByLabelText('密码'), 'Pass-1')
  await submit('安装')
  await waitFor(() => expect(router.state.location.pathname).toBe('/installs/i1'))
})

it('平台说哪一项不对，就标在哪一项上；收起来的会展开', async () => {
  await open(
    '/installs/new?package=db&like=i1',
    { status: 'removed', removedAt: 1 },
    { answers: { 'POST /installs': fail(400, '端口被占了', { field: 'params.PORT' }) } },
  )
  await screen.findByLabelText('名称')
  await submit('安装')
  expect(await screen.findByText('端口被占了')).toBeInTheDocument()
  expect(screen.getByLabelText('端口')).toHaveAttribute('aria-invalid', 'true')
})
