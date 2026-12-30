import type { DeploymentRecord, StackMember, StackRecord } from '@/api/schema'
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

/** 列表只展示成员数，在执行详情里查看成员的模板版本和修订号。 */
export function BindingSummary({ env, stack }: { env: string; stack: DeploymentRecord }) {
  if (stack.kind === 'template')
    return (
      <span title={L.revision + ' ' + stack.sourceRevision}>
        <TemplateLink
          env={env}
          row={{
            templateId: stack.sourceId,
            templateName: stack.sourceName,
            templateVersion: stack.sourceVersion,
            templateRevision: stack.sourceRevision,
          }}
        />
      </span>
    )
  return (
    <span>
      <strong>{stack.sourceName || L.group}</strong>
      <span className="text-muted-foreground">
        {msg.common.titleSep}
        {stack.sourceVersion}
        {msg.common.titleSep}
        {msg.apps.stacks.memberCount(stack.memberCount ?? 0)}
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
