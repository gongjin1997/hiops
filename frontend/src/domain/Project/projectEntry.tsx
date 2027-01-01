import { msg } from '@/i18n'
import { Button } from '@/kit'
import type { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { projectCreateHref } from '@/lib/env/product'
import { Link } from '@/lib/router'

type Access = ReturnType<typeof usePermissions>

export const canCreateProject = (access: Access) =>
  !access.error && !access.loading && access.all('delivery.project:read', 'delivery.project:write')

export function projectLink(
  env: string,
  access: Access,
  options: { versionId?: string; label?: string; services?: readonly string[] },
) {
  if (!canCreateProject(access)) return null
  const { versionId, label, services } = options
  return (
    <Button asChild>
      <Link to={projectCreateHref(env, versionId, services)}>
        {label ??
          (services?.length ? msg.delivery.params.redeploy : msg.delivery.create.deployVersion)}
      </Link>
    </Button>
  )
}

// 页面已有权限和工程总数。入口无需另查版本、模板或主机，也不猜测现场是否已准备好。
export function projectEntry(env: string, access: Access) {
  const L = msg.delivery.list
  const ready = !access.error && !access.loading
  const prepare = ready && access.all('deploy.template:read', 'deploy.stack:execute')
  const create = canCreateProject(access) && { label: L.newProject, to: projectCreateHref(env) }
  return {
    title: L.empty,
    description: prepare && create ? L.firstProject : L.emptyDesc,
    prepare: prepare && (
      <Button variant="outline" asChild>
        <Link to={envHref(env, 'apps/templates/software')}>{L.prepare}</Link>
      </Button>
    ),
    create,
  }
}
