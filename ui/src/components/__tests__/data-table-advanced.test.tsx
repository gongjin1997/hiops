import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { DataTable, EditableCell, type ColumnDef } from '@/components/data-table'
import { renderUI } from '@/test/utils'

interface Node {
  id: string
  name: string
  count: number
  children?: Node[]
}
const tree: Node[] = [
  {
    id: 'a',
    name: '系统管理',
    count: 3,
    children: [
      { id: 'a1', name: '用户', count: 1 },
      { id: 'a2', name: '角色', count: 2 },
    ],
  },
  { id: 'b', name: '资产', count: 5 },
]
const treeCols: ColumnDef<Node>[] = [
  { accessorKey: 'name', meta: { title: '名称' } },
  { accessorKey: 'count', meta: { title: '数量', align: 'right' } },
]

describe('DataTable 进阶', () => {
  it('树形表格：子行默认收起，点展开后出现并带层级', async () => {
    const user = userEvent.setup()
    renderUI(
      <DataTable
        columns={treeCols}
        data={tree}
        getRowId={(r) => r.id}
        getSubRows={(r) => r.children}
      />,
    )
    expect(screen.queryByText('用户')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '展开' }))
    expect(screen.getByText('用户')).toBeInTheDocument()
    expect(screen.getByText('用户').closest('tr')).toHaveAttribute('aria-level', '2')
  })

  it('表头分组：分组跨列，没有上级的列跨两行', () => {
    const cols: ColumnDef<Node>[] = [
      { accessorKey: 'name', meta: { title: '名称' } },
      {
        id: 'g',
        header: '统计',
        columns: [
          { accessorKey: 'count', meta: { title: '数量' } },
          { id: 'x', header: '备注', cell: () => '-' },
        ],
      },
    ]
    renderUI(<DataTable columns={cols} data={tree} getRowId={(r) => r.id} />)
    expect(screen.getByRole('columnheader', { name: '统计' })).toHaveAttribute('colspan', '2')
    expect(screen.getByRole('columnheader', { name: '名称' })).toHaveAttribute('rowspan', '2')
    // 不出现空的占位表头
    expect(screen.getAllByRole('columnheader')).toHaveLength(4)
  })

  it('合计行和合并单元格', () => {
    const rows = [
      { id: '1', name: '上海', count: 2 },
      { id: '2', name: '上海', count: 3 },
      { id: '3', name: '北京', count: 4 },
    ]
    const cols: ColumnDef<Node>[] = [
      {
        accessorKey: 'name',
        meta: {
          title: '机房',
          rowSpan: (r, i, all) => {
            if (i > 0 && all[i - 1].name === r.name) return 0
            let n = 1
            while (all[i + n]?.name === r.name) n++
            return n
          },
        },
      },
      { accessorKey: 'count', meta: { title: '数量' } },
    ]
    renderUI(
      <DataTable
        columns={cols}
        data={rows}
        getRowId={(r) => r.id}
        summary={(all) => ({ count: all.reduce((s, r) => s + r.count, 0) })}
      />,
    )
    expect(screen.getAllByText('上海')).toHaveLength(1)
    expect(screen.getByText('上海').closest('td')).toHaveAttribute('rowspan', '2')
    const foot = screen.getByText('合计').closest('tr')!
    expect(within(foot).getByText('9')).toBeInTheDocument()
  })

  it('拖动排序：把手上按方向键移动', async () => {
    const user = userEvent.setup()
    const onReorder = vi.fn()
    renderUI(
      <DataTable columns={treeCols} data={tree} getRowId={(r) => r.id} onReorder={onReorder} />,
    )
    const handle = screen.getByRole('button', { name: /拖动排序，第 1 行/ })
    handle.focus()
    await user.keyboard('{ArrowDown}')
    expect(onReorder).toHaveBeenCalledWith(0, 1)
  })

  it('虚拟滚动只渲染看得到的行', () => {
    const many = Array.from({ length: 5000 }, (_, i) => ({
      id: String(i),
      name: `主机 ${i}`,
      count: i,
    }))
    renderUI(
      <DataTable
        columns={treeCols}
        data={many}
        getRowId={(r) => r.id}
        virtual={{ rowHeight: 40, height: 400 }}
      />,
    )
    const rendered = screen.getAllByRole('row').length
    expect(rendered).toBeLessThan(100)
    expect(screen.getByText('主机 0')).toBeInTheDocument()
    expect(screen.queryByText('主机 4999')).not.toBeInTheDocument()
  })
})

describe('EditableCell', () => {
  function Harness({ onSave }: { onSave: (v: number | null) => void }) {
    const [v, setV] = useState<number | null>(4)
    return (
      <EditableCell
        label="CPU"
        type="number"
        value={v}
        validate={(x) => (x == null || x < 1 ? '至少 1 核' : undefined)}
        onSave={(x) => {
          onSave(x)
          setV(x)
        }}
      />
    )
  }

  it('回车保存，Esc 取消，校验不过时留在编辑状态', async () => {
    const user = userEvent.setup()
    const onSave = vi.fn()
    renderUI(<Harness onSave={onSave} />)
    await user.click(screen.getByRole('button', { name: /CPU：4/ }))
    const input = screen.getByRole('textbox', { name: 'CPU' })
    await user.clear(input)
    await user.type(input, '0{Enter}')
    expect(onSave).not.toHaveBeenCalled()
    expect(input).toHaveAttribute('aria-invalid', 'true')
    await user.clear(input)
    await user.type(input, '8{Enter}')
    expect(onSave).toHaveBeenCalledWith(8)
    await waitFor(() => expect(screen.getByRole('button', { name: /CPU：8/ })).toBeInTheDocument())
    await user.click(screen.getByRole('button', { name: /CPU：8/ }))
    await user.type(screen.getByRole('textbox', { name: 'CPU' }), '9{Escape}')
    expect(screen.getByRole('button', { name: /CPU：8/ })).toBeInTheDocument()
    expect(onSave).toHaveBeenCalledTimes(1)
  })
})
