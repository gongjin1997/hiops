import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import type { StackRecord, StackListItem } from '@/api/schema'
import { hasRevision, versionHref } from './requests'
import L from './messages.json'
import { CopyText, Hint } from '@/kit'

type TemplateBinding = Pick<
  StackRecord,
  'templateName' | 'templateId' | 'templateVersion' | 'templateRevision'
>

export function bindingName(row: TemplateBinding) {
  return [row.templateName || L.unknown, row.templateVersion].filter(Boolean).join(' · ')
}

function Binding({ env, row, canRead }: { env: string; row: TemplateBinding; canRead: boolean }) {
  const { templateId, templateVersion, templateRevision } = row
  const link =
    canRead &&
    hasRevision(templateId) &&
    hasRevision(templateVersion) &&
    hasRevision(templateRevision)
      ? versionHref(env, templateId, templateVersion, templateRevision)
      : undefined
  const label = row.templateName || templateVersion ? bindingName(row) : ''
  return (
    <span className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]">
      {link ? <Link to={link}>{label}</Link> : label}
      {templateId && templateVersion && templateRevision ? (
        <>
          <Hint>{L.revision}</Hint>
          <CopyText value={templateRevision} head={8} />
        </>
      ) : (
        <Hint>{L.missing}</Hint>
      )}
    </span>
  )
}

/** 列表单元格里的一行（D44）：应用堆栈写“模板 · 版本”，修订号在悬停说明里；运行组堆栈写“运行组名 · N 个成员”，
 *  成员的模板版本在悬停说明里。完整的版本和修订在执行详情里看（Bindings） */
export function BindingSummary({
  env,
  stack,
  groupName,
}: {
  env: string
  stack: StackListItem
  groupName?: string
}) {
  const perms = usePermissions(env)
  const canRead = !perms.error && perms.has('deploy.template:read')
  if (stack.runGroupId) {
    const members = stack.members ?? []
    const title = members
      .map((m) => (m.key ? m.key + msg.common.titleSep : '') + bindingName(m))
      .join('\n')
    return (
      <span title={title || L.missing}>
        <strong>{groupName || L.group}</strong>
        {stack.runGroupVersion && (
          <span className="text-muted-foreground">
            {msg.common.titleSep}
            {stack.runGroupVersion}
          </span>
        )}
        <span className="text-muted-foreground">
          {msg.common.titleSep}
          {msg.apps.stacks.memberCount(members.length)}
        </span>
      </span>
    )
  }
  const { templateId, templateVersion, templateRevision } = stack
  const pinned = !!(templateId && templateVersion && templateRevision)
  const link =
    canRead &&
    hasRevision(templateId) &&
    hasRevision(templateVersion) &&
    hasRevision(templateRevision)
      ? versionHref(env, templateId, templateVersion, templateRevision)
      : undefined
  return (
    <span title={pinned ? L.revision + ' ' + templateRevision : L.missing}>
      {link ? <Link to={link}>{bindingName(stack)}</Link> : bindingName(stack)}
      {!pinned && (
        <span className="text-muted-foreground">
          {msg.common.titleSep}
          {L.missing}
        </span>
      )}
    </span>
  )
}

export function Bindings({ env, stack }: { env: string; stack: StackRecord }) {
  const perms = usePermissions(env)
  const canRead = !perms.error && perms.has('deploy.template:read')
  if (!stack.runGroupId) return <Binding env={env} row={stack} canRead={canRead} />
  if (!stack.members?.length) return <Hint>{L.missing}</Hint>
  return (
    <div className="flex flex-col gap-1">
      {stack.members.map((member, i) => (
        <div
          className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]"
          key={member.key || i}
        >
          <strong>{member.key}</strong>
          <Binding env={env} row={member} canRead={canRead} />
        </div>
      ))}
    </div>
  )
}
