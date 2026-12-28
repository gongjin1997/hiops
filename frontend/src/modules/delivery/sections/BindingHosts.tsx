// 部署规划里一个服务装到哪些主机：直接选的主机，加上动态分组现在命中的主机。
import { msg } from '@/i18n'
import { Hint, KindTag, Mono, StatusTag } from '@/kit'
import { type DynamicGroup, useHosts } from '@/lib/query/hosts'
import type { ServiceBinding } from '../api'

const H = msg.delivery.sitePlan.bindingHosts
const SHOWN = 6

const names = (hosts: string[]) =>
  hosts.slice(0, SHOWN).join(msg.common.listSep) +
  (hosts.length > SHOWN ? H.more(hosts.length) : '')

export function BindingHosts({
  binding,
  groupName,
}: {
  binding: ServiceBinding | undefined
  /** 分组名称还没读到时显示编号 */
  groupName: (id: string) => string | undefined
}) {
  const hosts = binding?.hosts ?? []
  const group = binding?.dynamicGroupId
  if (!hosts.length && !group) return <Hint>{msg.delivery.sitePlan.noBinding}</Hint>
  const matched = binding?.groupHosts ?? []
  return (
    <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 whitespace-normal py-1">
      {hosts.length > 0 && (
        <span className="min-w-0 truncate" title={hosts.join(msg.common.listSep)}>
          <Mono>{names(hosts)}</Mono>
        </span>
      )}
      {group &&
        (binding.groupMissing ? (
          <StatusTag tone="error">{H.missing}</StatusTag>
        ) : (
          <KindTag kind="group" title={matched.length ? names(matched) : H.none}>
            {H.group(groupName(group) ?? group, matched.length)}
          </KindTag>
        ))}
    </span>
  )
}

/** 选分组时看到的说明：现在命中哪几台。 */
export function GroupHint({ env, group }: { env: string; group: DynamicGroup | undefined }) {
  const hosts = useHosts(env, !!group)
  if (!group || !hosts.data) return <>{H.help}</>
  const matched = hosts.data.filter((h) => group.hostIds.includes(h.id)).map((h) => h.hostName)
  return <>{matched.length ? H.now(matched.length, names(matched)) : H.none}</>
}
