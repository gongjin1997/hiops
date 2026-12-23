import { useState, type ComponentProps } from 'react'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { CodeEditor } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { FileSource } from '../../sections/ComponentSource'
import { type Config, type Issue } from '../../stepInputs'
import M from '../../stepMessages.json'
import L from '../messages.json'
import { tooLong } from '../InlineSql'

vi.mock('@/domain/Code/Code', () => ({
  CodeEditor: ({
    ariaLabel,
    value,
    language,
    onChange,
    readOnly,
  }: ComponentProps<typeof CodeEditor>) => (
    <textarea
      aria-label={ariaLabel}
      data-language={language}
      value={value}
      readOnly={readOnly}
      onChange={(e) => onChange?.(e.target.value)}
    />
  ),
}))

const C = msg.apps.components
const page = '/console/env/lab/apps/templates/t/edit'
const fields = ['sqlContent', 'sqlFile', 'kittingFile'].map((key) => ({
  key,
  type: 'string',
  choice: 'source',
  required: false,
}))
const shared = {
  connectionRef: 'demo',
  replace: [{ key: 'old', value: 'new' }],
  lockTimeoutSeconds: 0,
  statementTimeoutSeconds: 35,
}
const raw = '-- 甲  \r\n-- 乙\r\n'
const direct = { ...shared, sqlContent: raw }
const object = { ...shared, sqlFile: 'old.sql', sqlVersion: 'v1', forceExecute: true }
const kit = { ...shared, kittingFile: 'kit/a.sql', sqlVersion: 'v2', forceExecute: false }
const exact = '-- 文\n-- ' + '𠀀'.repeat(1992)
const beyond = exact + '字'
const code = () => screen.getByLabelText<HTMLTextAreaElement>(C.sqlText)
const dialog = () => within(screen.getByRole('dialog'))
const type = (el: HTMLElement, value: string) => fireEvent.change(el, { target: { value } })
const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
function mount(
  initial: Config,
  path = page,
  readOnly = false,
  issues: Issue[] = [],
  objects = false,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: Infinity, retry: false } },
  })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ['deploy.template:read'],
  })
  if (objects) {
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: ['deploy.template:read', 'deploy.template:write', 'delivery.project:read'],
    })
    client.setQueryData(envKeys.list, [{ id: 'lab', appId: 'app' }])
    client.setQueryData(authKeys.me, { user: { id: 'u' } })
  }
  const update = vi.fn()
  function Form({ locked }: { locked: boolean }) {
    const [config, setConfig] = useState(initial)
    return (
      <MemoryRouter initialEntries={[path]}>
        <TestShell>
          <QueryClientProvider client={client}>
            <FileSource
              env="lab"
              fields={fields}
              config={config}
              sql
              readOnly={locked}
              issues={issues}
              update={(next) => {
                update(next)
                setConfig(next)
              }}
            />
          </QueryClientProvider>
        </TestShell>
      </MemoryRouter>
    )
  }
  const { rerender } = render(<Form locked={readOnly} />)
  return { update, lock: (locked: boolean) => rerender(<Form locked={locked} />) }
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([
  ['-- ' + '甲'.repeat(1997), false],
  [exact, false],
  [beyond, true],
  [exact.slice(0, -2) + '\r\n', true],
  [exact + ' ', true],
  [exact + '\n', true],
] as const)('按原始码点计算中文、扩展汉字、换行和尾空格 %#', (value, result) => {
  expect(tooLong(value)).toBe(result)
})

it('打开旧稿不改 CRLF，编辑后清除文件、版本及强制重跑，保留连接和其余选项', () => {
  const { update } = mount({
    ...direct,
    sqlVersion: 'v1',
    forceExecute: true,
    sqlFile: '',
    kittingFile: '',
  })
  expect(code().dataset.language).toBe('sql')
  expect(code().value).toBe('-- 甲  \n-- 乙\n')
  expect(screen.getByText(L.note)).toBeTruthy()
  expect(update).not.toHaveBeenCalled()
  type(code(), exact)
  expect(update).toHaveBeenCalledExactlyOnceWith({ ...shared, sqlContent: exact })
  expect(screen.getByText('2000 / 2000')).toBeTruthy()
})

it('主编辑整次拒绝超长粘贴且保留上一稿，修正后继续输入', () => {
  const { update } = mount(direct, '/console/env/lab/apps/templates/new')
  type(code(), beyond)
  expect(screen.getByText(L.rejected)).toBeTruthy()
  expect(update).not.toHaveBeenCalled()
  expect(code().value).toBe(raw.replaceAll('\r\n', '\n'))
  type(code(), exact)
  type(code(), beyond)
  expect(code().value).toBe(exact)
  expect(update).toHaveBeenCalledTimes(1)
  type(code(), '-- 修正')
  expect(screen.queryByText(L.rejected)).toBeNull()
  expect(update).toHaveBeenLastCalledWith({ ...shared, sqlContent: '-- 修正' })
})

it.each([object, kit])('文件换直接正文，弹窗完整保留超限值，缩短后才替换 %#', (config) => {
  const { update } = mount(config)
  click(C.replaceFile)
  fireEvent.click(dialog().getByText(M.direct))
  expect(code().dataset.language).toBe('sql')
  type(code(), beyond)
  click(C.replace)
  expect(code().value).toBe(beyond)
  expect(screen.getByText(L.exceeded)).toBeTruthy()
  expect(update).not.toHaveBeenCalled()
  type(code(), exact)
  click(C.replace)
  expect(update).toHaveBeenCalledExactlyOnceWith({ ...shared, sqlContent: exact })
  expect(code().value).toBe(exact)
})

it('主编辑未保存时取消覆盖，重开保留原草稿', () => {
  const { update } = mount(direct)
  type(code(), '-- 保留')
  click(C.replaceFile)
  type(dialog().getByLabelText(C.sqlText), '-- 放弃')
  click(msg.common.cancel)
  expect(code().value).toBe('-- 保留')
  click(C.replaceFile)
  expect(dialog().getByLabelText<HTMLTextAreaElement>(C.sqlText).value).toBe('-- 保留')
  expect(update).toHaveBeenCalledExactlyOnceWith({ ...shared, sqlContent: '-- 保留' })
})

it('更换来源时拒绝空白，确认更换对象文件后移除直接正文', async () => {
  const file = {
    path: 'choice.sql',
    sqlFile: 's3://delivery/choice.sql',
    sha256: 'a'.repeat(64),
    sizeBytes: 8,
  }
  vi.stubGlobal('fetch', async () => Response.json({ items: [file] }))
  const { update } = mount(direct, page, false, [], true)
  click(C.replaceFile)
  type(dialog().getByLabelText(C.sqlText), '  \n')
  click(C.replace)
  expect(update).not.toHaveBeenCalled()
  fireEvent.click(dialog().getByText(M.sqlObject))
  fireEvent.click(await dialog().findByRole('button', { name: M.select }))
  click(C.replace)
  expect(update).toHaveBeenCalledExactlyOnceWith({
    ...shared,
    sqlFile: file.sqlFile,
    forceExecute: false,
  })
})

it('确认同一正文也清除旧的空版本和关闭的强制设置', () => {
  const { update } = mount({ ...direct, sqlVersion: '', forceExecute: false })
  click(C.replaceFile)
  click(C.replace)
  expect(update).toHaveBeenCalledExactlyOnceWith(direct)
})

it('只读和中途撤权不能写入，撤权前的弹窗不会重现', () => {
  const { update, lock } = mount(direct)
  click(C.replaceFile)
  type(dialog().getByLabelText(C.sqlText), '-- 临时')
  lock(true)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(code().readOnly).toBe(true)
  type(code(), '-- 拒绝')
  expect(screen.queryByText(C.replaceFile)).toBeNull()
  lock(false)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(update).not.toHaveBeenCalled()
})

it('错误定位到 SQL 来源，正文可继续编辑', () => {
  const { update } = mount(direct, page, false, [
    { path: 'config.sqlContent', message: '核对 SQL 正文' },
  ])
  expect(screen.getByRole('alert').textContent).toBe('核对 SQL 正文')
  type(code(), '-- 已核对')
  expect(update).toHaveBeenCalledExactlyOnceWith({ ...shared, sqlContent: '-- 已核对' })
})

it('组件模板保留两处文本框', () => {
  mount(direct, '/console/env/lab/apps/components/c/edit')
  expect(code().dataset.language).toBeUndefined()
  click(C.replaceFile)
  expect(dialog().getByLabelText(C.sqlText).dataset.language).toBeUndefined()
})
