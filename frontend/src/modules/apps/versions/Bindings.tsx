import type { StackMember, StackRecord } from '@/api/schema'
import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { versionHref } from './requests'
import L from './messages.json'
import { CopyText, Hint } from '@/kit'

type Binding = Pick<
  StackRecord | StackMember,
  'templateId' | 'templateName' | 'templateVersion' | 'templateRevision'
>

const bindingName = (row: Binding) => [row.templateName, row.templateVersion].join(' · ')

function TemplateLink({ env, row }: { env: string; row: Binding }) {
  const canRead = usePermissions(env).has('deploy.template:read')
  const { templateId = '', templateVersion = '', templateRevision } = row
  if (!canRead) return <>{bindingName(row)}</>
  return (
    <Link to={versionHref(env, templateId, templateVersion, templateRevision)}>
      {bindingName(row)}
    </Link>
  )
}

function Pinned({ env, row }: { env: string; row: Binding }) {
  return (
    <span className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]">
      <TemplateLink env={env} row={row} />
      <Hint>{L.revision}</Hint>
      <CopyText value={row.templateRevision} head={8} />
    </span>
  )
}

/** 列表单元格里的一行（D44）：应用堆栈写“模板 · 版本”，修订号在悬停说明里；运行组堆栈写“运行组名 · N 个成员”，
 *  成员的模板版本在悬停说明里。完整的版本和修订在执行详情里看（Bindings） */
export function BindingSummary({ env, stack }: { env: string; stack: StackRecord }) {
  if (!stack.runGroupId)
    return (
      <span title={L.revision + ' ' + stack.templateRevision}>
        <TemplateLink env={env} row={stack} />
      </span>
    )
  const members = stack.members ?? []
  return (
    <span title={members.map((m) => m.key + msg.common.titleSep + bindingName(m)).join('\n')}>
      <strong>{stack.runGroupName || L.group}</strong>
      <span className="text-muted-foreground">
        {msg.common.titleSep}
        {stack.runGroupVersion}
        {msg.common.titleSep}
        {msg.apps.stacks.memberCount(members.length)}
      </span>
    </span>
  )
}

export function Bindings({ env, stack }: { env: string; stack: StackRecord }) {
  if (!stack.runGroupId) return <Pinned env={env} row={stack} />
  return (
    <div className="flex flex-col gap-1">
      {stack.members?.map((member) => (
        <div
          className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]"
          key={member.key}
        >
          <strong>{member.key}</strong>
          <Pinned env={env} row={member} />
        </div>
      ))}
    </div>
  )
}
