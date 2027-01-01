// 可增删的一组字段与展开行（DESIGN.md「表单」“可增删的组”、DESIGN.md「表格」）：组以标题命名、操作在标题行；展开按钮的名称写清展开什么和哪一行。
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { Input } from '@/kit'
import {
  DataTable,
  Field,
  Form,
  FormGroup,
  IconButton,
  LOADED,
  rowExpansion,
  type Column,
} from '@/kit'

afterEach(cleanup)

const wrap = (node: ReactNode) => render(<>{node}</>)

it('每组是以标题命名的 group，组自己的操作在标题行，字段在组里', () => {
  const remove = vi.fn()
  wrap(
    <>
      <FormGroup
        title="步骤 1 · approve"
        extra={<IconButton danger label="删除步骤 1 · approve" icon={<span />} onClick={remove} />}
      >
        <Field label="步骤标识">
          <Input />
        </Field>
      </FormGroup>
      <FormGroup title="步骤 2 · deploy-orders">
        <Field label="步骤标识">
          <Input />
        </Field>
      </FormGroup>
    </>,
  )
  const groups = screen.getAllByRole('group')
  expect(
    groups.map(
      (g) =>
        g.getAttribute('aria-labelledby') &&
        document.getElementById(g.getAttribute('aria-labelledby')!)?.textContent,
    ),
  ).toEqual(['步骤 1 · approve', '步骤 2 · deploy-orders'])
  const first = screen.getByRole('group', { name: '步骤 1 · approve' })
  expect(within(first).getByLabelText('步骤标识')).toBeTruthy()
  fireEvent.click(within(first).getByRole('button', { name: '删除步骤 1 · approve' }))
  expect(remove).toHaveBeenCalledTimes(1)
  expect(
    within(screen.getByRole('group', { name: '步骤 2 · deploy-orders' })).queryByRole('button'),
  ).toBeNull()
})

type Row = { id: string; name: string; note: string }
const cols: Column<Row>[] = [{ key: 'name', title: '节点', width: 200, dataIndex: 'name' }]

it('展开列由 rowExpansion 生成：按钮名称写清展开什么和哪一行，展开后改成收起并带 aria-expanded', () => {
  wrap(
    <DataTable<Row>
      variant="inset"
      columns={cols}
      data={[{ id: '1', name: 'web-01', note: '已领取任务' }]}
      rowKey={(r) => r.id}
      query={LOADED}
      expansion={rowExpansion<Row>({
        show: '展开节点事件',
        hide: '收起节点事件',
        name: (r) => r.name,
        render: (r) => r.note,
      })}
      empty={{ title: '没有节点' }}
    />,
  )
  const open = screen.getByRole('button', { name: '展开节点事件 · web-01' })
  expect(open.getAttribute('aria-expanded')).toBe('false')
  fireEvent.click(open)
  const close = screen.getByRole('button', { name: '收起节点事件 · web-01' })
  expect(close.getAttribute('aria-expanded')).toBe('true')
  expect(screen.getByText('已领取任务')).toBeTruthy()
})

it('inset 表格里的工具栏没有左右内边距，搜索框和表头的底色对齐', () => {
  wrap(
    <DataTable<Row>
      variant="inset"
      columns={cols}
      data={[]}
      rowKey={(r) => r.id}
      query={LOADED}
      toolbar={{ search: { value: '', onChange: () => undefined, placeholder: '搜索节点' } }}
      empty={{ title: '没有节点' }}
    />,
  )
  expect(screen.getByRole('toolbar').className).not.toMatch(/\bpx-/)
})

it('一项里并排几个字段时，标签指向 forField 写的那一个', () => {
  wrap(
    <Form>
      <Form.Item label="内存申请" forField="amount">
        <div>
          <Form.Item name="amount" noStyle>
            <Input />
          </Form.Item>
          <Form.Item name="unit" noStyle>
            <Input aria-label="内存申请单位" />
          </Form.Item>
        </div>
      </Form.Item>
    </Form>,
  )
  const label = screen.getByText('内存申请') as HTMLLabelElement
  expect(label.control).toBe(screen.getByLabelText('内存申请'))
  expect(label.control).not.toBe(screen.getByLabelText('内存申请单位'))
})
