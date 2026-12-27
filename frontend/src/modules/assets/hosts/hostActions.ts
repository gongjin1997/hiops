// 一台主机能做哪些操作。列表的操作列和主机详情用同一份，状态不对时写明原因。
import { msg } from '@/i18n'
import type { RowActionDef } from '@/kit'
import type { Host } from '../api'
import type { HostAction } from '../hostForms'

const H = msg.assets.hosts
const U = msg.assets.hostDetail.usage

export type HostIntent = HostAction | { kind: 'edit' }

export function hostActions(
  host: Host,
  start: (intent: HostIntent) => void,
  /** 生产环境的名称：退役时要核对 */
  production?: string,
): RowActionDef[] {
  const { lifecycleStatus: state, activeRequest: use } = host
  if (state === 'retired')
    return [
      {
        key: 'restore',
        label: H.restore,
        onClick: () => start({ kind: 'lifecycle', to: 'active' }),
      },
    ]
  const lifecycle = (key: string, label: string, to: string): RowActionDef => ({
    key,
    label,
    onClick: () => start({ kind: 'lifecycle', to }),
  })
  return [
    { key: 'edit', label: H.edit, onClick: () => start({ kind: 'edit' }) },
    use
      ? {
          key: 'return',
          label: use.state === 'requested' ? U.withdraw : U.giveBack,
          onClick: () =>
            start({ kind: use.state === 'requested' ? 'withdraw' : 'return', record: use }),
        }
      : { key: 'use', label: H.registerUse, onClick: () => start({ kind: 'use' }) },
    ...(state !== 'active' ? [lifecycle('active', H.setActive, 'active')] : []),
    ...(state !== 'maintenance' ? [lifecycle('maintenance', H.setMaintenance, 'maintenance')] : []),
    {
      key: 'retire',
      label: H.retire,
      danger: true,
      onClick: () => start({ kind: 'retire', production }),
      ...(use && { disabled: true, disabledReason: H.retireBlocked }),
    } as RowActionDef,
  ]
}
