// 命令执行（DESIGN.md 7.10，P5）：仅允许选用脚本仓库中已登记脚本，支持执行前预检与生产环境二次确认。
import { useMemo, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { App as AntdApp, Button, Input, InputNumber, Select } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { Grid, HStack, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { executeOpsCommand, precheckOpsScript, useExecutionAccounts, useOpsScripts } from "../api";
import s from "../ops.module.css";

const M = msg.ops.commands;

export function CommandsPage() {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const navigate = useNavigate();
  const [sp] = useSearchParams();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();

  const scriptsQuery = useOpsScripts(env);
  const accountsQuery = useExecutionAccounts(env);

  const approvedScripts = useMemo(
    () => (scriptsQuery.data ?? []).filter((sc) => sc.status === "approved" && !sc.digestMismatch),
    [scriptsQuery.data],
  );

  const [name, setName] = useState("");
  const [scriptId, setScriptId] = useState(() => sp.get("scriptId") ?? "");
  const [hosts, setHosts] = useState<string[]>([]);
  const [executeUser, setExecuteUser] = useState<string | undefined>(undefined);
  const [timeout, setTimeoutVal] = useState(300);

  const selectedScript = approvedScripts.find((sc) => sc.id === scriptId);

  const precheck = useAction(() => precheckOpsScript(env, { scriptId, targetHosts: hosts }), {
    onSuccess: (res) => {
      if (res.ready) void message.success(M.precheckReady);
      else void message.warning(M.precheckNotReady(res.reason || res.actionHint || ""));
    },
  });

  const submit = useAction(
    () => {
      if (!selectedScript) return Promise.reject(new Error(M.needScript));
      return executeOpsCommand(env, {
        name: name.trim() || undefined,
        hosts,
        scriptName: selectedScript.scriptName,
        scriptDigest: selectedScript.sha256,
        scriptType: selectedScript.type || "shell",
        executeUser: executeUser || selectedScript.executeUser || undefined,
        timeout,
      });
    },
    {
      success: M.submitted,
      onSuccess: (run) => navigate(envHref(env, `ops/runs/${enc(run.id)}`)),
    },
  );

  const handleSubmit = async () => {
    if (!selectedScript) {
      void message.error(M.needScript);
      return;
    }
    if (hosts.length === 0) {
      void message.error(M.needHosts);
      return;
    }
    if (isProd) {
      await confirm({
        title: M.prodConfirmTitle(selectedScript.scriptName),
        content: M.prodConfirmBody,
        okText: M.submit,
        danger: true,
        typeToConfirm: envObj?.name || env,
        productionLabel: envObj?.name || env,
        onOk: () => submit.mutateAsync(),
      });
      return;
    }
    await submit.mutateAsync();
  };

  return (
    <Card fill>
      <CardHead title={M.title} line />
      <CardBody form scroll>
        <div className={s.formWrap}>
          <VStack gap={16}>
            <Notice type="info" action={<Link to={envHref(env, "ops/scripts")}>{M.goScripts}</Link>}>
              {M.intro}
            </Notice>

            <VStack gap={4}>
              <Label>{M.name}</Label>
              <Input value={name} onChange={(e) => setName(e.target.value)} />
            </VStack>

            <VStack gap={4}>
              <Label>{M.script}</Label>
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
              <Label>{M.hosts}</Label>
              <HostPicker env={env} value={hosts} onChange={setHosts} valueKey="hostName" requireAgent />
            </VStack>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label>{M.account}</Label>
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  value={executeUser}
                  onChange={setExecuteUser}
                  options={(accountsQuery.data ?? []).map((a) => ({ value: a.username, label: `${a.name} (${a.username})` }))}
                />
              </VStack>
              <VStack gap={4}>
                <Label>{M.timeout}</Label>
                <InputNumber min={5} max={7200} value={timeout} onChange={(v) => setTimeoutVal(Number(v ?? 300))} />
              </VStack>
            </Grid>
          </VStack>
        </div>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <HStack>
          <Button disabled={!scriptId || hosts.length === 0} loading={precheck.isPending} onClick={() => void precheck.mutateAsync()}>
            {M.precheck}
          </Button>
          <Button type="primary" loading={submit.isPending} onClick={() => void handleSubmit()}>
            {M.submit}
          </Button>
        </HStack>
      </CardFoot>
    </Card>
  );
}
