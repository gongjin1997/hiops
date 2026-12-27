import { useState, type ComponentProps } from 'react'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { CodeEditor } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { appsKeys } from '../api'
import { StepFields } from '../sections/StepFields'
import type { Config } from '../stepInputs'
import M from '../stepMessages.json'
import { ConfirmProvider } from '@/kit'

vi.mock('@/domain/Code/Code', () => ({
  CodeEditor: ({
    value,
    language,
    onChange,
    readOnly,
    ariaLabel,
  }: ComponentProps<typeof CodeEditor>) => (
    <textarea
      data-language={language}
      aria-label={ariaLabel}
      value={value}
      readOnly={readOnly}
      onChange={(e) => onChange?.(e.target.value)}
    />
  ),
}))

const old = {
  script: '  # 甲\r\n# 乙\r\n',
  scriptDigest: 'b'.repeat(64),
  executeUser: 'legacy',
  hosts: ['alpha'],
  params: { label: 'v' },
}
const registered = {
  id: 'reg',
  scriptName: '登记甲',
  type: 'shell',
  executeUser: 'bound',
  status: 'approved',
  sha256: 'a'.repeat(64),
}
const fields = ['scriptId', 'scriptContent', 'scriptType'].map((key) => ({
  key,
  type: 'string',
  choice: key === 'scriptType' ? undefined : 'source',
  required: false,
}))
function mount(initial: Config, page = 'templates/t/edit') {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  client.setQueryData(appsKeys.scripts('e'), { items: [registered] })
  const update = vi.fn()
  function Form({ readOnly }: { readOnly: boolean }) {
    const [config, set] = useState(initial)
    return (
      <MemoryRouter initialEntries={['/console/env/e/apps/' + page]}>
        <TestShell>
          <QueryClientProvider client={client}>
            <ConfirmProvider>
              <StepFields
                env="e"
                step={{ key: 's', type: 'script', name: '脚本', config }}
                params={[]}
                fields={fields}
                config={config}
                issues={[]}
                readOnly={readOnly}
                update={(value) => {
                  update(value)
                  set(value)
                }}
              />
            </ConfirmProvider>
          </QueryClientProvider>
        </TestShell>
      </MemoryRouter>
    )
  }
  const { rerender } = render(<Form readOnly={false} />)
  return { update, lock: () => rerender(<Form readOnly />) }
}
const editor = () => screen.getByLabelText<HTMLTextAreaElement>(M.scriptContent)
const select = async (label: string, name: string) => {
  fireEvent.mouseDown(screen.getByRole('combobox', { name: label }))
  fireEvent.click(await screen.findByText(name, { selector: "[role='option'] *" }))
}
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

it.each([
  ['sh', 'shell'],
  ['shell', 'shell'],
  ['python3', 'python'],
  ['python', 'python'],
])('按 %s 选择高亮，显示时不改写旧换行、账号和摘要', (scriptType, language) => {
  const { update } = mount({ ...old, scriptType })
  expect(editor().dataset.language).toBe(language)
  expect(editor().value).toBe('  # 甲\n# 乙\n')
  expect(screen.getByText(new RegExp(old.scriptDigest))).toBeTruthy()
  expect(update).not.toHaveBeenCalled()
})

it('仅切换语言保留原文与摘要，编辑后清除旧来源并保留账号、主机与参数', async () => {
  const { update } = mount({ ...old, scriptName: '原脚本' })
  expect(editor().dataset.language).toBe('shell')
  await select(M.scriptType, 'python')
  expect(editor().dataset.language).toBe('python')
  expect(update).toHaveBeenCalledExactlyOnceWith({
    ...old,
    scriptName: '原脚本',
    scriptType: 'python',
  })
  const scriptContent = '# 甲\n    # 乙  \n'
  fireEvent.change(editor(), { target: { value: scriptContent } })
  expect(update).toHaveBeenLastCalledWith({
    scriptType: 'python',
    scriptContent,
    executeUser: old.executeUser,
    hosts: old.hosts,
    params: old.params,
  })
  expect(screen.queryByText(new RegExp(old.scriptDigest))).toBeNull()
})

it('清空正文仍可直接编写，缺省语言为 Shell', () => {
  const { update } = mount({ scriptContent: '# 初始', execUser: 'demo' }, 'templates/new')
  fireEvent.change(editor(), { target: { value: '' } })
  expect(update).toHaveBeenCalledExactlyOnceWith({
    scriptContent: '',
    scriptType: 'shell',
    execUser: 'demo',
  })
  expect(editor().value).toBe('')
})

it('撤权后正文和语言只读，拒绝迟到的编辑回调', () => {
  const { update, lock } = mount(old)
  lock()
  expect(editor().readOnly).toBe(true)
  expect(screen.getByRole<HTMLInputElement>('combobox', { name: M.scriptType }).disabled).toBe(true)
  fireEvent.change(editor(), { target: { value: 'draft' } })
  expect(update).not.toHaveBeenCalled()
})

it('取消更换保留旧稿，确认后按登记绑定账号，切回直接编写清除登记', async () => {
  const { update } = mount(old)
  const choose = () => select(msg.apps.editor.steps.fields.scriptId, '登记甲 (shell)')
  await choose()
  await click(msg.common.cancel)
  expect(update).not.toHaveBeenCalled()
  expect(editor().value).toBe('  # 甲\n# 乙\n')
  await choose()
  await click(msg.apps.components.replace)
  const bound = { execUser: 'bound', params: old.params, hosts: old.hosts }
  await waitFor(() => expect(update).toHaveBeenCalledExactlyOnceWith({ ...bound, scriptId: 'reg' }))
  expect(screen.queryByLabelText(M.scriptContent)).toBeNull()
  await click(M.direct)
  await click(msg.apps.components.replace)
  await waitFor(() =>
    expect(update).toHaveBeenLastCalledWith({ ...bound, scriptContent: '', scriptType: 'shell' }),
  )
  expect(editor().dataset.language).toBe('shell')
})

it('组件模板仍使用原文本框', () => {
  mount(old, 'components/c/edit')
  expect(editor().dataset.language).toBeUndefined()
  expect(editor().value).toBe('  # 甲\n# 乙\n')
})
