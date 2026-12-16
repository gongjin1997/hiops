import { useQueryClient } from "@tanstack/react-query";
import { Button } from "antd";
import { msg } from "@/i18n";
import { Notice } from "@/components/Notice/Notice";
import { VStack } from "@/components/Layout/Layout";
import { useMe, useNavigation } from "@/lib/auth";
import { useEnvironments } from "@/lib/env";
import { context, current, type Session } from "../flowProjects/lookup";
import { useWorkflows, type FlowTemplateRow, type ScheduleRecord } from "../api";
import { DeployFields, EffectiveBindings } from "./Fields";
import { schedulable, type Bindings } from "./model";
import L from "./messages.json";
import s from "../release.module.css";

export function useBindingScope(env: string) {
  const nav = useNavigation(env);
  const actor = useMe();
  const envs = useEnvironments();
  if (!nav.error && !actor.error && !envs.error) return context(env, nav.data, actor.data, envs.data);
}

export function ScheduleBindings({ session, template, value, update, busy }: {
  session: Session; template: FlowTemplateRow; value: Bindings; update: (b: Bindings) => void; busy: boolean;
}) {
  if (!schedulable(template)) return <Notice type="warning">{L.unsupported}</Notice>;
  const rows = template.spec.steps.filter(st => st.kind === "deploy");
  if (!rows.length) return null;
  if (!session.deploy) return <Notice type="warning">{L.denied}</Notice>;
  return <VStack gap={8}>
    <strong>{L.bound}</strong>
    <Notice>{L.overrideTip}</Notice>
    {rows.map(st => <div key={st.key} className={s.box} role="group" aria-label={st.key}>
      <strong>{st.key}</strong>
      <DeployFields session={session} value={st.release!} busy={busy} change={() => undefined} override={{
        binding: Object.hasOwn(value, st.key) ? value[st.key] : {},
        set(patch) {
          const next = { ...value };
          if (Object.keys(patch).length) next[st.key] = patch;
          else delete next[st.key];
          update(next);
        },
      }} />
    </div>)}
  </VStack>;
}

export function SchedulePreview({ row, detail, session }: {
  row: ScheduleRecord; detail?: ScheduleRecord; session: Session;
}) {
  const client = useQueryClient();
  const workflows = useWorkflows(session.env, session.key);
  if (!current(client, session) || workflows.isFetching) return <Notice>{msg.common.loading}</Notice>;
  const matches = workflows.data?.templates.filter(t => t.id === row.templateId && t.revision === row.revision);
  if (workflows.error || matches?.length !== 1) return <Notice type="warning" action={
    <Button size="small" onClick={() => void workflows.refetch()}>{msg.common.retry}</Button>}>{L.unreadable}</Notice>;
  return <EffectiveBindings row={row} detail={detail} template={matches[0]} />;
}
