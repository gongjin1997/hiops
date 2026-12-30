import { envHref } from '@/lib/env'
import { deploymentSections } from '@/lib/env/sections'
import { usePageCrumbs } from '@/lib/page/meta'

type Category = keyof typeof deploymentSections
export function useDeploymentPanel<C extends Category>(
  env: string,
  category: C,
  active: (typeof deploymentSections)[C][number]['key'],
) {
  const sections = deploymentSections[category]
  const current = sections.find((s) => s.key === active)
  usePageCrumbs(current && current.key !== category ? [{ label: current.label }] : [])
  return {
    tabs: {
      active,
      items: sections.map(({ key, label, path }) => ({ key, label, to: envHref(env, path) })),
    },
  }
}
