// 命令执行（DESIGN.md 7.10，P5）：仅允许选用脚本仓库中已登记脚本，支持执行前预检与生产环境二次确认。
// 两栏（D25）：左边选什么脚本、在哪些主机上跑；右边摘要栏写将要执行什么、脚本内容、目标主机在线情况和预检结果。
import { type ComponentRef, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { Button, Input, InputNumber, Select } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { CodeViewer } from "@/components/Code/Code";
import { CopyText } from "@/components/Display/Display";
import { HostPicker, TargetHostList } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Grid, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useMe, useNavigation } from "@/lib/auth";
import { AsideSection, FormColumns } from "@/components/Overlay/Forms";
import { envHref, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { errorText, useAction } from "@/lib/query/action";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { precheckOpsScript, type OpsScript, type ScriptPrecheckResult } from "../api";
import { useRegistry } from "../scriptParams/registry";
import { declaration, identity } from "../commandParams/model";
import { ParameterFields } from "../commandParams/ParameterFields";
import { useCommand } from "../commandParams/useCommand";
import type { Scope } from "../commandParams/request";
import L from "../commandParams/messages.json";
import { scriptCodeLanguage } from "../util";
import s from "../ops.module.css";

const M = msg.ops.commands;

export function CommandsPage() {
  const env = useRequiredEnvId();
  const me = useMe();
  const user = me.data?.user;
  const nav = useNavigation(env);
  const current = useCurrentEnvironment();
  const app = current.env?.appId;
  if (me.isLoading || nav.isLoading || current.loading) return <Notice>{msg.common.loading}</Notice>;
  if (me.error || nav.error || !user?.id || !app?.trim() || nav.data?.environmentId !== env ||
    !nav.data.permissions.includes("ops.record:read") || !nav.data.permissions.includes("ops.command:execute"))
    return <Notice type="warning">{L.denied}</Notice>;
  const scope = { env, app, actor: user.id, subject: user.subjectType };
  return <Registry key={JSON.stringify([scope, current.env?.class, current.env?.name])} scope={scope} />;
}

function Registry({ scope }: { scope: Scope }) {
  const { env, app, actor } = scope;
  const [sp, setSp] = useSearchParams();
  const scriptsQuery = useRegistry(env, app, actor);
  const [name, setName] = useState("");
  const [scriptId, setScriptId] = useState(() => sp.get("scriptId") ?? "");
  const [hosts, setHosts] = useState<string[]>([]);
  const [denied, setDenied] = useState(false);
  const [hostIssue, setHostIssue] = useState(false);
  const [timeout, setTimeoutVal] = useState(300);

  // 脚本仓库的预选只在进入时使用，避免切换环境时沿用地址中的同名脚本。
  useEffect(() => {
    if (!sp.has("scriptId")) return;
    const rest = new URLSearchParams(sp);
    rest.delete("scriptId");
    setSp(rest, { replace: true });
  }, [sp, setSp]);

  const approvedScripts = (scriptsQuery.error ? [] : scriptsQuery.data ?? [])
    .filter(sc => sc.status === "approved" && !sc.digestMismatch);
  const selectedScript = approvedScripts.find(sc => sc.id === scriptId);
  const previous = useRef<{ id: string; stamp: string } | null>(null);
  const stamp = identity(selectedScript);
  useLayoutEffect(() => {
    if (previous.current?.id === scriptId && previous.current.stamp !== stamp) setScriptId("");
    previous.current = stamp ? { id: scriptId, stamp } : null;
  }, [stamp, scriptId]);
  const reload = () => { setScriptId(""); void scriptsQuery.refetch(); };
  if (denied) return <Notice type="warning">{L.denied}</Notice>;
  return <ConfirmProvider key={scriptId}>
    <CommandsForm scope={scope} scripts={approvedScripts} loading={scriptsQuery.isFetching}
      failed={!!scriptsQuery.error} reload={reload} selectedScript={selectedScript} onScript={setScriptId}
      setDenied={setDenied} hostIssue={hostIssue} setHostIssue={setHostIssue}
      name={name} setName={setName} hosts={hosts} setHosts={setHosts} timeout={timeout} setTimeoutVal={setTimeoutVal} />
  </ConfirmProvider>;
}

function CommandsForm({ scope, scripts, loading, failed, reload, selectedScript, onScript,
  name, setName, hosts, setHosts, setDenied, hostIssue, setHostIssue, timeout, setTimeoutVal }: {
  setDenied: (denied: boolean) => void;
  hostIssue: boolean; setHostIssue: (error: boolean) => void;
  scope: Scope; scripts: OpsScript[]; loading: boolean; failed: boolean; reload: () => void;
  selectedScript?: OpsScript; onScript: (id: string) => void; name: string; setName: (name: string) => void;
  hosts: string[]; setHosts: (hosts: string[]) => void; timeout: number; setTimeoutVal: (n: number) => void;
}) {
  const navigate = useNavigate();
  const { env, app } = scope;
  const rules = selectedScript ? declaration(selectedScript, env, app) : { fields: [] };
  const scriptId = selectedScript?.id ?? "";
  const job = useCommand(scope, rules.error ? undefined : selectedScript, rules, name, hosts, timeout);

  const scriptSelect = useRef<ComponentRef<typeof Select>>(null);
  const hostPicker = useRef<HTMLDivElement>(null);
  const plain = !rules.fields.length;
  const issues = plain ? job.problem.fields : undefined;
  const scriptIssue = issues?.includes("scriptDigest");
  // 换脚本会重建表单。主机选择仍保留，对应的错误也要等用户改了主机再清掉。
  useLayoutEffect(() => {
    if (!plain) { setHostIssue(false); return; }
    if (!issues || job.busy) return;
    const invalidHosts = issues.includes("hosts");
    setHostIssue(invalidHosts);
    if (!scriptIssue && !invalidHosts) return;
    // 生产确认框退场会把焦点交还给提交按钮，等它关闭后再定位。
    const closing = Array.from(document.querySelectorAll('[role="dialog"]')).find(el => el.getClientRects().length);
    let frame: number;
    function focusIssue() {
      if (closing?.getClientRects().length) {
        frame = requestAnimationFrame(focusIssue);
        return;
      }
      if (scriptIssue) scriptSelect.current?.focus();
      else {
        const buttons = hostPicker.current?.querySelectorAll("button") ?? [];
        Array.from(buttons).find(b => b.textContent === msg.assets.hostPicker.change)?.focus();
      }
    }
    focusIssue();
    return () => cancelAnimationFrame(frame);
  }, [plain, issues, job.busy, scriptIssue, setHostIssue]);

  // 预检结果写在摘要栏里；脚本或主机一变，旧结果作废
  const [checked, setChecked] = useState<ScriptPrecheckResult | null>(null);
  const precheck = useAction(() => precheckOpsScript(env, { scriptId, targetHosts: hosts }), {
    errorToast: false,
    onSuccess: (res) => setChecked(res),
  });
  const hostsKey = hosts.join(",");
  useEffect(() => {
    setChecked(null);
    precheck.reset();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scriptId, hostsKey]);
  useLayoutEffect(() => {
    if (job.problem.denied) setDenied(true);
  }, [job.problem.denied, setDenied]);
  const canPrecheck = !!scriptId && !rules.error && !job.problem.reload && hosts.length > 0;

  return (
    <Card fill>
      <CardHead title={M.title} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <>
              <AsideSection title={M.asideRun}>
                {selectedScript && !rules.error ? (
                  <Descriptions
                    columns={2}
                    items={[
                      { label: M.script, value: selectedScript.scriptName, span: "all" },
                      { label: M.scriptType, value: selectedScript.type || "shell" },
                      { label: M.account, value: job.username || M.defaultAccount },
                      { label: M.timeout, value: M.seconds(timeout) },
                      { label: M.digest, value: <CopyText value={selectedScript.sha256} /> },
                    ]}
                  />
                ) : (
                  <span className={s.muted}>{M.asideNoScript}</span>
                )}
              </AsideSection>
              {!rules.error && selectedScript?.content && (
                <AsideSection title={M.asideContent}>
                  <CodeViewer value={selectedScript.content} language={scriptCodeLanguage(selectedScript.type)} ariaLabel={M.asideContent} minHeight={160} />
                </AsideSection>
              )}
              <AsideSection title={M.hosts}>
                <TargetHostList env={env} value={hosts} valueKey="hostName" />
              </AsideSection>
              <AsideSection
                title={M.precheck}
                extra={
                  <Button size="small" disabled={job.busy || !canPrecheck} loading={precheck.isPending} onClick={() => precheck.mutate()}>
                    {checked ? M.precheckAgain : M.precheckRun}
                  </Button>
                }
              >
                {!canPrecheck ? (
                  <span className={s.muted}>{M.precheckNeed}</span>
                ) : precheck.error ? (
                  <Notice type="error">{errorText(precheck.error)}</Notice>
                ) : checked ? (
                  checked.ready ? (
                    <Notice type="success">{M.precheckReady}</Notice>
                  ) : (
                    <Notice type="warning" title={M.precheckNotReady(checked.reason || "")}>
                      {checked.actionHint}
                      {checked.missingNodes?.length ? <div>{M.missingNodes(checked.missingNodes.join(msg.common.listSep))}</div> : null}
                    </Notice>
                  )
                ) : (
                  <span className={s.muted}>{M.precheckIdle}</span>
                )}
              </AsideSection>
            </>
          }
        >
          <VStack gap={16}>
            <Notice type="info" action={<Link to={envHref(env, "ops/scripts")}>{M.goScripts}</Link>}>
              {M.intro}
            </Notice>

            <VStack gap={4}>
              <Label optional>{M.name}</Label>
              <Input aria-label={M.name} value={name} disabled={job.busy} onChange={(e) => setName(e.target.value)} />
            </VStack>

            <VStack gap={4}>
              <Label required>{M.script}</Label>
              <Select
                ref={scriptSelect}
                aria-label={M.script}
                disabled={plain && job.busy}
                status={scriptIssue ? "error" : undefined}
                aria-invalid={scriptIssue || undefined}
                aria-describedby={scriptIssue ? "command-script-error" : undefined}
                showSearch={{ optionFilterProp: "label" }}
                placeholder={M.scriptPlaceholder}
                notFoundContent={M.noScripts}
                loading={loading}
                value={scriptId || undefined}
                onChange={onScript}
                options={scripts.map((sc) => ({ value: sc.id, label: `${sc.scriptName} (${sc.type || "shell"})` }))}
              />
              {scriptIssue && <span role="alert" id="command-script-error" className={s.accountError}>{L.scriptIssue}</span>}
            </VStack>

            {(failed || rules.error || job.problem.reload) && <Notice type="error" action={
              <Button size="small" onClick={reload}>{L.retry}</Button>}>
              <span>{job.problem.message || rules.error || L.invalid}</span>
            </Notice>}
            {!job.problem.reload && (rules.fields.length ? <ParameterFields fields={rules.fields} busy={job.busy}
              problem={job.problem} values={job.values} change={job.change} /> :
              job.problem.message && <Notice type="error">{job.problem.message}</Notice>)}

            <VStack gap={4}>
              <Label required>{M.hosts}</Label>
              <div ref={hostPicker} role="group" aria-label={M.hosts}
                aria-invalid={hostIssue || undefined} aria-describedby={hostIssue ? "command-hosts-error" : undefined}>
                <HostPicker env={env} value={hosts} disabled={job.busy} status={hostIssue ? "error" : undefined}
                  onChange={next => { setHostIssue(false); setHosts(next); }} valueKey="hostName" requireAgent />
              </div>
              {hostIssue && <span role="alert" id="command-hosts-error" className={s.accountError}>{L.hostsIssue}</span>}
            </VStack>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label optional={!!rules.error || !selectedScript?.executeUser?.trim()}>{M.account}</Label>
                {job.field}
              </VStack>
              <VStack gap={4}>
                <Label required>{M.timeout}</Label>
                <InputNumber disabled={job.busy} min={5} max={7200} value={timeout} onChange={(v) => setTimeoutVal(Number(v ?? 300))} />
              </VStack>
            </Grid>
          </VStack>
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" aria-label={M.submit} loading={job.busy} disabled={job.blocked || failed || loading} onClick={() => void job.start()}>
          {M.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
