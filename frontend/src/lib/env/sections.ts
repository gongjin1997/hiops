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
