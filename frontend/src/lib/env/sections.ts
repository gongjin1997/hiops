import { msg } from '@/i18n'

export const planningPath = 'delivery/projects/planning'
export const planningTabs = ['environment', 'service', 'history'] as const

const labels = msg.apps.sections
export const sectionGroups = {
  'delivery.projects': [
    {
      key: 'projects',
      path: 'delivery/projects',
      label: msg.delivery.sections.projects,
      permission: 'delivery.project:read',
    },
    {
      key: 'planning',
      path: planningPath,
      label: msg.delivery.sections.planning,
      permission: 'delivery.param:read',
    },
    {
      key: 'ledger',
      path: 'delivery/projects/ledger',
      label: msg.delivery.sections.ledger,
      permission: 'delivery.project:read',
    },
  ],
  'apps.templates': [
    { key: 'templates', path: 'apps/templates', label: labels.templates },
    { key: 'software', path: 'apps/templates/software', label: labels.software },
    { key: 'groups', path: 'apps/templates/groups', label: labels.groups },
    { key: 'components', path: 'apps/templates/components', label: labels.components },
  ],
  'apps.workflows': [
    { key: 'workflows', path: 'apps/workflows', label: labels.workflows },
    { key: 'schedules', path: 'apps/workflows/schedules', label: labels.schedules },
  ],
} as const

type Section = (typeof sectionGroups)[keyof typeof sectionGroups][number]
export const sectionPermissions = (item: Section) => ('permission' in item ? [item.permission] : [])

// 入口和发布表单共用同一组条件。
export const quickReleasePermissions = [
  'ops.record:read',
  'config.file:read',
  'env.settings:read',
  'node.agent:read',
  'release.release:execute',
]
