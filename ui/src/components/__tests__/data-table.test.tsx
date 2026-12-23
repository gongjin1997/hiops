import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { DataTable, type ColumnDef } from '@/components/data-table'
import { renderUI } from '@/test/utils'

interface Row {
  id: string
  name: string
  cpu: number
}
const data: Row[] = [
  { id: '1', name: 'web-01', cpu: 4 },
  { id: '2', name: 'db-01', cpu: 16 },
]
const columns: ColumnDef<Row>[] = [
  { accessorKey: 'name', meta: { title: '名称' } },
  { accessorKey: 'cpu', meta: { title: 'CPU' }, enableSorting: true },
]

function Harness({
  onSort,
  onBatch,
}: {
  onSort?: (s?: string, o?: string) => void
  onBatch?: (ids: string[]) => void
}) {
  const [selected, setSelected] = useState<string[]>([])
  return (
    <DataTable
      columns={columns}
      data={data}
      getRowId={(r) => r.id}
      selection={{ selected, onChange: setSelected }}
      sorting={{ onChange: (s, o) => onSort?.(s, o) }}
      pagination={{ page: 1, pageSize: 20, total: 2, onChange: () => {} }}
      batchActions={(ids) => <button onClick={() => onBatch?.(ids)}>批量处理</button>}
    />
  )
}

describe('DataTable', () => {
  it('渲染表头和数据行', () => {
    renderUI(<Harness />)
    expect(screen.getByText('名称')).toBeInTheDocument()
    expect(screen.getByText('web-01')).toBeInTheDocument()
    expect(screen.getByText('共 2 条')).toBeInTheDocument()
  })

  it('勾选行后出现批量操作，并拿到选中的 id', async () => {
    const onBatch = vi.fn()
    renderUI(<Harness onBatch={onBatch} />)
    const rows = screen.getAllByRole('row')
    await userEvent.click(within(rows[2]).getByRole('checkbox'))
    expect(screen.getByText('已选 1 项')).toBeInTheDocument()
    await userEvent.click(screen.getByText('批量处理'))
    expect(onBatch).toHaveBeenCalledWith(['2'])
  })

  it('全选本页', async () => {
    renderUI(<Harness />)
    await userEvent.click(screen.getByLabelText('全选本页'))
    expect(screen.getByText('已选 2 项')).toBeInTheDocument()
  })

  it('点击可排序的表头触发排序', async () => {
    const onSort = vi.fn()
    renderUI(<Harness onSort={onSort} />)
    await userEvent.click(screen.getByRole('button', { name: /CPU/ }))
    expect(onSort).toHaveBeenCalledWith('cpu', 'asc')
  })

  it('没有数据时显示空状态', () => {
    renderUI(<DataTable columns={columns} data={[]} />)
    expect(screen.getByText('暂无数据')).toBeInTheDocument()
  })

  it('出错时显示错误和重试', async () => {
    const retry = vi.fn()
    renderUI(<DataTable columns={columns} error={new Error('服务器内部错误')} onRetry={retry} />)
    expect(screen.getByText('服务器内部错误')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /重试/ }))
    expect(retry).toHaveBeenCalled()
  })
})
