// 新建部署堆栈（DESIGN.md 7.5，P5）：自动生成堆栈名、选部署模板、按模板声明渲染结构化参数输入（含 HostPicker / Switch），生产环境二次确认。
// 两栏（D25）：右边摘要栏列出模板会执行的步骤（缺执行条件的步骤标出原因和去配置）和目标主机；有步骤缺条件时不启动。
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { App as AntdApp, Button, Input, Select, Switch } from "antd";
import { RefreshCw, TriangleAlert } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { HostPicker, TargetHostList } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Field, Grid, HStack, Label, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { AsideSection, FormColumns, NumberedSteps } from "@/components/Overlay/Forms";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { formatTime } from "@/lib/format";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { appsKeys, createStack, useStepTypes, useTemplate, useTemplates } from "../api";
import { generateStackName } from "../util";
import s from "../apps.module.css";

const C = msg.apps.stacks.createPage;

export function StackCreatePage() {
  const env = useRequiredEnvId();
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const [sp] = useSearchParams();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();

  const [name, setName] = useState(() => generateStackName());
  const [templateId, setTemplateId] = useState(() => sp.get("templateId") ?? "");
  const [serviceName, setServiceName] = useState("");
  const [paramValues, setParamValues] = useState<Record<string, string>>({});
  const [tried, setTried] = useState(false);

  const templates = useTemplates(env);
  const templateDetail = useTemplate(env, templateId || undefined);
  const stepTypes = useStepTypes(env);
  const typeOf = useMemo(() => new Map((stepTypes.data ?? []).map((d) => [d.type, d])), [stepTypes.data]);
  const steps = templateDetail.data?.steps ?? [];
  const unmetSteps = steps.filter((st) => typeOf.get(st.type)?.available === false);
  const targetHosts = useMemo(() => {
    const out = new Set<string>();
    for (const p of templateDetail.data?.parameters ?? []) {
      if (p.type !== "host") continue;
      for (const h of (paramValues[p.key] ?? "").split(",")) if (h) out.add(h);
    }
    return [...out];
  }, [templateDetail.data, paramValues]);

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
    (confirmEnvironment?: string) =>
      createStack(env, {
        name: name.trim() || generateStackName(),
        templateId,
        serviceName: serviceName.trim() || undefined,
        parameters: paramValues,
        confirmEnvironment,
      }),
    {
      invalidate: [appsKeys.stacks(env)],
      success: C.submitted,
      onSuccess: (stack) => navigate(envHref(env, `apps/stacks/${enc(stack.id)}`)),
    },
  );

  const handleSubmit = async () => {
    setTried(true);
    if (!templateId) {
      void message.error(C.selectTemplateFirst);
      return;
    }
    if (missingRequired.length > 0) {
      void message.error(C.missingParams(missingRequired.length));
      return;
    }
    if (unmetSteps.length > 0) {
      void message.error(C.unmetBlocked);
      return;
    }
    if (prod.isProd) {
      await confirm({
        title: C.prodConfirmTitle(name.trim() || templateId),
        content: C.prodConfirmBody,
        okText: C.submit,
        ...prod.confirmProps,
        onOk: () => submitMutation.mutateAsync(prod.confirmEnvironment),
      });
      return;
    }
    await submitMutation.mutateAsync(undefined);
  };

  return (
    <Card fill>
      <CardHead title={C.title} line />
      <CardBody form scroll>
        <FormColumns
          aside={
            !templateDetail.data ? (
              <AsideSection title={C.asideSteps}>
                <span className={s.muted}>{C.asideNoTemplate}</span>
              </AsideSection>
            ) : (
              <>
                <AsideSection
                  title={C.asideTemplate}
                  extra={<Link to={envHref(env, `apps/templates/${enc(templateDetail.data.id)}`)}>{C.editTemplate}</Link>}
                >
                  <Descriptions
                    columns={2}
                    items={[
                      { label: C.facts.version, value: templateDetail.data.version || "1.0.0" },
                      { label: C.facts.source, value: templateDetail.data.sourceVersionId ? C.facts.sourceVersion : C.facts.sourceLocal },
                      { label: C.facts.params, value: C.countOf(templateDetail.data.parameters?.length ?? 0) },
                      { label: C.facts.updatedAt, value: templateDetail.data.updatedAt ? formatTime(templateDetail.data.updatedAt) : msg.common.empty },
                    ]}
                  />
                </AsideSection>
                <AsideSection title={C.asideSteps} extra={<span className={s.muted}>{C.countOf(steps.length)}</span>}>
                  {unmetSteps.length > 0 && <Notice type="warning">{C.unmetWarn(unmetSteps.length)}</Notice>}
                  {steps.length === 0 ? (
                    <span className={s.muted}>{C.asideNoSteps}</span>
                  ) : (
                    <NumberedSteps
                      items={steps.map((st) => {
                        const d = typeOf.get(st.type);
                        const title = st.name || st.key;
                        const typeLabel = d?.displayName ?? st.type;
                        return {
                          key: st.key,
                          title,
                          detail: typeLabel !== title ? typeLabel : undefined,
                          extra: d?.available === false && (
                            <span className={s.stepWarn}>
                              <TriangleAlert size={12} aria-hidden />
                              <span>{d.unavailableReason}</span>
                              {d.fixPath && <Link to={d.fixPath}>{C.goConfig}</Link>}
                            </span>
                          ),
                        };
                      })}
                    />
                  )}
                </AsideSection>
                {(templateDetail.data.parameters ?? []).some((p) => p.type === "host") && (
                  <AsideSection title={C.asideHosts}>
                    <TargetHostList env={env} value={targetHosts} valueKey="hostName" />
                  </AsideSection>
                )}
              </>
            )
          }
        >
        <VStack gap={20}>
          <Grid cols={2}>
            <VStack gap={4}>
              <Label optional>{C.name}</Label>
              <HStack nowrap>
                <Input value={name} onChange={(e) => setName(e.target.value)} />
                <Button icon={<RefreshCw size={14} />} aria-label={C.regenerate} onClick={() => setName(generateStackName())} />
              </HStack>
            </VStack>
            <VStack gap={4}>
              <Label optional>{C.serviceName}</Label>
              <Input value={serviceName} onChange={(e) => setServiceName(e.target.value)} />
            </VStack>
          </Grid>

          <VStack gap={4}>
            <Label required>{C.template}</Label>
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
                  <Field
                    key={p.key}
                    label={p.label || p.key}
                    required={p.required}
                    error={tried && p.required && !val.trim() ? msg.common.fieldRequired(p.label || p.key) : undefined}
                  >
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
                  </Field>
                );
              })}
            </VStack>
          )}
        </VStack>
        </FormColumns>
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
