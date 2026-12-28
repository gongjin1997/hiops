// 动态分组的条件：怎么写成一句话，每个字段的值从哪里选。
import type { MasterDataItem } from '@/api/schema'
import { msg } from '@/i18n'
import type { Kind } from '@/lib/kind'
import { labelOf, statusOptions } from '@/lib/status'
import type { GroupCondition, TopologyNode } from '../api'
import { masterPlaces, type Place, topologyPlaces } from '../places'

const G = msg.assets.groups

export type ConditionField = GroupCondition['field']

const kinds: Partial<Record<ConditionField, Kind>> = {
  hostName: 'host',
  address: 'host',
  region: 'region',
  securityZone: 'zone',
  topologyNode: 'module',
  channelType: 'agent',
}
export const conditionKind = (field: ConditionField): Kind => kinds[field] ?? 'other'

export type Choices = Partial<Record<ConditionField, Place[]>>

/** 有固定取值的字段从列表里选；区域、业务节点存编号，改名以后条件照样成立。 */
export function conditionChoices(
  master: MasterDataItem[] | undefined,
  topology: TopologyNode[] | undefined,
): Choices {
  return {
    region: masterPlaces(master, 'region'),
    securityZone: masterPlaces(master, 'security_domain'),
    topologyNode: topologyPlaces(topology),
    lifecycleStatus: statusOptions('hostLifecycle').filter((o) => o.value !== 'retired'),
    channelType: Object.entries(msg.assets.channel).map(([value, label]) => ({ value, label })),
  }
}

export function conditionText(c: GroupCondition, choices: Choices) {
  const value = choices[c.field]?.find((o) => o.value === c.value)?.label ?? c.value ?? ''
  return G.condition(
    c.field === 'label'
      ? G.labelField(c.key ?? '')
      : labelOf(G.fields, c.field, 'assets.groupField'),
    labelOf(G.ops, c.op, 'assets.groupOp'),
    value,
  )
}

/** 每个条件都填完整了才去预览。 */
export const conditionReady = (c: GroupCondition | undefined) =>
  !!c?.field && !!c.op && (c.field === 'label' ? !!c.key?.trim() : !!c.value?.trim())

/** 去掉界面上切换字段留下的多余内容。 */
export const cleanCondition = (c: GroupCondition): GroupCondition => ({
  field: c.field,
  op: c.op,
  value: c.value?.trim() ?? '',
  ...(c.field === 'label' && { key: c.key?.trim() ?? '' }),
})
