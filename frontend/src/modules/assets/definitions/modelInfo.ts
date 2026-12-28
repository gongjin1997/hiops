// 每种资产模型对应平台里的哪种对象，它的实例在哪一页。
import type { Kind } from '@/lib/kind'

export const modelInfo: Record<string, { kind: Kind; page: string }> = {
  host: { kind: 'host', page: 'assets/hosts' },
  process: { kind: 'process', page: 'assets/processes' },
  business: { kind: 'business', page: 'assets/topology' },
  cluster: { kind: 'set', page: 'assets/topology' },
  module: { kind: 'module', page: 'assets/topology' },
  enterprise: { kind: 'enterprise', page: 'assets/topology?tree=resource' },
  region: { kind: 'region', page: 'assets/topology?tree=resource' },
  zone: { kind: 'zone', page: 'assets/topology?tree=resource' },
}
