// 内置模型对应平台里的哪种对象，它的实例在哪一页。
import type { Kind } from '@/lib/kind'

const known: Record<string, { kind: Kind; page: string }> = {
  m_host: { kind: 'host', page: 'assets/hosts' },
  m_process: { kind: 'process', page: 'assets/processes' },
  m_biz: { kind: 'business', page: 'assets/topology' },
  m_set: { kind: 'set', page: 'assets/topology' },
  m_module: { kind: 'module', page: 'assets/topology' },
  m_tenant: { kind: 'enterprise', page: 'assets/topology?tree=resource' },
  m_region: { kind: 'region', page: 'assets/topology?tree=resource' },
  m_security_area: { kind: 'zone', page: 'assets/topology?tree=resource' },
}

export const modelKind = (code: string): Kind => known[code]?.kind ?? 'model'
/** 实例所在的页面；自定义模型没有实例 */
export const modelPage = (code: string): string | undefined => known[code]?.page
