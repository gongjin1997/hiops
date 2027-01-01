import { expect, it } from 'vitest'
import { planServices } from '../planLinks'

it('不同回滚版本只定位唯一服务，由用户选择应查看的版本', () => {
  const items = ['r1', 'r2'].map((toVersionId) => ({
    toVersionId,
    action: 'rollback',
    serviceName: 'service a',
  }))
  expect(planServices('lab', 'checks', 'v1', items)).toBe(
    '/console/env/lab/delivery/versions?view=checks&service=service+a',
  )
  expect(planServices('lab', 'instances', 'v1', items.slice(1))).toBe(
    '/console/env/lab/delivery/versions/r2/instances?service=service+a',
  )
})

it('缩容项的脚本来源不覆盖工程版本，多服务按整版查看', () => {
  expect(
    planServices('lab', 'checks', 'v1', [
      { action: 'remove', toVersionId: 'v0', serviceName: 'old' },
      { action: 'install', serviceName: 'a' },
      { action: 'install', serviceName: 'b' },
    ]),
  ).toBe('/console/env/lab/delivery/versions/v1/checks')
})
