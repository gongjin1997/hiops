// 文件收集（DESIGN.md 7.10，P5）：从所选在线主机反向拉取指定路径文件，生产环境二次确认。
// 两栏（D25）：左边填写，右边摘要栏写收集哪个路径、结果去哪里、目标主机在线情况。
import { useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Input } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { Mono } from "@/components/Display/Display";
import { HostPicker, TargetHostList } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { AsideSection, FormColumns } from "@/components/Overlay/Forms";
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { collectOpsFile } from "../api";
import { isValidAbsolutePath } from "../util";
import s from "../ops.module.css";

const C = msg.ops.collect;

export function CollectPage() {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const navigate = useNavigate();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();

  const [name, setName] = useState("");
  const [hosts, setHosts] = useState<string[]>([]);
  const [path, setPath] = useState("");

  const submit = useAction(() => collectOpsFile(env, { name: name.trim() || undefined, hosts, path: path.trim() }), {
    success: C.submitted,
    onSuccess: (run) => navigate(envHref(env, `ops/runs/${enc(run.id)}`)),
  });

  const handleSubmit = async () => {
    if (hosts.length === 0) {
      void message.error(C.needHosts);
      return;
    }
    if (!isValidAbsolutePath(path)) {
      void message.error(C.needPath);
      return;
    }
    if (isProd) {
      await confirm({
        title: C.prodConfirmTitle(path.trim()),
        content: C.prodConfirmBody,
        okText: C.submit,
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
      <CardHead title={C.title} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            <>
              <AsideSection title={C.asideRun}>
                <Descriptions
                  columns={1}
                  items={[
                    { label: C.path, value: path.trim() ? <Mono>{path.trim()}</Mono> : C.asideNoPath },
                    { label: C.result, value: C.resultValue },
                  ]}
                />
              </AsideSection>
              <AsideSection title={C.hosts}>
                <TargetHostList env={env} value={hosts} valueKey="hostName" />
              </AsideSection>
            </>
          }
        >
          <VStack gap={16}>
            <Notice type="info">{C.intro}</Notice>
            <VStack gap={4}>
              <Label optional>{C.name}</Label>
              <Input value={name} onChange={(e) => setName(e.target.value)} />
            </VStack>
            <VStack gap={4}>
              <Label required>{C.hosts}</Label>
              <HostPicker env={env} value={hosts} onChange={setHosts} valueKey="hostName" requireAgent />
            </VStack>
            <VStack gap={4}>
              <Label required>{C.path}</Label>
              <Input value={path} onChange={(e) => setPath(e.target.value)} placeholder="/var/log/app/error.log" />
              <span className={s.muted}>{C.pathHelp}</span>
            </VStack>
          </VStack>
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "ops/runs"))}>{msg.common.cancel}</Button>
        <Button type="primary" loading={submit.isPending} onClick={() => void handleSubmit()}>
          {C.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
