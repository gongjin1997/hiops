// 命令执行（DESIGN.md 7.10，P5）：仅允许选用脚本仓库中已登记脚本，支持执行前预检与生产环境二次确认。
// 两栏（D25）：左边选什么脚本、在哪些主机上跑；右边摘要栏写将要执行什么、脚本内容、目标主机在线情况和预检结果。
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { App as AntdApp, Button, Input, InputNumber, Select } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { CodeViewer } from "@/components/Code/Code";
import { CopyText } from "@/components/Display/Display";
import { HostPicker, TargetHostList } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Grid, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useMe } from "@/lib/auth";
import { AsideSection, FormColumns } from "@/components/Overlay/Forms";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { errorText, useAction } from "@/lib/query/action";
import { useAccountJob } from "../JobAccount";
import { executeOpsCommand, precheckOpsScript, useOpsScripts, type ScriptPrecheckResult } from "../api";
import { scriptCodeLanguage } from "../util";
import s from "../ops.module.css";

const M = msg.ops.commands;

export function CommandsPage() {
  const env = useRequiredEnvId();
  const user = useMe().data?.user.id;
  return <CommandsForm key={JSON.stringify([user, env])} env={env} />;
}

function CommandsForm({ env }: { env: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const [sp, setSp] = useSearchParams();
  const { message } = AntdApp.useApp();

  const scriptsQuery = useOpsScripts(env);

  const approvedScripts = useMemo(
    () => (scriptsQuery.data ?? []).filter((sc) => sc.status === "approved" && !sc.digestMismatch),
    [scriptsQuery.data],
  );

  const [name, setName] = useState("");
  const [scriptId, setScriptId] = useState(() => sp.get("scriptId") ?? "");
  const [hosts, setHosts] = useState<string[]>([]);
  const [timeout, setTimeoutVal] = useState(300);

  // 脚本仓库的预选只在进入时使用，避免切换环境时沿用地址中的同名脚本。
  useEffect(() => {
    if (!sp.has("scriptId")) return;
    const rest = new URLSearchParams(sp);
    rest.delete("scriptId");
    setSp(rest, { replace: true });
  }, [sp, setSp]);

  const selectedScript = approvedScripts.find((sc) => sc.id === scriptId);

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
  const canPrecheck = !!scriptId && hosts.length > 0;

  const job = useAccountJob(env, {
    bound: selectedScript?.executeUser,
    dirty: !!name || !!scriptId || !!hosts.length || timeout !== 300,
    success: M.submitted,
    send: (executeUser, confirmEnvironment) => {
      if (!selectedScript) return Promise.reject(new Error(M.needScript));
      return executeOpsCommand(env, {
        name: name.trim() || undefined,
        hosts,
        scriptName: selectedScript.scriptName,
        scriptDigest: selectedScript.sha256,
        scriptType: selectedScript.type || "shell",
        executeUser,
        timeout,
        confirmEnvironment,
      });
    },
  });

  const handleSubmit = async () => {
    if (!selectedScript) {
      void message.error(M.needScript);
      return;
    }
    if (hosts.length === 0) {
      void message.error(M.needHosts);
      return;
    }
    await job.start(prod.isProd ? {
      title: M.prodConfirmTitle(selectedScript.scriptName),
      content: M.prodConfirmBody,
      okText: M.submit,
      ...prod.confirmProps,
    } : undefined, prod.confirmEnvironment);
  };

  return (
    <Card fill>
      <CardHead title={M.title} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <>
              <AsideSection title={M.asideRun}>
                {selectedScript ? (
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
              {selectedScript?.content && (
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
                  <Button size="small" disabled={!canPrecheck} loading={precheck.isPending} onClick={() => precheck.mutate()}>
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
              <Input value={name} onChange={(e) => setName(e.target.value)} />
            </VStack>

            <VStack gap={4}>
              <Label required>{M.script}</Label>
              <Select
                showSearch
                optionFilterProp="label"
                placeholder={M.scriptPlaceholder}
                notFoundContent={M.noScripts}
                loading={scriptsQuery.isLoading}
                value={scriptId || undefined}
                onChange={setScriptId}
                options={approvedScripts.map((sc) => ({ value: sc.id, label: `${sc.scriptName} (${sc.type || "shell"})` }))}
              />
            </VStack>

            <VStack gap={4}>
              <Label required>{M.hosts}</Label>
              <HostPicker env={env} value={hosts} onChange={setHosts} valueKey="hostName" requireAgent />
            </VStack>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label optional={!selectedScript?.executeUser?.trim()}>{M.account}</Label>
                {job.field}
              </VStack>
              <VStack gap={4}>
                <Label required>{M.timeout}</Label>
                <InputNumber min={5} max={7200} value={timeout} onChange={(v) => setTimeoutVal(Number(v ?? 300))} />
              </VStack>
            </Grid>
          </VStack>
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" loading={job.busy} disabled={job.blocked} onClick={() => void handleSubmit()}>
          {M.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
