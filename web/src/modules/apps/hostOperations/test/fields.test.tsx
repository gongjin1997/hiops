import { useState } from 'react'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { FileFields } from '../FileFields'
import { AccountField } from '../AccountFields'
import { forWrite } from '../accounts'
import type { Config } from '../../stepInputs'

afterEach(cleanup)

it('文件行有序增删，保留空替换', () => {
  const fields = ['filePath', 'oldStr', 'newStr'].map((key) => ({
    key,
    type: 'string',
    required: true,
  }))
  let result: Config[] = []
  function Form() {
    const [rows, setRows] = useState<Config[]>([{ filePath: '/srv/old' }])
    return (
      <FileFields
        type="sedProfile"
        value={rows}
        params={[]}
        fields={fields}
        issues={[]}
        update={(next) => {
          result = next
          setRows(next)
        }}
      />
    )
  }
  render(<Form />)
  fireEvent.click(screen.getByText('添加文件'))
  for (const [name, value] of [
    ['文件路径', '/srv/new'],
    ['待替换内容', 'remove'],
    ['替换为', 'tmp'],
    ['替换为', ''],
  ]) {
    fireEvent.change(screen.getByLabelText(name + ' 2'), { target: { value } })
  }
  fireEvent.click(screen.getByLabelText('移除文件 1'))
  expect(result).toEqual([{ filePath: '/srv/new', oldStr: 'remove', newStr: '' }])
  expect(screen.queryByText('移除文件')).toBeNull()
})

it('已有标记不回填，改密只写新值，撤回后保留原标记', () => {
  let result: Config = { passwordSet: true }
  const field = { key: 'password', type: 'password', required: true }
  function Form({ locked = false, component = false }) {
    const [config, set] = useState(result)
    return (
      <AccountField
        type="addUser"
        config={config}
        update={(v) => {
          result = v
          set(v)
        }}
        field={field}
        locked={locked}
        component={component}
      />
    )
  }
  const write = () =>
    forWrite({ steps: [{ key: 'k', name: 'user', type: 'addUser', config: result }] }).steps[0]
      .config!
  const { rerender } = render(<Form />)
  const input = screen.getByLabelText('口令') as HTMLInputElement
  expect(input.type).toBe('password')
  expect(input.value === '').toBe(true)
  const value = crypto.randomUUID()
  fireEvent.change(input, { target: { value } })
  expect(write().password === value && !('passwordSet' in write())).toBe(true)
  expect(JSON.stringify(result).includes(value)).toBe(false)
  fireEvent.click(screen.getByText('撤回新口令'))
  expect(input.value === '').toBe(true)
  expect((screen.getByLabelText('口令') as HTMLInputElement).value === '').toBe(true)
  expect(write()).toEqual({ passwordSet: true })
  rerender(<Form locked />)
  expect(screen.queryByLabelText('口令')).toBeNull()
  rerender(<Form component />)
  expect(screen.queryByLabelText('口令')).toBeNull()
})
