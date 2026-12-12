// 新建部署堆栈（DESIGN.md 7.5，P5）：自动生成堆栈名、选部署模板、按模板声明渲染结构化参数输入（含 HostPicker / Switch），生产环境二次确认。
import { useEffect, useMemo, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { App as AntdApp, Button, Input, Select, Switch } from "antd";
import { RefreshCw } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { HostPicker } from "@/components/HostPicker/HostPicker";
import { Grid, HStack, Label, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { appsKeys, createStack, useTemplate, useTemplates } from "../api";
import { generateStackName } from "../util";
import s from "../apps.module.css";

const C = msg.apps.stacks.createPage;

export function StackCreatePage() {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const navigate = useNavigate();
  const [sp] = useSearchParams();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();

  const [name, setName] = useState(() => generateStackName());
  const [templateId, setTemplateId] = useState(() => sp.get("templateId") ?? "");
  const [serviceName, setServiceName] = useState("");
  const [paramValues, setParamValues] = useState<Record<string, string>>({});

  const templates = useTemplates(env);
  const templateDetail = useTemplate(env, templateId || undefined);

  useEffect(() => {
    const defs = templateDetail.data?.parameters ?? [];
    setParamValues((prev) => {
      const next: Record<string, string> = {};
      for (const p of defs) {
        next[p.key] = prev[p.key] ?? p.defaultValue ?? (p.type === "bool" ? "false" : "");
      }
      return next;
    });
  }, [templateDetail.data]);

  const missingRequired = useMemo(() => {
    return (templateDetail.data?.parameters ?? []).filter((p) => p.required && !(paramValues[p.key] ?? "").trim());
  }, [templateDetail.data, paramValues]);

  const submitMutation = useAction(
    () =>
      createStack(env, {
        name: name.trim() || generateStackName(),
        templateId,
        serviceName: serviceName.trim() || undefined,
        parameters: paramValues,
      }),
    {
      invalidate: [appsKeys.stacks(env)],
      success: C.submitted,
      onSuccess: (stack) => navigate(envHref(env, `apps/stacks/${enc(stack.id)}`)),
    },
  );

  const handleSubmit = async () => {
    if (!templateId) {
      void message.error(C.selectTemplateFirst);
      return;
    }
    if (missingRequired.length > 0) {
      void message.error(C.missingParams(missingRequired.length));
      return;
    }
    if (isProd) {
      await confirm({
        title: C.prodConfirmTitle(name.trim() || templateId),
        content: C.prodConfirmBody,
        okText: C.submit,
        danger: true,
        typeToConfirm: envObj?.name || env,
        productionLabel: envObj?.name || env,
        onOk: () => submitMutation.mutateAsync(),
      });
      return;
    }
    await submitMutation.mutateAsync();
  };

  return (
    <Card fill>
      <CardHead title={C.title} line />
      <CardBody form scroll>
        <div className={s.formWrap}>
          <VStack gap={20}>
            <Grid cols={2}>
              <VStack gap={4}>
                <Label>{C.name}</Label>
                <HStack nowrap>
                  <Input value={name} onChange={(e) => setName(e.target.value)} />
                  <Button icon={<RefreshCw size={14} />} aria-label={C.regenerate} onClick={() => setName(generateStackName())} />
                </HStack>
              </VStack>
              <VStack gap={4}>
                <Label>{C.serviceName}</Label>
                <Input value={serviceName} onChange={(e) => setServiceName(e.target.value)} />
              </VStack>
            </Grid>

            <VStack gap={4}>
              <Label>{C.template}</Label>
              <Select
                showSearch
                optionFilterProp="label"
                placeholder={C.templatePlaceholder}
                loading={templates.isLoading}
                value={templateId || undefined}
                onChange={setTemplateId}
                options={(templates.data ?? []).map((t) => ({
                  value: t.id,
                  label: `${t.name} · ${t.version || "1.0.0"}`,
                }))}
              />
            </VStack>

            <SectionTitle>{C.paramsTitle}</SectionTitle>
            {!templateId ? (
              <Notice type="info">{C.selectTemplateFirst}</Notice>
            ) : (templateDetail.data?.parameters ?? []).length === 0 ? (
              <Notice type="info">{C.paramsEmpty}</Notice>
            ) : (
              <VStack gap={12}>
                {missingRequired.length > 0 && <Notice type="warning">{C.missingParams(missingRequired.length)}</Notice>}
                {(templateDetail.data?.parameters ?? []).map((p) => {
                  const val = paramValues[p.key] ?? "";
                  return (
                    <VStack key={p.key} gap={4}>
                      <Label>{`${p.label || p.key}${p.required ? " *" : ""}`}</Label>
                      {p.type === "host" ? (
                        <HostPicker
                          env={env}
                          value={val ? val.split(",").filter(Boolean) : []}
                          onChange={(hosts) => setParamValues((prev) => ({ ...prev, [p.key]: hosts.join(",") }))}
                          valueKey="hostName"
                        />
                      ) : p.type === "bool" ? (
                        <Switch
                          checked={val === "true"}
                          onChange={(checked) => setParamValues((prev) => ({ ...prev, [p.key]: checked ? "true" : "false" }))}
                        />
                      ) : p.sensitive || p.type === "secret" ? (
                        <Input.Password
                          value={val}
                          onChange={(e) => setParamValues((prev) => ({ ...prev, [p.key]: e.target.value }))}
                        />
                      ) : (
                        <Input
                          value={val}
                          onChange={(e) => setParamValues((prev) => ({ ...prev, [p.key]: e.target.value }))}
                        />
                      )}
                    </VStack>
                  );
                })}
              </VStack>
            )}
          </VStack>
        </div>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "apps/stacks"))}>{msg.common.cancel}</Button>
        <Button type="primary" loading={submitMutation.isPending} onClick={() => void handleSubmit()}>
          {C.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
