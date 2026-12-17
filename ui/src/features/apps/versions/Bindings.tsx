import { Link } from "react-router";
import { msg } from "@/i18n";
import { usePermissions } from "@/lib/auth";
import type { DeployStack, TemplateBinding } from "../api";
import { hasRevision, versionHref } from "./requests";
import L from "./messages.json";
import s from "./versions.module.css";
import { CopyText, Hint } from "@/foundation";
import { Flex } from "antd";

export function bindingName(row: TemplateBinding) {
  return [row.templateName || L.unknown, row.templateVersion].filter(Boolean).join(" · ");
}

function Binding({ env, row, canRead, compact }: { env: string; row: TemplateBinding; canRead: boolean; compact?: boolean }) {
  const { templateId, templateVersion, templateRevision } = row;
  const link = canRead && hasRevision(templateId) && hasRevision(templateVersion) && hasRevision(templateRevision)
    ? versionHref(env, templateId, templateVersion, templateRevision) : undefined;
  const label = (row.templateName || templateVersion) ? bindingName(row) : "";
  if (compact) {
    const revShort = templateId && templateVersion && templateRevision ? templateRevision.slice(0, 8) : "";
    const title = [label, templateRevision ? `${L.revision} ${templateRevision}` : L.missing].filter(Boolean).join(" · ");
    return (
      <span className={s.bindingCompact} title={title}>
        {link ? <Link className={s.bindingName} to={link}>{label}</Link> : label && <span className={s.bindingName}>{label}</span>}
        {revShort ? <span className={s.bindingMeta}>{revShort}</span> : <span className={s.bindingMeta}>{L.missing}</span>}
      </span>
    );
  }
  return <span className={s.binding}>
    {link ? <Link to={link}>{label}</Link> : label}
    {templateId && templateVersion && templateRevision ?
      <><Hint>{L.revision}</Hint><CopyText value={templateRevision} head={8} /></> : <Hint>{L.missing}</Hint>}
  </span>;
}

export function Bindings({ env, stack, compact, groupName }: { env: string; stack: DeployStack; compact?: boolean; groupName?: string }) {
  const perms = usePermissions(env);
  const canRead = !perms.error && perms.has("deploy.template:read");
  if (!stack.runGroupId) return <Binding env={env} row={stack} canRead={canRead} compact={compact} />;
  if (compact) {
    const members = stack.members ?? [];
    const summary = members.map((m) => `${m.key}: ${bindingName(m)}`).join(msg.common.listSep);
    const head = groupName || L.group;
    const title = summary ? `${head} · ${summary}` : head;
    return (
      <span className={s.bindingCompact} title={title}>
        <strong className={s.bindingName}>{head}</strong>
        <span className={s.bindingMeta}>{members.length ? L.memberCount.replace("{n}", String(members.length)) : L.missing}</span>
      </span>
    );
  }
  if (!stack.members?.length) return <Hint>{L.missing}</Hint>;
  return <Flex vertical gap={4}>
    {stack.members.map((member, i) => <div className={s.binding} key={member.key || i}>
      <strong>{member.key}</strong><Binding env={env} row={member} canRead={canRead} />
    </div>)}
  </Flex>;
}
