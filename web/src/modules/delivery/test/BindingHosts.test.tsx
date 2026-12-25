import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import type { ServiceBinding } from '../api'
import { BindingHosts, groupHint } from '../sections/BindingHosts'

const H = msg.delivery.sitePlan.bindingHosts
const show = (binding?: Partial<ServiceBinding>) =>
  render(
    <BindingHosts
      binding={binding as ServiceBinding | undefined}
      groupName={(id) => (id === 'g' ? '核心库' : undefined)}
    />,
  )

it('没有主机也没有分组才算未规划', () => {
  show({ hosts: [] })
  expect(screen.getByText(msg.delivery.sitePlan.noBinding)).toBeTruthy()
})

it('只选了动态分组时写明分组和现在命中几台', () => {
  show({ hosts: [], dynamicGroupId: 'g', groupHosts: ['db-01', 'db-02'] })
  expect(screen.getByText(H.group('核心库', 2)).closest('[data-tag]')?.getAttribute('title')).toBe(
    'db-01、db-02',
  )
  expect(screen.queryByText(msg.delivery.sitePlan.noBinding)).toBeNull()
})

it('主机和分组一起列；分组被删掉时标成错误', () => {
  show({ hosts: ['app-01'], dynamicGroupId: 'old', groupMissing: true })
  expect(screen.getByText('app-01')).toBeTruthy()
  expect(screen.getByText(H.missing)).toBeTruthy()
})

it('选分组时说明现在命中哪几台', () => {
  expect(groupHint(undefined)).toBe(H.help)
  expect(groupHint([])).toBe(H.none)
  expect(groupHint(['a', 'b'])).toBe(H.now(2, 'a、b'))
})
