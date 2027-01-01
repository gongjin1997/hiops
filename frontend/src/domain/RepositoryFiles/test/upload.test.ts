import { validArtifact } from '../catalog'
import { expect, it } from 'vitest'
import { acceptable, matches } from '../upload'

const artifact = {
  id: 'a',
  filename: 'a.tgz',
  name: 'artifact',
  version: '2',
  size: 8,
  sha256: 'e'.repeat(64),
}
it.each([0, 1, 128 * 2 ** 20, 128 * 2 ** 20 + 1, 2 ** 30 + 1, 12 * 2 ** 30 + 1])(
  'artifact length %i',
  (size) => {
    expect(acceptable({ name: 'sample', size } as File)).toBe(size > 0)
  },
)
it.each(['.', '..', 'bad/name', '\\bad', 'a\nb'])('invalid filename %s', (name) => {
  expect(acceptable({ name, size: 1 } as File)).toBe(false)
})
it.each(['id', 'version', 'size', 'name', 'filename', 'sha256'])('receipt mismatch %s', (key) => {
  expect(matches(artifact, { ...artifact, [key]: 'mismatch' })).toBe(false)
})

it.each([{ id: '../fake' }, { filename: 'bad/file' }, { size: -1 }, { sha256: ['a'.repeat(64)] }])(
  '拒绝不符合仓库约束的制品回执 %o',
  (change) => {
    expect(validArtifact({ ...artifact, ...change } as typeof artifact)).toBe(false)
  },
)
