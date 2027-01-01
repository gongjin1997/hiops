import { envHref } from '@/lib/env'
import { sectionGroups, sectionPermissions } from './sections'
import { usePermissions } from '@/lib/auth'
import { usePageCrumbs } from '@/lib/page/meta'

type Category = keyof typeof sectionGroups
export function useSectionPanel<C extends Category>(
  env: string,
  category: C,
  active: (typeof sectionGroups)[C][number]['key'],
) {
  const perms = usePermissions(env)
  const sections = sectionGroups[category].filter((s) =>
    sectionPermissions(s).every((p) => !perms.error && perms.has(p)),
  )
  const current = sections.find((s) => s.key === active)
  usePageCrumbs(
    current && current.key !== sectionGroups[category][0].key ? [{ label: current.label }] : [],
  )
  return {
    tabs: {
      active,
      items: sections.map(({ key, label, path }) => ({ key, label, to: envHref(env, path) })),
    },
  }
}
