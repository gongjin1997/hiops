// 文件分发（DESIGN.md 7.10，P5）：向在线主机下发文本或配置文件，经统一执行内核推进并跳至执行详情。
// 两栏（D25）：左边填写，右边摘要栏写将要写到哪里、权限和属主、内容大小、目标主机在线情况。
import { useRef, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Input, Select } from "antd";
import { Upload } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Mono } from "@/components/Display/Display";
import { HostPicker, TargetHostList } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Grid, HStack, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useMe } from "@/lib/auth";
import { AsideSection, FormColumns } from "@/components/Overlay/Forms";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAccountJob } from "../JobAccount";
import { dispatchOpsFile } from "../api";
import { isValidAbsolutePath, parseOctalMode } from "../util";
import s from "../ops.module.css";

const D = msg.ops.dispatch;

export function DispatchPage() {
  const env = useRequiredEnvId();
  const user = useMe().data?.user.id;
  return <DispatchForm key={JSON.stringify([user, env])} env={env} />;
}

function DispatchForm({ env }: { env: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const { message } = AntdApp.useApp();
  const fileRef = useRef<HTMLInputElement>(null);

  const [name, setName] = useState("");
  const [hosts, setHosts] = useState<string[]>([]);
  const [path, setPath] = useState("");
  const [group, setGroup] = useState("");
  const [mode, setMode] = useState("0644");
  const [content, setContent] = useState("");

  const job = useAccountJob(env, {
    dirty: !!name || !!hosts.length || !!path || !!group || mode !== "0644" || !!content,
    success: D.submitted,
    send: (executeUser, confirmEnvironment) =>
      dispatchOpsFile(env, {
        name: name.trim() || undefined,
        hosts,
        path: path.trim(),
        content,
        executeUser,
        group: group.trim() || undefined,
        mode: parseOctalMode(mode),
        confirmEnvironment,
      }),
  });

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
    await job.start({
      title: prod.isProd ? D.prodConfirmTitle(path.trim()) : D.confirmTitle(path.trim()),
      content: <VStack gap={8}>
        <Descriptions columns={1} items={[
          { label: D.owner, value: job.username || D.defaultAccount },
          { label: D.group, value: group.trim() || D.defaultGroup },
        ]} />
        {D.overwriteNote}
      </VStack>,
      okText: D.submit,
      warning: true,
      ...prod.confirmProps,
    }, prod.confirmEnvironment);
  };

  return (
    <Card fill>
      <CardHead title={D.title} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <>
              <AsideSection title={D.asideRun}>
                <Descriptions
                  columns={2}
                  items={[
                    { label: D.path, value: path.trim() ? <Mono>{path.trim()}</Mono> : D.asideNoPath, span: "all" },
                    { label: D.mode, value: <Mono>{mode}</Mono> },
                    { label: D.owner, value: job.username || D.defaultAccount },
                    { label: D.group, value: group.trim() || D.defaultGroup },
                    { label: D.size, value: content ? D.sizeValue(content.split("\n").length, new Blob([content]).size) : D.emptyContent },
                  ]}
                />
                <span className={s.muted}>{D.overwriteNote}</span>
              </AsideSection>
              <AsideSection title={D.hosts}>
                <TargetHostList env={env} value={hosts} valueKey="hostName" />
              </AsideSection>
            </>
          }
        >
          <VStack gap={16}>
            <Notice type="info">{D.intro}</Notice>

            <VStack gap={4}>
              <Label optional>{D.name}</Label>
              <Input value={name} onChange={(e) => setName(e.target.value)} />
            </VStack>

            <VStack gap={4}>
              <Label required>{D.hosts}</Label>
              <HostPicker env={env} value={hosts} onChange={setHosts} valueKey="hostName" requireAgent />
            </VStack>

            <Grid cols={2}>
              <VStack gap={4}>
                <Label required>{D.path}</Label>
                <Input value={path} onChange={(e) => setPath(e.target.value)} placeholder="/etc/app/config.ini" />
                <span className={s.muted}>{D.pathHelp}</span>
              </VStack>
              <VStack gap={4}>
                <Label required>{D.mode}</Label>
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
                <Label optional>{D.account}</Label>
                {job.field}
                <span className={s.muted}>{msg.ops.accountChoice.owner}</span>
              </VStack>
              <VStack gap={4}>
                <Label optional>{D.group}</Label>
                <Input value={group} onChange={(e) => setGroup(e.target.value)} />
              </VStack>
            </Grid>

            <VStack gap={8}>
              <HStack justify="between">
                <Label optional>{D.content}</Label>
                <input ref={fileRef} type="file" className={s.hiddenInput} onChange={(e) => void handleLoadFile(e.target.files?.[0])} />
                <Button size="small" icon={<Upload size={14} />} onClick={() => fileRef.current?.click()}>
                  {D.loadFile}
                </Button>
              </HStack>
              <Input.TextArea rows={14} value={content} onChange={(e) => setContent(e.target.value)} className={s.mono} />
            </VStack>
          </VStack>
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" loading={job.busy} disabled={job.blocked} onClick={() => void handleSubmit()}>
          {D.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
