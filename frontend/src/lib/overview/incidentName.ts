import { formatMetricRoute } from '@/lib/format/routeName'
import { msg } from '@/i18n'

/**
 * 告警只写对象的名称，运维总览和告警事件用同一个：接口告警的原名是路由地址，换成中文名；
 * 服务端给服务检查加的前缀去掉，发生了什么由旁边的来源说明。
 */
export function incidentName(item: { kind: string; name: string; sourceId?: string }) {
  if (item.kind === 'api') return formatMetricRoute(item.sourceId || item.name)
  const prefix = msg.monitor.alerts.checkPrefix
  return item.kind === 'service_check' && item.name.startsWith(prefix)
    ? item.name.slice(prefix.length)
    : item.name
}
