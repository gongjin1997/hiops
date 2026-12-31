import { cleanup, fireEvent, render as mount, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { type Column, DataTable, LOADED } from '@/kit'
import { MemoryRouter } from '@/lib/router'
import { nextSort } from '../sort'

interface Run {
  id: string
  name: string
}

const RUNS: Run[] = [
  { id: 'a', name: '重启缓存' },
  { id: 'b', name: '发布网关' },
]
const COLUMNS: Column<Run>[] = [
  { key: 'name', title: '名称', sort: 'name', dataIndex: 'name' },
  { key: 'start', title: '开始时间', sort: '-startedAt', render: () => '—' },
  { key: 'id', title: '编号', dataIndex: 'id' },
]

function Runs({ onChange }: { onChange?: (sort?: string) => void }) {
  const [value, setValue] = useState<string>()
  return (
    <DataTable<Run>
      columns={COLUMNS}
      data={RUNS}
      rowKey={(r) => r.id}
      query={LOADED}
      empty={{ title: '空' }}
      sort={{
        value,
        initial: '-startedAt',
        onChange: (sort) => {
          setValue(sort)
          onChange?.(sort)
        },
      }}
    />
  )
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('点第一次用列上写的顺序，再点反过来，第三次回到默认顺序', () => {
  expect(nextSort('-duration', { value: '' })).toBe('-duration')
  expect(nextSort('-duration', { value: '-duration' })).toBe('duration')
  expect(nextSort('-duration', { value: 'duration' })).toBeUndefined()
  // 默认就是按这一列排的，点第一次就是反过来
  expect(nextSort('-startedAt', { value: '', initial: '-startedAt' })).toBe('startedAt')
  expect(nextSort('-startedAt', { value: 'startedAt', initial: '-startedAt' })).toBeUndefined()
  expect(nextSort('-startedAt', { value: 'name', initial: '-startedAt' })).toBeUndefined()
  expect(nextSort('name', { value: '', initial: '-name' })).toBe('name')
  expect(nextSort('name', { value: 'name', initial: '-name' })).toBeUndefined()
})

it('表头写明现在按哪一列排，能用键盘操作，写了 sort 的列才能点', () => {
  const change = vi.fn()
  mount(<Runs onChange={change} />, { wrapper: MemoryRouter })
  const head = (name: string) => screen.getByRole('columnheader', { name })
  expect(head('开始时间').getAttribute('aria-sort')).toBe('descending')
  expect(head('名称').getAttribute('aria-sort')).toBeNull()
  expect(screen.queryByRole('button', { name: '编号' })).toBeNull()

  const button = screen.getByRole('button', { name: '名称' })
  button.focus()
  expect(document.activeElement).toBe(button)
  fireEvent.click(button)
  expect(change).toHaveBeenLastCalledWith('name')
  expect(head('名称').getAttribute('aria-sort')).toBe('ascending')
  expect(head('开始时间').getAttribute('aria-sort')).toBeNull()
  // 排完焦点还在表头上，接着按还是这一列
  expect(document.activeElement).toBe(screen.getByRole('button', { name: '名称' }))
  fireEvent.click(button)
  expect(head('名称').getAttribute('aria-sort')).toBe('descending')
  fireEvent.click(button)
  expect(change).toHaveBeenLastCalledWith(undefined)
})

it('手机上没有表头，排序在工具栏的菜单里', async () => {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: query.includes('max-width'),
    media: query,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
  }))
  const change = vi.fn()
  mount(<Runs onChange={change} />, { wrapper: MemoryRouter })
  const open = () =>
    fireEvent.keyDown(screen.getByRole('button', { name: '排序' }), { key: 'Enter' })
  open()
  const items = await screen.findAllByRole('menuitem')
  expect(items.map((i) => i.textContent)).toEqual([
    '名称升序',
    '名称降序',
    '开始时间降序（现在）',
    '开始时间升序',
  ])
  fireEvent.click(items[1]!)
  expect(change).toHaveBeenCalledWith('-name')
})
