import { Link } from '@/lib/router'
import { envHref } from '@/lib/env'
import { Notice } from '@/kit'
import O from './messages.json'

export class HostStackRejectedError extends Error {
  readonly hostRejected = true
  constructor(message: string) {
    super(message)
    this.name = 'HostStackRejectedError'
  }
}

export interface HostActionNoticeProps {
  env: string
  permissions: readonly string[]
  type?: 'info' | 'warning' | 'error'
  title?: string
  body: string
  version?: string
}

/**
 * 内置主机步骤登记与同步条件提示：严格按当前环境真实权限展示可访问导航，
 * 无权限时不展示无效入口，绝不自动登记或回显未校验的服务端原始报错。
 */
export function HostActionNotice({
  env,
  permissions,
  type = 'info',
  title,
  body,
  version,
}: HostActionNoticeProps) {
  const canReadScripts = permissions.includes('ops.record:read')
  const canWriteScripts = canReadScripts && permissions.includes('ops.script:write')
  const canReadNodes = permissions.includes('node.agent:read')

  const action =
    canReadScripts || canReadNodes ? (
      <div className="flex flex-wrap items-center gap-3">
        {canReadScripts && (
          <Link to={envHref(env, 'ops/scripts')}>
            {canWriteScripts ? O.goScriptsRegister : O.goScriptsView}
          </Link>
        )}
        {canReadNodes && <Link to={envHref(env, 'assets/nodes')}>{O.goNodes}</Link>}
      </div>
    ) : undefined

  return (
    <Notice type={type} title={title} action={action}>
      <div className="flex flex-col gap-1">
        <span>{body}</span>
        {version && (
          <span>
            {O.versionPrefix}
            {version}
          </span>
        )}
        {!canWriteScripts && <span>{O.needScriptWrite}</span>}
      </div>
    </Notice>
  )
}
