import { planningPath } from './sections'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'

export type ServiceView = 'services' | 'checks' | 'instances'

// 未知版本时先选版本。现网实例按环境与产品归属，不能把列表第一项当作部署版本。
export function serviceHref(
  env: string,
  versionId?: string,
  view: ServiceView = 'services',
  service?: string,
) {
  const query = new URLSearchParams()
  if (!versionId && view !== 'services') query.set('view', view)
  if (service && view !== 'services') query.set('service', service)
  const suffix = versionId ? `/${enc(versionId)}${view === 'services' ? '' : `/${view}`}` : ''
  return envHref(env, `delivery/versions${suffix}${query.toString() ? `?${query}` : ''}`)
}

export function planHref(env: string, versionId?: string, tab = 'plan') {
  const path = tab === 'plan' ? planningPath : planningPath + '/' + tab
  return envHref(env, path + (versionId ? '?' + new URLSearchParams({ versionId }) : ''))
}

export function projectCreateHref(
  env: string,
  versionId?: string,
  services: readonly string[] = [],
) {
  if (!versionId) return envHref(env, 'delivery/projects/new')
  const query = new URLSearchParams({ versionId })
  for (const name of services) query.append('service', name)
  return envHref(env, `delivery/projects/new?${query}`)
}

export type ManifestRef = { product: string; serviceName: string }

export const manifestKey = ({ product, serviceName }: ManifestRef) =>
  enc(product) + '/' + enc(serviceName)
export const manifestLabel = ({ product, serviceName }: ManifestRef) =>
  product + ' / ' + serviceName
export const manifestHref = (env: string, ref: ManifestRef) =>
  envHref(env, 'config/manifests/' + manifestKey(ref))
