import { msg } from '@/i18n'

const labels = msg.apps.sections
export const deploymentSections = {
  templates: [
    { key: 'templates', path: 'apps/templates', label: labels.templates },
    { key: 'groups', path: 'apps/templates/groups', label: labels.groups },
    { key: 'components', path: 'apps/templates/components', label: labels.components },
  ],
  workflows: [
    { key: 'workflows', path: 'apps/workflows', label: labels.workflows },
    { key: 'schedules', path: 'apps/workflows/schedules', label: labels.schedules },
  ],
} as const

// 入口和发布表单共用同一组条件。
export const quickReleasePermissions = [
  'ops.record:read',
  'config.file:read',
  'env.settings:read',
  'node.agent:read',
  'release.release:execute',
]
