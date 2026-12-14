// 文件收集以当前环境、本人会话和远程账号为边界。受理后只读执行详情。
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "react-router";
import { App as AntdApp, Button, Input, Radio, Select, type InputRef } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Mono } from "@/components/Display/Display";
import { HostPicker, TargetHostList, type PickerHost } from "@/components/HostPicker/HostPicker";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Descriptions } from "@/components/Info/Info";
import { Field, Grid, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { AsideSection, FormColumns, useUnsavedGuard } from "@/components/Overlay/Forms";
import { authKeys, useMe, useNavigation, type Me, type Navigation } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { validRunId } from "@/lib/executions/links";
import { enc, itemsOf } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { collectOpsFile } from "../api";
import { parseTail, validCollectionPath, validCollectionUser, validHosts, validRelativeFile } from "../collection";
import {
  collectErrors, currentChoice, scopeFailure, useCollectionChoices, type CollectErrors, type DirectoryChoice,
} from "../collectionScope";
import { AccountSelect, verifyAccount, type Choice } from "../JobAccount";
import T from "../i18n/zh-CN/collect.json";
import s from "../ops.module.css";

const C = msg.ops.collect;
const required = { accepts: validCollectionUser, invalid: T.invalid };
const directoryLabel = (d?: DirectoryChoice) => d
  ? T.registered.replace("{revision}", String(d.revision)).replace("{name}", () => d.name) : T.workspace;

export function CollectPage() {
  const env = useRequiredEnvId();
  const me = useMe();
  const user = me.data?.user;
  const nav = useNavigation(env);
  const { env: current, loading } = useCurrentEnvironment();
  if (loading || me.isLoading || nav.isLoading) return <Notice>{msg.common.loading}</Notice>;
  if (!current?.name?.trim() || !current.class?.trim() || me.error || !user?.id || user.subjectType !== "user" ||
    nav.error || (nav.data?.environmentId !== undefined && nav.data.environmentId !== env) ||
    !nav.data?.permissions?.includes("ops.collect:execute")) return <Notice type="error">{T.session}</Notice>;
  const prod = productionConfirmMeta({ ...current, class: current.class.trim().toLowerCase() }, env);
  return <ConfirmProvider key={JSON.stringify([user.id, env, prod.confirmEnvironment])}>
    <CollectForm env={env} actor={user.id} prod={prod} canRead={nav.data.permissions?.includes("ops.record:read")} />
  </ConfirmProvider>;
}

function CollectForm({ env, actor, prod, canRead }: {
  env: string; actor: string; prod: ReturnType<typeof productionConfirmMeta>; canRead: boolean;
}) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();
  const [name, setName] = useState("");
  const [hosts, setHosts] = useState<string[]>([]);
  const [path, setPath] = useState("");
  const [choice, setChoice] = useState<Choice>();
  const directories = useCollectionChoices(env, actor, canRead);
  const [directory, setDirectory] = useState<DirectoryChoice>();
  const [tail, setTail] = useState(false);
  const [bytes, setBytes] = useState("");
  const [errors, setErrors] = useState<CollectErrors>({});
  const pathInput = useRef<InputRef>(null);
  const tailInput = useRef<InputRef>(null);
  const directoryInput = useRef<React.ComponentRef<typeof Select>>(null);
  const focusIssue = useRef<keyof CollectErrors | null>(null);
  const [busy, setBusy] = useState(false);
  const [unknown, setUnknown] = useState(false);
  const [accepted, setAccepted] = useState("");
  const active = useRef<AbortController | null>(null);
  const locked = useRef(false);
  useLayoutEffect(() => {
    const op = new AbortController();
    active.current = op;
    return () => op.abort();
  }, [canRead, choice, hosts, path, name, directory, tail, bytes]);

  useUnsavedGuard(!accepted && !unknown && !!(name || path || hosts.length || choice || directory || tail));
  useEffect(() => {
    if (accepted) navigate(envHref(env, `ops/runs/${enc(accepted)}`), { state: { collection: accepted } });
  }, [accepted, env, navigate]);

  const available = canRead && directories.isSuccess;
  const choices = available ? directories.data : [];
  const stale = directory && available && !currentChoice(choices, directory);
  const directoryError = errors.directory || (stale ? T.revoked : undefined);
  const scoped = !!directory || tail;
  const tailBytes = tail ? parseTail(bytes) : undefined;
  const rangeLabel = !tail ? T.full : tailBytes ? T.tailSummary.replace("{bytes}", String(tailBytes)) : T.tail;
  const pathLabel = directory ? T.relative : C.path;
  const clear = (field: keyof CollectErrors) => setErrors(old => ({ ...old, [field]: undefined, form: undefined }));
  const disabled = busy || unknown || !!accepted;
  const denied = isApiError(directories.error) && [401, 403].includes(directories.error.status);
  const blocked = !canRead || denied || disabled || !!errors.executeUser || !!directoryError ||
    (scoped && (!available || directories.isFetching));
  // Move focus once per rejected submission, never while the user corrects another field.
  const report = (issues: CollectErrors) => {
    focusIssue.current = issues.directory ? "directory" : issues.path ? "path" : issues.tailBytes ? "tailBytes" : null;
    setErrors(issues);
  };
  useEffect(() => {
    if (busy) return;
    if (focusIssue.current === "directory") directoryInput.current?.focus();
    if (focusIssue.current === "path") pathInput.current?.focus();
    if (focusIssue.current === "tailBytes") tailInput.current?.focus();
    focusIssue.current = null;
  }, [errors, busy]);

  // A navigation or sign-out can update the cache before the form unmounts.
  const stillAuthorized = () => {
    const me = client.getQueryState<Me>(authKeys.me);
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    return !me?.error && me?.data?.user?.id === actor && me.data.user.subjectType === "user" &&
      !nav?.error && (nav?.data?.environmentId === undefined || nav.data.environmentId === env) &&
      nav?.data?.permissions?.includes("ops.collect:execute") && nav.data.permissions?.includes("ops.record:read");
  };
  const handleSubmit = async () => {
    const signal = active.current?.signal;
    if (locked.current || blocked || !signal || signal.aborted) return;
    const fields: CollectErrors = {};
    // HostPicker 只要求有通道。提交前排除当前快照中的离线项，服务端再核账号、节点和能力。
    const snapshot = client.getQueryData<{ items: PickerHost[] }>([env, "assets", "hosts"]);
    const online = new Set(itemsOf(snapshot).filter(h => h.goNodeOnline && h.lifecycleStatus !== "retired" &&
      (h.goNodeId || h.channelType === "agent")).map(h => h.hostName));
    if (!validHosts(hosts) || hosts.some(h => !online.has(h))) fields.hosts = T.hostError;
    if (directory ? !validRelativeFile(path) : !validCollectionPath(path)) fields.path = directory ? T.relativeError : T.pathError;
    if (tail && tailBytes === undefined) fields.tailBytes = T.tailError;
    if (!choice || !validCollectionUser(choice.id)) fields.executeUser = T.invalid;
    report(fields);
    if (!choice || Object.keys(fields).length || !stillAuthorized()) return;

    locked.current = true;
    let sent = false;
    try {
      if (prod.isProd && !await confirm({
        ...prod.confirmProps, title: C.prodConfirmTitle(path), okText: C.submit,
        content: <VStack gap={8}>
          <span>{T.confirm.replace("{count}", String(hosts.length)).replace("{user}", choice.id)}</span>
          <span>{directoryLabel(directory)} · {rangeLabel}</span>
        </VStack>,
      })) return;
      signal.throwIfAborted();
      setBusy(true);
      await verifyAccount(env, choice.id, signal);
      signal.throwIfAborted();
      // Recheck support even for workspace tails. Old servers may ignore unknown fields.
      if (scoped) {
        const latest = await directories.refetch();
        signal.throwIfAborted();
        if (!latest.isSuccess) {
          focusIssue.current = "directory";
          setErrors({});
          return;
        }
        if (directory && !currentChoice(latest.data, directory)) return report({ directory: T.revoked });
      }
      if (!stillAuthorized()) return;
      const request = {
        name: name.trim() || undefined, hosts, path, executeUser: choice.id, confirmEnvironment: prod.confirmEnvironment,
        ...(directory && { directoryId: directory.id, directoryRevision: directory.revision }),
        ...(tail && { tailBytes }),
      };
      sent = true;
      const run = await collectOpsFile(env, request, signal);
      if (signal.aborted || !stillAuthorized()) return;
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
      } else {
        report(collectErrors(err, !!directory, tail));
      }
    } finally {
      locked.current = false;
      setBusy(false);
    }
  };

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
                  { label: T.directory, value: directoryLabel(directory) },
                  { label: pathLabel, value: path ? <Mono>{path}</Mono> : C.asideNoPath },
                  { label: T.range, value: rangeLabel },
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
            <Field required label={T.directory} error={directoryError}>
              <Select ref={directoryInput} aria-label={T.directory} aria-invalid={!!directoryError} disabled={!canRead || disabled || directories.isFetching}
                loading={directories.isFetching} status={directoryError ? "error" : undefined}
                value={stale || errors.directory ? "invalid" : directory?.id ?? "workspace"}
                labelRender={() => directoryLabel(directory)}
                options={[{ value: "workspace", label: T.workspace },
                  ...choices.map(d => ({ value: d.id, label: directoryLabel(d) }))]}
                onSelect={id => {
                  const next = choices.find(d => d.id === id);
                  if (!next && id !== "workspace") return;
                  if (directory?.id !== next?.id) setPath("");
                  setDirectory(next);
                  setErrors(old => ({ ...old, directory: undefined, path: undefined, form: undefined }));
                }} />
              {canRead && <span className={s.muted} role="status">
                {directories.isError ? scopeFailure(directories.error) : available && !choices.length ? T.empty : null}
                <LinkButton disabled={disabled || directories.isFetching}
                  onClick={() => { clear("form"); void directories.refetch(); }}>{T.refresh}</LinkButton>
              </span>}
            </Field>
            <Field required label={pathLabel} error={errors.path}>
              <Input ref={pathInput} aria-label={pathLabel} aria-invalid={!!errors.path} disabled={disabled} value={path} status={errors.path ? "error" : undefined}
                onChange={e => { setPath(e.target.value); clear("path"); }}
                placeholder={directory ? "app/error.log" : "/opt/hiops/files/app/error.log"} />
              <span className={s.muted}>{directory ? T.relativeHelp : T.pathHelp}</span>
            </Field>
            <Grid>
              <Field required label={T.range}>
                <Radio.Group aria-label={T.range} value={tail} disabled={!canRead || disabled}
                  onChange={e => { setTail(e.target.value); clear("tailBytes"); }}>
                  <Radio value={false}>{T.full}</Radio>
                  <Radio value={true} disabled={!available || directories.isFetching}>{T.tail}</Radio>
                </Radio.Group>
                {directory && !tail && <span className={s.muted}>{T.fullHelp}</span>}
              </Field>
              {tail && <Field required label={T.tailLabel} error={errors.tailBytes}>
                <Input ref={tailInput} aria-label={T.tailLabel} aria-invalid={!!errors.tailBytes} inputMode="numeric" disabled={disabled} value={bytes}
                  status={errors.tailBytes ? "error" : undefined} placeholder="1 – 1073741824"
                  onChange={e => { setBytes(e.target.value); clear("tailBytes"); }} />
              </Field>}
            </Grid>
            {tail && <span className={s.muted}>{T.tailHelp}</span>}
          </VStack>
        </FormColumns>
      </CardBody>
      {(unknown || errors.form) && <Notice type="error" action={unknown && <Link to={envHref(env, "ops/runs")}>{T.review}</Link>}>
        {unknown ? T.unknown : errors.form}
      </Notice>}
      <CardFoot>
        <Button disabled={busy} onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" aria-label={C.submit} aria-busy={busy} disabled={blocked} loading={busy} onClick={() => void handleSubmit()}>{C.submit}</Button>
      </CardFoot>
    </Card>
  );
}
