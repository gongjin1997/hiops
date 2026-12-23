import type { Action, Run } from '@/types/api'

export const actionText: Record<Action, string> = {
  install: '安装',
  upgrade: '升级',
  update: '改设置',
  rollback: '回退',
  check: '检查',
  uninstall: '卸载',
}

/** 这一次做的是什么：安装 1.0、升级 1.0 → 1.1 */
export const runTitle = (r: Pick<Run, 'action' | 'version' | 'oldVersion'>) =>
  `${actionText[r.action]} ${
    r.oldVersion && r.oldVersion !== r.version ? `${r.oldVersion} → ${r.version}` : r.version
  }`
