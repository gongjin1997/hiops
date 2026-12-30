import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { MemoryRouter } from '@/lib/router'
import { afterEach, expect, it } from 'vitest'
import type { Artifact } from '../../catalog/data'
import type { Option } from '../installation'
import { NodePicker } from '../Picker'
import T from '../text.json'

afterEach(cleanup)
const application = 'orders'
const artifact: Artifact = {
  id: 'target',
  name: 'orders',
  filename: 'orders.tar.gz',
  version: '3.0',
  size: 1,
  sha256: 'x',
}
const node = (
  id: string,
  artifactId: string,
  version: string,
  previous?: [string, string],
): Option => ({
  id,
  name: 'node-' + id,
  address: '10.0.0.' + id,
  installation: {
    state: 'known',
    application,
    artifactId,
    artifactName: 'orders',
    artifactVersion: version,
    releaseId: 'r',
    taskId: 't' + id,
    operation: 'deploy',
    ...(previous ? { previousArtifactId: previous[0], previousArtifactVersion: previous[1] } : {}),
  },
})
const rows = [
  node('1', 'target', '3.0', ['a', '2.0']),
  node('2', 'b', '1.5'),
  node('3', 'c', '2.0', ['d', '1.0']),
]

function mount(list = rows, path = '/') {
  render(
    <MemoryRouter initialEntries={[path]}>
      <NodePicker
        rows={list}
        artifact={artifact}
        application={application}
        initial={[]}
        cancel={() => undefined}
        confirm={() => undefined}
      />
    </MemoryRouter>,
  )
}

it('勾选节点后继续编辑保留已选项，撤销勾选后可直接返回', async () => {
  let closed = 0
  render(
    <TestShell>
      <MemoryRouter>
        <NodePicker
          rows={rows}
          artifact={artifact}
          application={application}
          initial={[]}
          cancel={() => closed++}
          confirm={() => undefined}
        />
      </MemoryRouter>
    </TestShell>,
  )
  const row = within(screen.getByText('node-2').closest('tr')!)
  const box = row.getByRole('checkbox')
  fireEvent.click(box)
  fireEvent.click(screen.getByRole('button', { name: '取消' }))
  fireEvent.click(await screen.findByRole('button', { name: '继续编辑' }))
  await waitFor(() => expect(box.getAttribute('aria-checked')).toBe('true'))
  expect(closed).toBe(0)
  fireEvent.click(box)
  fireEvent.click(screen.getByRole('button', { name: '取消' }))
  expect(closed).toBe(1)
})

it('表格里每台节点按自己的记录写上一版本，没有记录的写“—”，且总宽放得下 720 抽屉', () => {
  mount()
  const table = screen.getByRole('table')
  expect(within(table).getByRole('columnheader', { name: T.previous })).toBeTruthy()
  const cells = (id: string) =>
    within(screen.getByText('node-' + id).closest('tr')!).getAllByRole('cell')
  expect(cells('1').at(-1)!.textContent).toBe('2.0')
  expect(cells('2').at(-1)!.textContent).toBe('—')
  expect(cells('3').at(-1)!.textContent).toBe('1.0')
  const rawW =
    (table as HTMLTableElement).style.width || (table as HTMLTableElement).style.minWidth || ''
  expect(parseInt(rawW, 10)).toBeLessThanOrEqual(656)
})

it('蜂窝图的图例不再有全局的“上一版本”', () => {
  // 20 台以上才有蜂窝视图
  const many = Array.from({ length: 20 }, (_, i) =>
    i === 0 ? node('1', 'target', '3.0', ['a', '2.0']) : node(String(i + 1), 'b', '1.5'),
  )
  mount(many, '/?view=hex')
  const legend = screen.getByRole('group', { name: '图例' })
  expect(within(legend).queryByRole('button', { name: new RegExp(T.versions.v2) })).toBeNull()
  expect(within(legend).getByRole('button', { name: new RegExp(T.versions.v1) })).toBeTruthy()
  expect(within(legend).getByRole('button', { name: new RegExp(T.versions.v3) })).toBeTruthy()
})
