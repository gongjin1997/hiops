import { cleanup, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it } from 'vitest'
import { TestShell } from '@/testing/shell'
import type { FlowTemplateRow, ScheduleRecord } from '../../api'
import type { Session } from '../../workflowSession'
import { EffectiveBindings } from '../Fields'
import L from '../messages.json'

afterEach(cleanup)

const session = { env: 'lab', key: 'k', deploy: true } as Session
const template = {
  id: 'tpl',
  revision: 2,
  spec: {
    steps: [
      {
        key: 'api',
        kind: 'deploy',
        after: [],
        release: { application: 'expense-api', artifactId: 'pk1', nodeIds: ['n1', 'gone'] },
      },
    ],
  },
} as unknown as FlowTemplateRow
const row = {
  id: 's1',
  projectId: 'lab',
  templateId: 'tpl',
  revision: 2,
  bindings: { api: { artifactId: 'pk2' } },
} as unknown as ScheduleRecord

function mount(loaded: boolean) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, enabled: false } },
  })
  if (loaded)
    client.setQueryData(['lab', 'release', 'fixed', 'k'], {
      apps: [],
      artifacts: [{ id: 'pk2', name: 'expense-api', version: '3.8.2' }],
      nodes: [{ id: 'n1', name: 'app-01' }],
      history: [],
    })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <EffectiveBindings
          session={loaded ? session : { ...session, deploy: false }}
          template={template}
          row={row}
          detail={row}
        />
      </QueryClientProvider>
    </TestShell>,
  )
  return within(screen.getByRole('row', { name: /expense-api/ }))
}

it('定时任务写清每步部署什么：制品和节点用名称，没指定的配置说明沿用哪一份，本任务改过的字段有标记', () => {
  const api = mount(true)
  expect(api.getByText('expense-api 3.8.2')).toBeTruthy()
  expect(api.getByText('app-01、gone')).toBeTruthy()
  expect(api.getByText(L.lastConfig)).toBeTruthy()
  expect(api.getAllByText(L.own)).toHaveLength(1)
})

it('读不到目录时写编号，不留空', () => {
  const api = mount(false)
  expect(api.getByText('pk2')).toBeTruthy()
  expect(api.getByText('n1、gone')).toBeTruthy()
})
