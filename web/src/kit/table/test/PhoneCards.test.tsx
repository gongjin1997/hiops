import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { Checkbox, type Column } from '@/kit'
import { PhoneCards } from '../phone-cards'

interface Host {
  id: string
  name: string
  ip: string
}

afterEach(cleanup)

it('页面自己写的勾选列放在标题左边，标题和字段照常显示', () => {
  const toggle = vi.fn()
  const columns: Column<Host>[] = [
    {
      key: 'pick',
      selection: true,
      title: '选择',
      render: (_, h) => <Checkbox aria-label={`选择 ${h.name}`} onChange={() => toggle(h.id)} />,
    },
    { key: 'name', title: '主机名', dataIndex: 'name' },
    { key: 'ip', title: '地址', dataIndex: 'ip' },
  ]
  render(
    <PhoneCards
      columns={columns}
      rows={[{ row: { id: 'h1', name: 'web-01', ip: '10.0.0.1' }, depth: 0 }]}
      rowKey={(h) => h.id}
      loading={false}
      empty={null}
    />,
  )
  const card = screen.getByRole('listitem')
  const box = within(card).getByRole('checkbox', { name: '选择 web-01' })
  const title = within(card).getByText('web-01')
  expect(box.parentElement?.parentElement).toBe(title.parentElement)
  // 首列当了标题，字段区里不再重复，也不出现勾选列
  expect(
    within(card)
      .getAllByRole('term')
      .map((t) => t.textContent),
  ).toEqual(['地址'])
  fireEvent.click(box)
  expect(toggle).toHaveBeenCalledWith('h1')
})
