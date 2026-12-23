import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import {
  readSpec,
  resourceSummary,
  revisionLabel,
  specRevisions,
  specErrors,
  writeSpec,
  type SpecValues,
} from '../specFields'
import { SpecEditor } from '../sections/SpecEditor'
import { parseSpecQuantity } from '../util'
import L from '../planMessages.json'
import { ConfirmProvider } from '@/kit'

const original = {
  cpuApply: '0.500',
  cpuLimit: '1',
  memoryApply: '0.50Gi',
  memoryLimit: '1024Mi',
  ext: 'keep',
}
const prefix = 'bindings[0].spec.'
it('实例总量按原始单位精确计算，旧申请别名保持优先级，不展示扩展值', () => {
  const text = resourceSummary(
    { cpu: '0.100000000000000001', memoryRequest: '0.05Gi', ext: 'hidden' },
    3,
  )
  expect(text).toContain('0.300000000000000003核')
  expect(text).toContain('0.15Gi')
  expect(text).not.toContain('hidden')
  expect(resourceSummary({ cpuApply: '500m', cpu: '4', memoryLimit: '512Mi' }, 4)).toBe(
    'CPU 申请 2000m · 内存限制 2048Mi',
  )
  expect(resourceSummary({}, 3)).toBe('')
})

it('规格修订只带入本环境、本产品和本服务的公开资源记录', () => {
  const row = {
    id: 'abc',
    envId: 'lab',
    category: 'spec',
    scope: 'erp',
    serviceName: 'web',
    paramKey: L.resourceKey,
    action: 'update',
    actorId: 'user',
    createdAt: '2026-12-21T08:00:00Z',
    sensitive: false,
    newValue: JSON.stringify({ replicas: 3, spec: { cpuApply: '375m' } }),
  }
  const revisions = specRevisions(
    [
      row,
      { ...row, envId: 'different' },
      { ...row, serviceName: 'api' },
      { ...row, scope: 'etc' },
      { ...row, sensitive: true },
      { ...row, newValue: 'old format' },
      { ...row, newValue: '{"replicas":1,"spec":{"custom":"ignore"}}' },
    ],
    'lab',
    'erp',
    'web',
  )
  expect(revisions).toEqual([
    { id: row.id, createdAt: row.createdAt, replicas: 3, spec: { cpuApply: '375m' } },
  ])
  expect(revisionLabel(row.newValue)).toContain('375m')
})

const cols = ['cpuApply', 'cpuLimit', 'memoryApply', 'memoryLimit']
const draft = { env: 'lab', product: 'qa', serviceName: 'a-view', versionId: 'v2' }
const binding = {
  serviceName: draft.serviceName,
  product: draft.product,
  targetEnvironment: 'staging',
  hosts: ['lab'],
  port: 9101,
  replicas: 2,
}
const sent: { spec: Record<string, string>; replicas: number; port: number }[] = []
function open(spec: Record<string, string>, fields?: string[], defaults?: Record<string, string>) {
  const close = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.stubGlobal('fetch', async (_: string, init: RequestInit) => {
    sent.push(JSON.parse(String(init.body)).bindings[0])
    return fields
      ? Response.json(
          {
            error: {
              code: 'VALIDATION_FAILED',
              message: '保存失败',
              details: {
                fields: fields.map((field) => ({
                  field,
                  message: '请复核' + field.split('.').pop(),
                })),
              },
            },
          },
          { status: 422 },
        )
      : Response.json({ bindings: sent })
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <SpecEditor
            draft={{ ...draft, current: { ...binding, spec }, defaults }}
            close={close}
            stale={false}
          />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return close
}
const field = (label: string) => screen.getByRole<HTMLInputElement>('textbox', { name: label })
const change = (label: string, value: string) =>
  fireEvent.change(field(label), { target: { value } })
const save = () => fireEvent.click(screen.getByRole('button', { name: '保存' }))
beforeEach(() => {
  sent.length = 0
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('无后缀 CPU 申请是核，m 只作空白时初始单位，编辑按原文本保留长小数', () => {
  expect(parseSpecQuantity('0.5', 'm')).toEqual({ amount: 0.5, unit: 'core' })
  expect(parseSpecQuantity('', 'm')).toEqual({ amount: null, unit: 'm' })
  const source = { ...original, cpuApply: '0.123456789012345678901234567890', memoryRequest: '1Gi' }
  expect(readSpec(source).cpuApplyUnit).toBe('core')
  expect(writeSpec(source, readSpec(source)).spec).toEqual(source)
})

it.each([
  { cpuRequest: '2', memoryRequest: '2Gi' },
  { cpu: '20m', memory: '2048Mi' },
  { cpuApply: '', cpuRequest: '1', cpu: '500m', memoryApply: ' ', memory: '1Gi' },
  { ...original, cpuRequest: '2m', cpu: '3m', memoryRequest: '4Gi', memory: '5Mi' },
])('新旧键无改动时原样回传，编辑另一项不迁移键 %j', (sample) => {
  const source = { ...sample, custom: 'keep' } as Record<string, string>
  const values = readSpec(source)
  expect(writeSpec(source, values).spec).toEqual(source)
  expect(writeSpec(source, { ...values, cpuLimitAmt: '11' }).spec).toEqual({
    ...source,
    cpuLimit: '11',
  })
})

it('编辑旧键沿用该键，只有明确清空才移除本项各旧别名，不复活次优先级值', () => {
  const source = { cpuRequest: '1', cpu: '100m', memory: '1Mi', extra: 'keep' }
  const values = readSpec(source)
  expect(values.cpuApplyUnit).toBe('core')
  expect(writeSpec(source, { ...values, cpuApplyAmt: '0.5' }).spec).toEqual({
    ...source,
    cpuRequest: '0.5',
  })
  const cleared = writeSpec(source, { ...values, cpuApplyAmt: '' })
  expect(cleared.clear).toEqual(['CPU 申请'])
  expect(cleared.spec).toEqual({ memory: '1Mi', extra: 'keep' })
})

it.each(['0', '0.00', '-1', '1e3', ' ', '1'.repeat(65)])(
  '零、负数和非法输入不按清空保存 %s',
  (value) => {
    const values: SpecValues = { ...readSpec(original), cpuApplyAmt: value, memLimitAmt: value }
    const { errors } = writeSpec(original, values)
    expect(Object.keys(errors)).toEqual(['cpuApplyAmt', 'memLimitAmt'])
  },
)

it('毫核只能是整数，空白项不带单位，合法小数保留精度', () => {
  const values = { ...readSpec({}), cpuApplyAmt: '0.5', memLimitAmt: '0.5' }
  const result = writeSpec({}, values)
  expect(result.errors.cpuApplyAmt).toEqual([L.integer])
  expect(result.spec).toEqual({ memoryLimit: '0.5Gi' })
})

it('四个标准路径和旧键按目标字段聚合，未知键及其他下标进入整体提示', () => {
  const keys = [...cols, 'cpu', 'cpuRequest', 'memory', 'memoryRequest', 'extra', 'cpuLimitX']
  const { errors, other } = specErrors([
    ...keys.map((field) => ({ field: prefix + field, message: field })),
    { field: 'bindings[1].spec.cpuLimit', message: '其他行' },
    { field: 'bindings[0].spec', message: '整体' },
  ])
  expect(errors.cpuApplyAmt).toHaveLength(3)
  expect(errors.memApplyAmt).toHaveLength(3)
  expect(errors.cpuLimitAmt).toEqual(['cpuLimit'])
  expect(errors.memLimitAmt).toEqual(['memoryLimit'])
  expect(other).toEqual(['extra', 'cpuLimitX', '其他行', '整体'])
})

it('真实表单保留多个 422 错误与单位，修改一项只清该项，焦点到第一项', async () => {
  const close = open(original, [...cols.map((k) => prefix + k), prefix + 'cpu', prefix + 'custom'])
  change('CPU 申请', '2.50')
  save()
  await screen.findByText('请复核memoryLimit')
  expect(screen.getByText('请复核custom')).toBeTruthy()
  expect(screen.getByText(/旧字段 cpu/)).toBeTruthy()
  expect(field('CPU 申请').value).toContain('2.5')
  await waitFor(() => expect(field('CPU 申请') === document.activeElement).toBe(true))
  expect(sent[0].spec).toEqual({ ...original, cpuApply: '2.50' })
  expect(close).not.toHaveBeenCalled()
  change('CPU 申请', '0.5')
  await waitFor(() => expect(screen.queryByText('请复核cpuApply')).toBeNull())
  expect(screen.getByText('请复核memoryLimit')).toBeTruthy()
})

it('零值不发请求，真正清空移除限制，保留原申请、主机及扩展', async () => {
  const close = open(original)
  change('CPU 限制', '0')
  save()
  await screen.findByText(L.notPositive)
  expect(sent.length).toBe(0)
  change('CPU 限制', '')
  save()
  await waitFor(() => expect(close).toHaveBeenCalledOnce())
  const expected: Record<string, string> = { ...original }
  delete expected.cpuLimit
  expect(sent[0]).toEqual({ ...binding, spec: expected })
})

it('清空多别名取消后不写，重新确认才清除，旧单位不迁移', async () => {
  open({ cpuApply: '1', cpu: '2', memoryRequest: '3Gi' })
  change('CPU 申请', '')
  save()
  const cancel = await screen.findByText(L.clearTitle)
  fireEvent.click(
    within(cancel.closest('[role="dialog"]') as HTMLElement).getByRole('button', { name: '取消' }),
  )
  await waitFor(() => expect(screen.queryByRole('button', { name: L.clearConfirm })).toBeNull())
  expect(sent).toHaveLength(0)
  save()
  fireEvent.click(await screen.findByRole('button', { name: L.clearConfirm }))
  await waitFor(() => expect(sent.length).toBe(1))
  expect(sent[0].spec).toEqual({ memoryRequest: '3Gi' })
})

it('只看版本默认值不物化，明确改动时保存其余默认规格', async () => {
  const close = open({}, undefined, original)
  expect(screen.getByText(L.defaults)).toBeTruthy()
  save()
  expect(close).toHaveBeenCalledOnce()
  expect(sent.length).toBe(0)
  change('CPU 限制', '4')
  save()
  await waitFor(() => expect(sent.length).toBe(1))
  expect(sent[0].spec).toEqual({ ...original, cpuLimit: '4' })
})
