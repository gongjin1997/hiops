import { expect, it } from 'vitest'
import { act, screen, waitFor } from '@testing-library/react'
import { msg } from '@/i18n'
import {
  change,
  choose,
  click,
  command,
  E,
  mount,
  ops,
  path,
  rights,
  save,
} from '../../stackMappings/testkit/fixture'
import O from '../../stackMappings/messages.json'
import L from '../messages.json'

const timeout = E.checksTitle + ' ' + E.timeout
const tcp = {
  id: 'tcp1',
  name: 'socket',
  checkType: 'tcp',
  config: { host: 'node.invalid', port: 443 },
  timeoutSeconds: 15,
}
const proc = {
  id: 'p',
  name: 'proc',
  checkType: 'process',
  config: { processName: 'sample', minInstances: 1 },
  timeoutSeconds: 10,
}
const data = { ...ops, statusChecks: [tcp] }
const field = (label: string) => screen.getByLabelText<HTMLInputElement>(label)
const disabled = () => screen.getByRole<HTMLButtonElement>('button', { name: E.saveOps }).disabled
const ready = async () => {
  await screen.findByText(O.open)
  await waitFor(() => expect(disabled()).toBe(false))
}
it('只改 TCP 主机、端口和行级超时，命令映射按原配置发送', async () => {
  const { calls, writes } = await mount({ data })
  await ready()
  change(L.host, 'new.invalid')
  change(L.port, '65535')
  change(timeout, '120')
  await save()
  await waitFor(() =>
    expect(writes).toEqual([
      {
        templateVersion: 'v2',
        commands: [command],
        statusChecks: [
          { ...tcp, config: { host: 'new.invalid', port: 65535 }, timeoutSeconds: 120 },
        ],
      },
    ]),
  )
  expect(calls.filter((c) => !c.startsWith('GET'))).toEqual(['PUT ' + path])
})
it('无命令时只配置检查，新增默认 10 秒，不取脚本或访问目标', async () => {
  const { calls, writes } = await mount({ data: { ...ops, statusChecks: [], commands: [] } })
  await click(E.addCheck)
  expect(field(timeout).value).toBe('10')
  change(E.checkName, 'service')
  await choose(E.checkType, E.checkTypes.tcp)
  await click(L.ok)
  await screen.findByLabelText(L.host)
  change(L.host, 'node.invalid')
  change(L.port, '1')
  await save()
  await waitFor(() =>
    expect(writes[0].statusChecks).toEqual([
      {
        name: 'service',
        checkType: 'tcp',
        config: { host: 'node.invalid', port: 1 },
        timeoutSeconds: 10,
      },
    ]),
  )
  expect(calls.some((c) => c.includes('/ops/scripts') || c.includes('node.invalid'))).toBe(false)
})
it('切换时先取消再确认，新进程配置不携带 TCP 字段', async () => {
  const { writes } = await mount({ data })
  await ready()
  change(L.port, '1000')
  await choose(E.checkType, E.checkTypes.process)
  await click(msg.common.cancel)
  expect(field(L.port).value).toBe('1000')
  await choose(E.checkType, E.checkTypes.process)
  await click(L.ok)
  await screen.findByLabelText(L.process)
  expect(disabled()).toBe(true)
  expect(field(L.instances).value).toBe('1')
  change(L.pattern, 'example')
  change(L.instances, '1000')
  change(timeout, '1')
  await save()
  await waitFor(() =>
    expect(writes[0].statusChecks).toEqual([
      {
        ...tcp,
        checkType: 'process',
        config: { processPattern: 'example', minInstances: 1000 },
        timeoutSeconds: 1,
      },
    ]),
  )
})
it.each(['0', '121', '300', '1.2'])('超时 %s 保持输入且不提交', async (v) => {
  const { writes } = await mount({ data })
  await ready()
  change(timeout, v)
  await screen.findByText(L.timeoutError)
  expect(field(timeout).value).toBe(v)
  expect(disabled()).toBe(true)
  await save()
  expect(writes).toEqual([])
})
it('检查没有命令也不需要列表权限，编辑进程保留其他检查及未知扩展', async () => {
  const extra = {
    id: 'script',
    name: 'script',
    checkType: 'script',
    config: { scriptId: 'old', scriptArgs: { text: 'demo' } },
    timeoutSeconds: 10,
  }
  const { writes, calls } = await mount({
    data: { ...ops, commands: [], statusChecks: [...ops.statusChecks, extra, proc] },
    permissions: rights.slice(0, 2),
  })
  await screen.findByLabelText(L.process)
  change(L.process, 'next')
  change(L.pattern, 'text')
  await save()
  await waitFor(() =>
    expect(writes[0].statusChecks).toEqual([
      ...ops.statusChecks,
      extra,
      { ...proc, config: { ...proc.config, processName: 'next', processPattern: 'text' } },
    ]),
  )
  expect(calls.some((c) => c.includes('/ops/scripts'))).toBe(false)
})
it('含扩展的已知类型不准直接替换，保留原字段', async () => {
  const prior = { ...tcp, config: { ...tcp.config, future: 'preserve' } }
  const { writes } = await mount({ data: { ...data, statusChecks: [prior] } })
  await ready()
  expect(field(E.checkType).disabled).toBe(true)
  expect(screen.queryByLabelText(L.remove)).toBeNull()
  change(L.port, '81')
  await save()
  await waitFor(() =>
    expect(writes[0].statusChecks[0].config).toEqual({ ...prior.config, port: 81 }),
  )
})
it('未知类型不覆盖整组配置', async () => {
  const { writes } = await mount({
    data: { ...data, statusChecks: [{ ...tcp, checkType: 'unsupported' }] },
  })
  await screen.findByText(L.unknown)
  expect(disabled()).toBe(true)
  await save()
  expect(writes).toEqual([])
})
it('422 保留字段和整数，不自动重试', async () => {
  const { writes } = await mount({
    data,
    put: async () => Response.json({ error: { message: 'rejected' } }, { status: 422 }),
  })
  await ready()
  change(L.port, '80')
  await save()
  await screen.findByText(O.rejected)
  expect(field(L.port).value).toBe('80')
  expect(writes).toHaveLength(1)
})
it('更换类型确认期间撤权，不能修改原稿', async () => {
  const { grant, writes } = await mount({ data })
  await ready()
  await choose(E.checkType, E.checkTypes.process)
  await grant([rights[0], rights[2]])
  await waitFor(() => expect(field(L.port).disabled).toBe(true))
  await click(L.ok)
  expect(field(L.port).value).toBe('443')
  expect(writes).toHaveLength(0)
})
it('跨权限迟回不能覆盖原字段', async () => {
  let release!: (res: Response) => void
  const { grant, writes } = await mount({
    data,
    put: () =>
      new Promise((resolve) => {
        release = resolve
      }),
  })
  await ready()
  change(L.port, '8080')
  await save()
  await waitFor(() => expect(writes).toHaveLength(1))
  await grant([rights[0], rights[2]])
  await waitFor(() => expect(screen.queryByText(E.saveOps)).toBeNull())
  await act(async () => release(Response.json(data)))
  expect(field(L.port).value).toBe('8080')
})
