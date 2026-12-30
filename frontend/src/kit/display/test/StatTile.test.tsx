import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter } from '@/lib/router'
import { afterEach, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { StatRow, StatTile } from '@/kit'

afterEach(cleanup)

it('没有数时不写单位；能点的整张卡是链接', () => {
  const { container } = render(
    <MemoryRouter>
      <StatTile label="异常主机" value={msg.common.empty} unit="台" />
      <StatTile label="失败执行" value={3} unit="次" to="/runs" />
    </MemoryRouter>,
  )
  expect(screen.queryByText('台')).toBeNull()
  expect(screen.getByText('次')).toBeTruthy()
  expect(container.querySelectorAll('a')).toHaveLength(1)
  expect(screen.getByRole('link').textContent).toContain('失败执行')
})

it('卡片里的统计行（bare）：只读的统计项不能点，能点的整格是链接', () => {
  const { container } = render(
    <MemoryRouter>
      <StatRow bare>
        <StatTile label="调用数" value={19} unit="次" />
        <StatTile label="失败执行" value={3} to="/runs" />
      </StatRow>
    </MemoryRouter>,
  )
  const cells = [...container.querySelectorAll('[data-stat]')]
  expect(cells.map((c) => c.tagName)).toEqual(['DIV', 'A'])
  expect(cells[1].textContent).toContain('失败执行')
  expect(screen.getByText('19')).toBeTruthy()
})

it('数字还没有时，补充行空着占位，不上下写两个“—”；读取失败时写原因', () => {
  render(
    <MemoryRouter>
      <StatTile label="失败执行" value={msg.common.empty} sub={msg.common.empty} />
      <StatTile label="异常主机" value={msg.common.empty} sub={msg.common.errors.readFailed} />
    </MemoryRouter>,
  )
  expect(screen.getAllByText(msg.common.empty)).toHaveLength(2)
  expect(screen.getByText(msg.common.errors.readFailed)).toBeTruthy()
})
