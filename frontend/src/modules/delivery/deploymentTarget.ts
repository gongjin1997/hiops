import type { ServiceBinding, ServiceSpec } from '@/api/schema'

/** 只有同时提供脚本和清单的服务才接受当前环境的选择。 */
export function deploymentTarget(
  service: Pick<ServiceSpec, 'deployMode'>,
  binding?: Pick<ServiceBinding, 'targetKind'>,
) {
  return service.deployMode === 'dual'
    ? binding?.targetKind === 'container'
      ? 'container'
      : 'host'
    : service.deployMode
}
