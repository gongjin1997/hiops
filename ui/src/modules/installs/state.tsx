import { StatusDot } from '@/components/ui/badge'
import type { Tone } from '@/lib/dict'
import type { Action, InstallStatus } from '@/types/api'

export const actionText: Record<Action, string> = {
  install: '安装',
  upgrade: '升级',
  update: '改设置',
  rollback: '回退',
  check: '检查',
  uninstall: '卸载',
}

/** 装好了，没在做什么，也没出问题 */
export const settled = (s: InstallStatus) => s === 'ok' || s === 'installed'

/** 列表上按状态筛时的几类 */
export const stateGroups: { value: string; label: string; has: InstallStatus[] }[] = [
  { value: 'good', label: '正常', has: ['ok', 'installed'] },
  { value: 'doing', label: '正在做', has: ['running'] },
  { value: 'bad', label: '要处理', has: ['failed', 'unhealthy', 'offline'] },
]

/** 安装的状态。正在做、没做完时说清楚是在做什么；好不好看不出来的，不说成正常 */
export function InstallState({ status, action }: { status: InstallStatus; action: Action }) {
  const map: Record<InstallStatus, [Tone, string, string?]> = {
    running: ['info', `正在${actionText[action]}`],
    ok: ['success', '正常', '平台每 10 分钟自动检查一次'],
    unhealthy: ['danger', '检查没过'],
    installed: ['success', '已装好', '安装包没有写检查，服务好不好平台看不出来'],
    offline: ['warning', '有机器离线'],
    failed: ['danger', `${actionText[action]}没做完`],
    removed: ['neutral', '已卸载'],
    forgotten: ['neutral', '不再管理', '只删了平台上的记录，机器上的东西没动'],
  }
  const [tone, text, title] = map[status]
  return (
    <span title={title}>
      <StatusDot tone={tone} pulse={status === 'running'}>
        {text}
      </StatusDot>
    </span>
  )
}
