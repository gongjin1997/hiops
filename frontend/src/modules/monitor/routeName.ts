import { msg } from '@/i18n'

const K = msg.monitor.metrics

function own(map: Record<string, string>, key: string): string | undefined {
  return Object.hasOwn(map, key) ? map[key] : undefined
}

const isParam = (seg: string) => seg.startsWith('{') || seg.startsWith(':')

/**
 * 接口路由的中文名：“动作 · 对象”。同一个对象下的列表、单条和子资源要分得开，
 * 所以读单条的后面写“详情”，对象后面还有路径的原样带上。
 */
export function formatMetricRoute(route: string): string {
  const trimmed = route.trim()
  const match = /^(GET|POST|PUT|PATCH|DELETE)\s+(\S+)$/i.exec(trimmed)
  const method = match ? match[1].toUpperCase() : ''
  const rawPath = match ? match[2] : trimmed
  const segments = rawPath
    .replace(/^.*?\/api\/v\d+\//, '')
    .replace(/^environments\/[^/]+\//, '')
    .split('/')
    .filter(Boolean)
  const cleaned = segments.filter((seg) => !isParam(seg))
  let resource: string | undefined
  /** 名称用掉了前几段 */
  let used = 0
  for (let len = Math.min(2, cleaned.length); len >= 1; len--) {
    const candidate = cleaned.slice(0, len).join('/')
    resource = own(K.routeResources, candidate)
    if (resource) {
      used = len
      break
    }
  }
  if (!resource) {
    for (let i = cleaned.length - 1; i >= 0; i--) {
      resource = own(K.routeResources, cleaned[i])
      if (resource) {
        used = i + 1
        break
      }
    }
  }
  const rest = cleaned.slice(used).join('/')
  const single = method === 'GET' && !rest && isParam(segments[segments.length - 1] ?? '')
  const methodLabel = method ? own(K.routeMethods, method) : undefined
  const target = [(resource ?? K.routeFallback) + (single ? K.routeSingle : ''), rest]
    .filter(Boolean)
    .join(K.routeSep)
  return methodLabel ? methodLabel + K.routeSep + target : target
}
