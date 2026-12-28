import { expect, it } from 'vitest'

import { manifestClusterState } from '../manifestCluster'

const cluster = {
  scope: 'lab',
  kind: 'k8s_cluster',
  source: 'environment',
  status: 'test_failed',
  enabled: true,
  configured: true,
}

it('登记过集群就能预览，测试没通过也可以；停用和没登记分开说', () => {
  expect(manifestClusterState('lab', cluster)).toBe('ready')
  expect(manifestClusterState('lab', { ...cluster, enabled: false, configured: false })).toBe(
    'disabled',
  )
  expect(manifestClusterState('lab', { ...cluster, source: 'unconfigured' })).toBe('missing')
  expect(manifestClusterState('lab')).toBe('unknown')
})
