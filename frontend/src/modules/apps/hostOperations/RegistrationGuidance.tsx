import { Link } from '@/lib/router'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { Notice } from '@/kit'
import O from './messages.json'

/** 主机操作步骤要用平台自带的脚本，提示去哪里登记和同步；没有权限的入口不显示。 */
export function HostActionNotice({
  env,
  body,
  version,
}: {
  env: string
  body: string
  version?: string
}) {
  const perms = usePermissions(env)
  const scripts = perms.has('ops.record:read')
  const register = scripts && perms.has('ops.script:write')
  const nodes = perms.has('node.agent:read')
  return (
    <Notice
      action={
        (scripts || nodes) && (
          <div className="flex flex-wrap items-center gap-3">
            {scripts && (
              <Link to={envHref(env, 'ops/scripts')}>
                {register ? O.goScriptsRegister : O.goScriptsView}
              </Link>
            )}
            {nodes && <Link to={envHref(env, 'assets/nodes')}>{O.goNodes}</Link>}
          </div>
        )
      }
    >
      <div className="flex flex-col gap-1">
        <span>{body}</span>
        {version && (
          <span>
            {O.versionPrefix}
            {version}
          </span>
        )}
        {!register && <span>{O.needScriptWrite}</span>}
      </div>
    </Notice>
  )
}
