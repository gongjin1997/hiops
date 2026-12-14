import { useState, type ReactNode } from "react";
import { Button, Form } from "antd";
import { useQueryClient } from "@tanstack/react-query";
import type { ImportScriptRegistration } from "@/api/schema";
import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Mono, PathText } from "@/components/Display/Display";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormModal } from "@/components/Overlay/Forms";
import { ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { msg } from "@/i18n";
import { usePermissions } from "@/lib/auth";
import { useAction } from "@/lib/query/action";
import { deliveryKeys, registerVersionScripts, useVersionScripts, type ScriptEntry, type VersionScriptStatus } from "../api";
import s from "../delivery.module.css";
import R from "../registrationMessages.json";
import { RegistrationAccount, registrationError, useRegistrationCheck } from "./RegistrationAccount";

const D = msg.delivery.scripts;
type Scope = { env: string; versionId: string; projectId?: string };

function RegisterDialog({ env, versionId, projectId, onClose }: Scope & { onClose: () => void }) {
  const client = useQueryClient();
  const [form] = Form.useForm<{ executeUser?: ImportScriptRegistration }>();
  const check = useRegistrationCheck(env, "executeUser");
  const scripts = deliveryKeys.versionScripts(env, versionId);
  const project = projectId ? [deliveryKeys.project(env, projectId)] : [];
  const action = useAction(async (value?: ImportScriptRegistration) => {
    const choice = await check(value);
    try {
      return await registerVersionScripts(env, versionId, choice ? { executeUser: choice.executeUser } : {});
    } catch (error) {
      // 另一位操作人可能刚完成登记。拒绝后也要重读本环境，以真实回读为准。
      for (const queryKey of [scripts, ...project]) void client.invalidateQueries({ queryKey });
      throw error;
    }
  }, { invalidate: [scripts, ...project], form, errorToast: false, success: D.registeredAll, onSuccess: onClose });

  return (
    <FormModal open title={R.register} submitText={R.register} submitting={action.isPending}
      onClose={onClose} onSubmit={() => form.submit()} error={registrationError(action.error, "executeUser")}>
      <Form form={form} layout="vertical" disabled={action.isPending} onValuesChange={() => action.reset()}
        onFinish={v => { if (!action.isPending) action.mutate(v.executeUser); }}>
        <RegistrationAccount env={env} field="executeUser" />
      </Form>
    </FormModal>
  );
}

function RegisterButton(props: Scope) {
  const [open, setOpen] = useState(false);
  return <>
    <Button type="primary" size={props.projectId ? "small" : "middle"} onClick={() => setOpen(true)}>{D.registerAll}</Button>
    {open && <RegisterDialog {...props} onClose={() => setOpen(false)} />}
  </>;
}

type Row = ScriptEntry & { registration?: VersionScriptStatus };

function identity(row?: VersionScriptStatus) {
  if (!row || row.status !== "approved") return msg.common.empty;
  if (row.executeUserSource === "registered" && row.executeUser) {
    return <div className={s.cellStack}><Mono>{row.executeUser}</Mono><Sub>{R.registered}</Sub></div>;
  }
  if (row.executeUserSource === "agent_process" && row.executeUser === "") {
    return <div className={s.cellStack}>{R.agent}<Sub>{R.unknownRights}</Sub></div>;
  }
  return R.unknown;
}

function status(row?: VersionScriptStatus) {
  if (!row) return R.statusUnknown;
  const st = row.status;
  return (
    <VStack gap={2}>
      <HStack gap={4}>
        <StatusDot tone={st === "approved" ? "success" : st === "rejected" ? "error" : "warning"}>
          {st === "unregistered" ? R.unregistered : D.status[st] ?? R.statusUnknown}
        </StatusDot>
        {row.reusedExisting && <Tag>{D.reused}</Tag>}
        {row.changedFromPrev && <Tag>{D.changed}</Tag>}
      </HStack>
      {st === "approved" && row.opsScriptName && <Sub><CopyText value={row.opsScriptName} head={8} /></Sub>}
    </VStack>
  );
}

const columns: Column<Row>[] = [
  { key: "name", title: D.cols.name, width: 162, ellipsis: false, render: (_, row) => (
    <div className={s.cellStack}>
      <span className={s.planNote}>{row.name}</span>
      {row.path && <Sub><PathText value={row.path} /></Sub>}
    </div>
  ) },
  { key: "svc", title: D.cols.service, width: 108, ellipsis: false, render: (_, row) => (
    <VStack gap={2} className={s.planNote}>{row.service}<Sub>{row.type}</Sub></VStack>
  ) },
  { key: "sha", title: D.cols.digest, width: 130, keepWidth: true, render: (_, row) => <CopyText value={row.sha256} head={5} tail={3} /> },
  { key: "st", title: msg.common.withNote(D.cols.status, R.repository), priority: 1, width: 194, ellipsis: false, render: (_, row) => status(row.registration) },
  { key: "account", title: R.account, priority: 1, width: 182, ellipsis: false,
    render: (_, row) => <div className={s.planNote}>{identity(row.registration)}</div> },
];

export function VersionScripts({ env, versionId, projectId, manifest, canRegister = true, artifacts }: Scope & {
  manifest?: ScriptEntry[]; canRegister?: boolean; artifacts?: ReactNode;
}) {
  const perms = usePermissions(env);
  const canRead = !perms.error && perms.has("ops.record:read");
  const scripts = useVersionScripts(env, versionId, canRead);
  if (!canRead && !manifest) return <Notice type="info">{R.noRead}</Notice>;
  if (canRead && scripts.error) return <ErrorState error={scripts.error} onRetry={() => void scripts.refetch()} />;

  const view = canRead && !scripts.isPlaceholderData && (scripts.isFetchedAfterMount || !scripts.isFetching) ? scripts.data : undefined;
  const byName = new Map(view?.items.map(r => [r.scriptName, r]));
  const rows = manifest ? manifest.map(script => {
    const item = byName.get(script.name);
    return { ...script, registration: item && item.service === script.service && item.sha256 === script.sha256 ? item : undefined };
  }) : view?.items.map(registration => ({ ...registration, name: registration.scriptName, path: "", registration }));
  const writable = canRegister && canRead && perms.has("ops.script:write");
  const pending = view?.allApproved === false && !!view.items.length && (!manifest ||
    (view.items.length === rows?.length && rows.every(row => row.registration)));
  return (
    <VStack gap={16}>
      <Notice type="info">
        {canRead ? R.intro : R.noRead}
        {pending && artifacts && R.artifactHelp}
      </Notice>
      {view && (artifacts || (writable && pending)) && (
        <HStack justify="end">
          {artifacts}
          {writable && pending && (
            <RegisterButton key={JSON.stringify([env, versionId, projectId])} env={env} versionId={versionId} projectId={projectId} />
          )}
        </HStack>
      )}
      <DataTable<Row>
        columns={columns} data={canRead && !view ? undefined : rows}
        rowKey={r => `${r.service}:${r.name}`} query={canRead ? scripts : LOADED} empty={{ title: msg.common.empty }}
      />
    </VStack>
  );
}
