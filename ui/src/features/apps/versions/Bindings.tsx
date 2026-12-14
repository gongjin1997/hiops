import { Link } from "react-router";
import { CopyText } from "@/components/Display/Display";
import { Sub, VStack } from "@/components/Layout/Layout";
import { usePermissions } from "@/lib/auth";
import type { DeployStack, TemplateBinding } from "../api";
import { hasRevision, versionHref } from "./requests";
import L from "./messages.json";
import s from "./versions.module.css";

export function bindingName(row: TemplateBinding) {
  return [row.templateName || L.unknown, row.templateVersion].filter(Boolean).join(" · ");
}

function Binding({ env, row, canRead }: { env: string; row: TemplateBinding; canRead: boolean }) {
  const { templateId, templateVersion, templateRevision } = row;
  const link = canRead && hasRevision(templateId) && hasRevision(templateVersion) && hasRevision(templateRevision)
    ? versionHref(env, templateId, templateVersion, templateRevision) : undefined;
  return <span className={s.binding}>
    {link ? <Link to={link}>{bindingName(row)}</Link> : (row.templateName || templateVersion) && bindingName(row)}
    {templateId && templateVersion && templateRevision ?
      <><Sub>{L.revision}</Sub><CopyText value={templateRevision} head={8} /></> : <Sub>{L.missing}</Sub>}
  </span>;
}

export function Bindings({ env, stack }: { env: string; stack: DeployStack }) {
  const perms = usePermissions(env);
  const canRead = !perms.error && perms.has("deploy.template:read");
  if (!stack.runGroupId) return <Binding env={env} row={stack} canRead={canRead} />;
  if (!stack.members?.length) return <Sub>{L.missing}</Sub>;
  return <VStack gap={4}>
    {stack.members.map((member, i) => <div className={s.binding} key={member.key || i}>
      <strong>{member.key}</strong><Binding env={env} row={member} canRead={canRead} />
    </div>)}
  </VStack>;
}
