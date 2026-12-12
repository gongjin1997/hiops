// 文件分发（DESIGN.md 7.10，P5）：向在线主机下发文本或配置文件，经统一执行内核推进并跳至执行详情。
import { useRef, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Input, Select } from "antd";
import { Upload } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { Grid, HStack, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { dispatchOpsFile, useExecutionAccounts } from "../api";
import { isValidAbsolutePath, parseOctalMode } from "../util";
import s from "../ops.module.css";

const D = msg.ops.dispatch;

export function DispatchPage() {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const navigate = useNavigate();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();
  const fileRef = useRef<HTMLInputElement>(null);

  const [name, setName] = useState("");
  const [hosts, setHosts] = useState<string[]>([]);
  const [path, setPath] = useState("");
  const [executeUser, setExecuteUser] = useState<string | undefined>(undefined);
  const [group, setGroup] = useState("");
  const [mode, setMode] = useState("0644");
  const [content, setContent] = useState("");

  const accounts = useExecutionAccounts(env);

  const submit = useAction(
    () =>
      dispatchOpsFile(env, {
        name: name.trim() || undefined,
        hosts,
        path: path.trim(),
        content,
        executeUser: executeUser || undefined,
        group: group.trim() || undefined,
        mode: parseOctalMode(mode),
      }),
    {
      success: D.submitted,
      onSuccess: (run) => navigate(envHref(env, `ops/runs/${enc(run.id)}`)),
    },
  );

  const handleLoadFile = async (file: File | undefined) => {
    if (!file) return;
    const text = await file.text();
    setContent(text);
    if (fileRef.current) fileRef.current.value = "";
  };

  const handleSubmit = async () => {
    if (hosts.length === 0) {
      void message.error(D.needHosts);
      return;
    }
    if (!isValidAbsolutePath(path)) {
      void message.error(D.needPath);
      return;
    }
    if (isProd) {
      await confirm({
        title: D.prodConfirmTitle(path.trim()),
        content: D.prodConfirmBody,
        okText: D.submit,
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
      <CardHead title={D.title} line />
      <CardBody form scroll>
        <div className={s.formWrap}>
          <VStack gap={16}>
            <Notice type="info">{D.intro}</Notice>

            <VStack gap={4}>
              <Label>{D.name}</Label>
              <Input value={name} onChange={(e) => setName(e.target.value)} />
            </VStack>

            <VStack gap={4}>
              <Label>{D.hosts}</Label>
              <HostPicker env={env} value={hosts} onChange={setHosts} valueKey="hostName" requireAgent />
            </VStack>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label>{D.path}</Label>
                <Input value={path} onChange={(e) => setPath(e.target.value)} placeholder="/etc/app/config.ini" />
                <span className={s.muted}>{D.pathHelp}</span>
              </VStack>
              <VStack gap={4}>
                <Label>{D.mode}</Label>
                <Select
                  className={s.selectShort}
                  value={mode}
                  onChange={setMode}
                  options={["0644", "0600", "0755", "0750"].map((m) => ({ value: m, label: m }))}
                />
              </VStack>
            </Grid>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label>{D.account}</Label>
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  value={executeUser}
                  onChange={setExecuteUser}
                  options={(accounts.data ?? []).map((a) => ({ value: a.username, label: `${a.name} (${a.username})` }))}
                />
              </VStack>
              <VStack gap={4}>
                <Label>{D.group}</Label>
                <Input value={group} onChange={(e) => setGroup(e.target.value)} />
              </VStack>
            </Grid>

            <VStack gap={8}>
              <HStack justify="between">
                <Label>{D.content}</Label>
                <input ref={fileRef} type="file" className={s.hiddenInput} onChange={(e) => void handleLoadFile(e.target.files?.[0])} />
                <Button size="small" icon={<Upload size={14} />} onClick={() => fileRef.current?.click()}>
                  {D.loadFile}
                </Button>
              </HStack>
              <Input.TextArea rows={10} value={content} onChange={(e) => setContent(e.target.value)} />
            </VStack>
          </VStack>
        </div>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" loading={submit.isPending} onClick={() => void handleSubmit()}>
          {D.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
