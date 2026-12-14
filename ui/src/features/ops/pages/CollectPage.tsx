// 文件收集以当前环境、本人会话和远程账号为边界。受理后只读执行详情。
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "react-router";
import { App as AntdApp, Button, Input } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Mono } from "@/components/Display/Display";
import { HostPicker, TargetHostList, type PickerHost } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Field, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { AsideSection, FormColumns, useUnsavedGuard } from "@/components/Overlay/Forms";
import { useMe, usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { validRunId } from "@/lib/executions/links";
import { enc, itemsOf } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { collectOpsFile } from "../api";
import { validCollectionPath, validCollectionUser, validHosts } from "../collection";
import { AccountSelect, verifyAccount, type Choice } from "../JobAccount";
import T from "../i18n/zh-CN/collect.json";
import s from "../ops.module.css";

const C = msg.ops.collect;
const required = { accepts: validCollectionUser, invalid: T.invalid };
type Errors = Partial<Record<"name" | "hosts" | "path" | "executeUser" | "form", string>>;

export function CollectPage() {
  const env = useRequiredEnvId();
  const me = useMe();
  const user = me.data?.user;
  const perms = usePermissions(env);
  const { env: current, loading } = useCurrentEnvironment();
  if (loading || me.isLoading || perms.loading) return <Notice>{msg.common.loading}</Notice>;
  if (!current?.name?.trim() || !current.class?.trim() || me.error || !user?.id || user.subjectType !== "user" ||
    perms.error || !perms.has("ops.collect:execute")) return <Notice type="error">{T.session}</Notice>;
  const prod = productionConfirmMeta({ ...current, class: current.class.trim().toLowerCase() }, env);
  return <CollectForm key={JSON.stringify([user.id, env, prod.confirmEnvironment])}
    env={env} prod={prod} canRead={perms.has("ops.record:read")} />;
}

function CollectForm({ env, prod, canRead }: {
  env: string; prod: ReturnType<typeof productionConfirmMeta>; canRead: boolean;
}) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();
  const [name, setName] = useState("");
  const [hosts, setHosts] = useState<string[]>([]);
  const [path, setPath] = useState("");
  const [choice, setChoice] = useState<Choice>();
  const [errors, setErrors] = useState<Errors>({});
  const [busy, setBusy] = useState(false);
  const [unknown, setUnknown] = useState(false);
  const [accepted, setAccepted] = useState("");
  const active = useRef<AbortController | null>(null);
  const locked = useRef(false);
  useLayoutEffect(() => {
    const op = new AbortController();
    active.current = op;
    return () => op.abort();
  }, [canRead, choice, hosts, path, name]);

  useUnsavedGuard(!accepted && !unknown && !!(name || path || hosts.length || choice));
  useEffect(() => {
    if (accepted) navigate(envHref(env, `ops/runs/${enc(accepted)}`), { state: { collection: accepted } });
  }, [accepted, env, navigate]);

  const clear = (field: keyof Errors) => setErrors(old => ({ ...old, [field]: undefined, form: undefined }));
  const blocked = !canRead || unknown || !!accepted || !!errors.executeUser;
  const handleSubmit = async () => {
    const signal = active.current?.signal;
    if (locked.current || blocked || !signal || signal.aborted) return;
    const fields: Errors = {};
    // HostPicker 只要求有通道。提交前排除当前快照中的离线项，服务端再核账号、节点和能力。
    const snapshot = client.getQueryData<{ items: PickerHost[] }>([env, "assets", "hosts"]);
    const online = new Set(itemsOf(snapshot).filter(h => h.goNodeOnline && h.lifecycleStatus !== "retired" &&
      (h.goNodeId || h.channelType === "agent")).map(h => h.hostName));
    if (!validHosts(hosts) || hosts.some(h => !online.has(h))) fields.hosts = T.hostError;
    if (!validCollectionPath(path)) fields.path = T.pathError;
    if (!choice || !validCollectionUser(choice.id)) fields.executeUser = T.invalid;
    setErrors(fields);
    if (!choice || Object.keys(fields).length) return;

    locked.current = true;
    let sent = false;
    try {
      if (prod.isProd && !await confirm({
        ...prod.confirmProps, title: C.prodConfirmTitle(path), okText: C.submit,
        content: T.confirm.replace("{count}", String(hosts.length)).replace("{user}", choice.id),
      })) return;
      signal.throwIfAborted();
      setBusy(true);
      await verifyAccount(env, choice.id, signal);
      signal.throwIfAborted();
      sent = true;
      const run = await collectOpsFile(env, {
        name: name.trim() || undefined, hosts, path, executeUser: choice.id, confirmEnvironment: prod.confirmEnvironment,
      }, signal);
      if (signal.aborted) return;
      if (run?.envId !== env || run.kind !== "ops_job" || typeof run.id !== "string" || !validRunId(run.id)) {
        setUnknown(true);
        return;
      }
      void message.info(C.submitted);
      setAccepted(run.id);
    } catch (err) {
      if (signal.aborted) return;
      if (!sent) {
        if (isApiError(err) && [403, 404, 422].includes(err.status)) {
          setErrors({ executeUser: err.status === 403 ? msg.ops.accountChoice.denied : T.invalid });
        } else setErrors({ form: msg.ops.accountChoice.failed });
      } else if (!isApiError(err) || !err.status || err.status >= 500 || err.status === 408) {
        setUnknown(true);
      } else if (err.status === 409 && Array.isArray(err.details.violations) &&
        err.details.violations.some(v => v?.code === "collection_unavailable")) {
        setErrors({ form: T.unavailable });
      } else {
        const issues: Errors = {};
        for (const { field, message } of err.fieldErrors) {
          if (field === "executeUser" || field === "path" || field === "hosts" || field === "name") {
            issues[field] = [issues[field], message || err.message].filter(Boolean).join(" ");
          } else issues.form = message || err.message;
        }
        if (err.code === "production_confirm_required") issues.form = T.confirmAgain;
        if (!Object.keys(issues).length) issues.form = err.message;
        setErrors(issues);
      }
    } finally {
      locked.current = false;
      setBusy(false);
    }
  };

  const disabled = busy || unknown || !!accepted;
  return (
    <Card fill>
      <CardHead title={C.title} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <>
              <AsideSection title={C.asideRun}>
                <Descriptions columns={1} items={[
                  { label: msg.ops.commands.account, value: choice ? <Mono>{choice.id}</Mono> : msg.common.empty },
                  { label: C.path, value: path ? <Mono>{path}</Mono> : C.asideNoPath },
                  { label: C.result, value: T.result },
                ]} />
              </AsideSection>
              <AsideSection title={C.hosts}>
                <TargetHostList env={env} value={hosts} valueKey="hostName" />
              </AsideSection>
            </>
          }
        >
          <VStack gap={16}>
            <Notice>{T.intro}</Notice>
            <Field optional label={C.name} error={errors.name}>
              <Input aria-label={C.name} disabled={disabled} value={name} status={errors.name ? "error" : undefined}
                onChange={e => { setName(e.target.value); clear("name"); }} />
            </Field>
            <Field required label={C.hosts} error={errors.hosts}>
              <HostPicker env={env} value={hosts} disabled={disabled} status={errors.hosts ? "error" : undefined}
                onChange={v => { setHosts(v); clear("hosts"); }} valueKey="hostName" requireAgent />
            </Field>
            <Field required label={msg.ops.commands.account}>
              <AccountSelect env={env} value={choice} required={required} busy={disabled} invalid={errors.executeUser}
                onChange={v => { setChoice(v); clear("executeUser"); }}
                onInvalid={issue => setErrors(old => old.executeUser === issue ? old : { ...old, executeUser: issue })} />
              <span className={s.muted}>{T.account}</span>
            </Field>
            <Field required label={C.path} error={errors.path}>
              <Input aria-label={C.path} disabled={disabled} value={path} status={errors.path ? "error" : undefined}
                onChange={e => { setPath(e.target.value); clear("path"); }} placeholder="/opt/hiops/files/app/error.log" />
              <span className={s.muted}>{T.pathHelp}</span>
            </Field>
          </VStack>
        </FormColumns>
      </CardBody>
      {(unknown || errors.form) && <Notice type="error" action={unknown && <Link to={envHref(env, "ops/runs")}>{T.review}</Link>}>
        {unknown ? T.unknown : errors.form}
      </Notice>}
      <CardFoot>
        <Button disabled={busy} onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" aria-label={C.submit} aria-busy={busy} disabled={blocked || busy} loading={busy} onClick={() => void handleSubmit()}>{C.submit}</Button>
      </CardFoot>
    </Card>
  );
}
