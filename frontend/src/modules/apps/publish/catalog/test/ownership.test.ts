import { afterEach, expect, it, vi } from 'vitest'
import { api } from '@/lib/request/client'
import type { Access } from '../access'
import { configs, revision } from '../data'
import { applicationOf, eligible, sameOwner } from '../ownership'
import { recheck } from '../../deploySteps/model'

const s: Access = {
  env: 'main',
  key: 'test',
  current: () => true,
  config: true,
  artifact: true,
  upload: true,
  create: true,
}
const signal = new AbortController().signal
const file = {
  id: 'f',
  name: 'settings',
  application: 'orders',
  version: 1,
  versionId: 'v1',
  content: '',
}
const other = { ...file, id: 'g', application: 'billing', versionId: 'v2' }
const shared = { ...file, id: 'h', application: undefined, versionId: 'v3' }
afterEach(() => vi.restoreAllMocks())
it.each([null, 0, {}, '', ' ', 'x ', 'x\t', false])(
  'does not reinterpret invalid ownership as unassigned %#',
  (application) => {
    expect(() => applicationOf({ application: application as string })).toThrow()
  },
)
it.each([file, other, shared])('reads the returned owner only %#', (row) => {
  const input = { ...row }
  const value = revision(input)
  expect(value.application).toEqual(row.application)
  expect(value).not.toHaveProperty('content')
  expect(eligible(value, file.application)).toBe(row !== other)
  expect(eligible(value, '')).toBe(false)
})
it.each([other, shared])('rejects reassignment in any history row %#', (row) => {
  expect(sameOwner(file, row)).toBe(false)
  vi.spyOn(api, 'get').mockResolvedValue({
    items: [{ ...row, id: file.id, version: 2, versionId: 'next' }, file],
  })
  return expect(configs(s, signal)).rejects.toThrow()
})
it.each([
  ['orders', 'v1', 'billing', 'v2', true],
  ['orders', 'v1', 'billing', 'v1', false],
  ['orders', 'v3', 'billing', 'v3', true],
  ['orders', 'v2', 'billing', 'v2', false],
  ['removed', 'v3', 'billing', 'v3', false],
])('checks each step of a shared target %s %s %s %s', async (a, va, b, vb, ok) => {
  const test = (application: string, configVersionId: string) => ({
    release: {
      application,
      configVersionId,
      artifactId: 'pkg',
      nodeIds: ['node'],
      name: 'test',
    },
  })
  const rows = [file, other, shared]
  const get = vi.spyOn(api, 'get').mockImplementation(async (path) => {
    const last = path.split('/').pop()!
    const data: Record<string, unknown[]> = {
      applications: [
        { id: 'orders', name: 'orders' },
        { id: 'billing', name: 'billing' },
      ],
      artifacts: [
        {
          id: 'pkg',
          name: 'a',
          version: '1',
          filename: 'app.jar',
          sha256: 'a'.repeat(64),
          size: 1,
        },
      ],
      nodes: [{ id: 'node', name: 'n', projectId: 'main' }],
      files: rows,
    }
    return { items: data[last] }
  })
  const result = await recheck('main', [test(a, va), test(b, vb)], signal)
  expect(!result).toBe(ok)
  if (ok) {
    const reads = get.mock.calls.map(([path]) => path.split('/').pop())
    expect(reads.sort()).toEqual(['applications', 'artifacts', 'files', 'nodes'])
    const req = get.mock.calls.find(([path]) => path.endsWith('/config-center/files'))
    expect(req?.[1]?.query).toEqual({ revisions: 'all' })
  }
})
