import { afterEach, expect, it, vi } from 'vitest'
import { api } from '@/lib/request/client'
import type { Access } from '../access'
import { artifacts, configs, metadata, nodes, revision, verifyRelease } from '../data'
import { acceptable, matches } from '../transfers'

const s: Access = {
  env: 'e',
  key: 'test',
  current: () => true,
  settings: true,
  artifact: true,
  config: true,
  upload: true,
  edit: true,
  create: true,
}
const artifact = {
  id: 'a',
  filename: 'a.tgz',
  name: 'artifact',
  version: '2',
  size: 8,
  sha256: 'e'.repeat(64),
}
const file = {
  id: 'cfg',
  name: 'example',
  version: 1,
  versionId: 'rev1',
  content: 'one',
}
const newer = { ...file, version: 2, versionId: 'rev2', content: 'two' }
const node = { id: 'host', projectId: 'e', name: 'h' }
const payload = {
  application: 'app',
  name: 'test',
  artifactId: 'a',
  configVersionId: 'rev1',
  nodeIds: ['host'],
}
const request = new AbortController()
const signal = request.signal
afterEach(() => vi.restoreAllMocks())

it.each([0, 1, 128 * 2 ** 20, 128 * 2 ** 20 + 1])('artifact length %i', (size) => {
  expect(acceptable({ name: 'sample', size } as File)).toBe(size > 0 && size <= 128 * 2 ** 20)
})
it.each(['.', '..', 'bad/name', '\\bad', 'a\nb'])('invalid filename %s', (name) => {
  expect(acceptable({ name, size: 1 } as File)).toBe(false)
})
it.each(['id', 'version', 'size', 'name', 'filename', 'sha256'])('receipt mismatch %s', (key) => {
  expect(matches(artifact, { ...artifact, [key]: 'mismatch' })).toBe(false)
})
it('does not expose configuration content in options', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue({ items: [newer, file] })
  const result = await configs(s, signal)
  expect(result).toEqual([
    { id: file.id, name: file.name, versions: [revision(newer), revision(file)] },
  ])
  expect(JSON.stringify(result)).not.toContain('content')
  expect(get).toHaveBeenCalledTimes(1)
  expect(get).toHaveBeenCalledWith(
    '/environments/e/config-center/files',
    expect.objectContaining({ query: { revisions: 'all' } }),
  )
})
it.each([
  { projectId: 'foreign' },
  { name: 'changed' },
  { versionId: '' },
  { versionId: newer.versionId },
  { version: 2 },
  { version: 0 },
  { version: 1.5 },
])('rejects malformed history %o', (change) => {
  vi.spyOn(api, 'get').mockResolvedValue({ items: [newer, { ...file, ...change }] })
  return expect(configs(s, signal)).rejects.toThrow()
})
it.each([{ id: 'other' }, { name: 'changed' }, { application: 'another' }])(
  'rejects reassigned revision %o',
  async (change) => {
    vi.spyOn(api, 'get').mockImplementation(async (path) => ({
      items: path.endsWith('/nodes')
        ? [node]
        : path.endsWith('/config-center/files')
          ? [{ ...file, ...change }]
          : [artifact],
    }))
    await expect(verifyRelease(s, payload, file, artifact, signal)).rejects.toThrow()
  },
)
it('does not send a file id as a revision id', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (path) => ({
    items: path.endsWith('/nodes')
      ? [node]
      : path.endsWith('/config-center/files')
        ? [newer, file]
        : [artifact],
  }))
  await verifyRelease(s, payload, file, artifact, signal)
  await expect(
    verifyRelease(s, { ...payload, configVersionId: file.id }, file, artifact, signal),
  ).rejects.toThrow()
})
it('refuses repeated nodes and more than 1000 nodes', async () => {
  for (const nodeIds of [[], ['host', 'host'], Array.from({ length: 1001 }, (_, i) => String(i))])
    await expect(
      verifyRelease(s, { ...payload, nodeIds }, file, artifact, signal),
    ).rejects.toThrow()
})
it('refuses the whole page when a node belongs to another environment', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    items: [node, { ...node, id: 'b', projectId: 'other' }],
  })
  await expect(nodes(s, signal)).rejects.toThrow()
})
it('only lists active nodes', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    items: [node, { ...node, id: 'c', disabledAt: 'now' }],
  })
  expect((await nodes(s, signal)).map((n) => n.id)).toEqual(['host'])
})
it('clears stale identity and cross-environment results', async () => {
  const read = vi.spyOn(api, 'get').mockResolvedValue({ items: [{ ...artifact, projectId: 'e2' }] })
  await expect(artifacts(s, signal)).rejects.toThrow()
  await expect(artifacts({ ...s, current: () => false }, signal)).rejects.toThrow()
  await expect(artifacts({ ...s, env: 'e2', artifact: false }, signal)).rejects.toThrow()
  expect(read).toHaveBeenCalledTimes(1)
})

it.each(['executable', 'elasticsearch-tar'] as const)(
  'preserves declared format %s',
  (packageFormat) => {
    expect(metadata({ ...artifact, packageFormat, filename: 'same.txt' }).packageFormat).toBe(
      packageFormat,
    )
  },
)
it('保留产品版本的来源，不通过文件名猜测软件包格式', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    items: [{ ...artifact, filename: 'elasticsearch.tar.gz', fromVersion: true }],
  })
  expect(await artifacts(s, signal)).toMatchObject([
    { id: artifact.id, fromVersion: true, packageFormat: undefined },
  ])
})
it('制品列表必须带 items 字段', async () => {
  vi.spyOn(api, 'get').mockResolvedValue([artifact])
  await expect(artifacts(s, signal)).rejects.toThrow()
})
