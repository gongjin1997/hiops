// 新建部署堆栈（DESIGN.md 7.5，P5）：自动生成堆栈名、选部署模板、按模板声明渲染结构化参数输入（含 HostPicker / Switch），生产环境二次确认。
// 两栏（D25）：右边摘要栏列出模板会执行的步骤（缺执行条件的步骤标出原因和去配置）和目标主机；有步骤缺条件时不启动。
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { App as AntdApp, Button, Checkbox, Input, Select, Skeleton } from "antd";
import { RefreshCw, TriangleAlert } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardFoot, CardHead } from "@/components/Card/Card";
import { TargetHostList } from "@/components/HostPicker/HostPicker";
import { Descriptions } from "@/components/Info/Info";
import { Field, Grid, HStack, Label, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { LinkButton } from "@/components/IconButton/IconButton";
import { ErrorState } from "@/components/States/States";
import { AsideSection, FormColumns, NumberedSteps, useUnsavedGuard } from "@/components/Overlay/Forms";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { formatTime } from "@/lib/format";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { ParameterValue } from "../sections/ParameterFields";
import { parameterError, paramKind, stackValues, type Override } from "../parameters";
import P from "../parameterMessages.json";
import styles from "../sections/parameters.module.css";
import { appsKeys, createStack, useStepTypes, useTemplates } from "../api";
import { usePermissions } from "@/lib/auth";
import { VersionSelect } from "../versions/VersionControls";
import { hasCommon, hasRevision, product, useAppId, useDetail, useIntent, useVersions, versionHref } from "../versions/requests";
import L from "../versions/messages.json";
import { generateStackName } from "../util";
import s from "../apps.module.css";

const C = msg.apps.stacks.createPage;

export function StackCreatePage() {
  const env = useRequiredEnvId();
  const app = useAppId(env);
  const perms = usePermissions(env);
  if (perms.error || !perms.has("deploy.template:read")) return <Notice type="warning">{L.noAccess}</Notice>;
  return <StackForm key={JSON.stringify([env, app])} env={env} />;
}

function StackForm({ env }: { env: string }) {
  const { env: envObj } = useCurrentEnvironment();
  const prod = productionConfirmMeta(envObj, env);
  const navigate = useNavigate();
  const [sp, setSp] = useSearchParams();
  const confirm = useConfirm();
  const { message } = AntdApp.useApp();

  const [name, setName] = useState(() => generateStackName());
  const templateId = sp.get("templateId") ?? "";
  const manual = sp.has("chooseVersion");
  const requested = sp.getAll("templateVersion");
  const explicit = requested.length > 1 || sp.getAll("templateId").length > 1 ? "" : requested[0];
  const intent = useIntent();
  const [chosen, setChosen] = useState<{ id: string; version: string }>();
  const list = useVersions(env, templateId);
  const version = explicit ?? (chosen?.id === templateId ? chosen.version : undefined);
  useEffect(() => {
    if (!manual && version === undefined && list.data?.currentVersion) setChosen({ id: templateId, version: list.data.currentVersion });
  }, [manual, version, templateId, list.data]);
  const [serviceName, setServiceName] = useState("");
  const [overrides, setOverrides] = useState(new Map<string, Override>());
  const [onlyMissing, setOnlyMissing] = useState(false);
  const [editingKey, setEditingKey] = useState<string>();
  const [dropped, setDropped] = useState(false);
  const active = useRef(true);
  const pending = useRef(false);
  const fields = useRef<HTMLDivElement>(null);
  useEffect(() => { active.current = true; return () => { active.current = false; }; }, []);
  const [tried, setTried] = useState(false);

  const templates = useTemplates(env);
  const templateDetail = useDetail(env, version === undefined ? undefined : templateId, { version });
  const row = list.data?.items.find(item => item.version === version);
  const verified = !list.error && hasRevision(row?.revision) && row.revision === templateDetail.data?.revision;
  const blocked = !verified || list.isFetching || templateDetail.isFetching || templateDetail.isError ||
    !templateDetail.data || hasCommon(templateDetail.data.steps);
  const stepTypes = useStepTypes(env);
  const typeOf = useMemo(() => new Map((stepTypes.data ?? []).map((d) => [d.type, d])), [stepTypes.data]);
  const steps = templateDetail.data?.steps ?? [];
  const unmetSteps = steps.filter((st) => typeOf.get(st.type)?.available === false);
  const { rows, inputs } = stackValues(templateDetail.data?.parameters ?? [], overrides);
  const missingRequired = rows.filter(row => row.param.required && row.missing);
  const missing = rows.filter(row => row.missing);
  // 正在填写的未配置项保留到失焦，避免输入首个字符后行被过滤。
  const visibleRows = onlyMissing ? rows.filter(r => r.missing || r.param.key === editingKey) : rows;
  const targetHosts = [...new Set(rows.flatMap(row =>
    paramKind(row.param) === "host" && row.resolved ? row.resolved.split(",").filter(Boolean) : []))];

  // 刷新时仅保留当前模板里同名同类型的覆盖。已移除的键不能随请求带回。
  useEffect(() => {
    if (!templateDetail.data) return;
    const types = new Map(templateDetail.data.parameters?.map(p => [p.key, paramKind(p)]));
    const kept = new Map([...overrides].filter(([key, item]) => types.get(key) === item.type));
    if (kept.size !== overrides.size) {
      setOverrides(kept);
      setDropped(true);
    }
  }, [templateDetail.data, overrides]);

  const submitMutation = useAction(
    (confirmEnvironment?: string) => {
      if (blocked || !version) throw new Error(L.unavailable);
      const body = {
        name: name.trim() || undefined,
        templateId, templateVersion: version,
        serviceName: serviceName.trim() || undefined,
        parameters: inputs,
        confirmEnvironment,
      };
      return createStack(env, body, intent.key(env, body)).then(stack => {
        if (!stack?.id) throw new Error(L.invalidResponse);
        return stack;
      });
    },
    {
      invalidate: [appsKeys.stacks(env), appsKeys.template(env, templateId)],
      success: L.accepted,
      errorToast: false,
      onSuccess: (stack) => { if (active.current) navigate(envHref(env, `apps/stacks/${enc(stack.id)}`)); },
    },
  );

  useUnsavedGuard(overrides.size > 0 && !submitMutation.isPending && !submitMutation.isSuccess);
  const changeTemplate = async (id: string, nextVersion?: string) => {
    if (pending.current || (templateId === id && nextVersion === version)) return;
    if (overrides.size && !await confirm({ title: P.switchTemplate, content: P.replace, okText: P.switchTemplate, warning: true })) return;
    if (!active.current) return;
    setOverrides(new Map());
    setChosen(undefined);
    const next = new URLSearchParams(sp);
    next.set("templateId", id);
    next.delete("chooseVersion");
    if (nextVersion) next.set("templateVersion", nextVersion);
    else next.delete("templateVersion");
    setSp(next, { replace: true });
    setEditingKey(undefined);
    setTried(false);
    setOnlyMissing(false);
    setDropped(false);
    submitMutation.reset();
  };
  const errors = isApiError(submitMutation.error) ? submitMutation.error.fieldErrors : [];
  useEffect(() => {
    if (tried || submitMutation.error) fields.current?.querySelector('[role="alert"]')?.scrollIntoView?.({ block: "center" });
  }, [tried, submitMutation.error]);

  const handleSubmit = async () => {
    if (pending.current) return;
    setTried(true);
    setOnlyMissing(false);
    if (!templateId || blocked) {
      void message.error(templateId ? P.invalidTemplate : C.selectTemplateFirst);
      return;
    }
    if (missingRequired.length > 0) {
      void message.error(C.missingParams(missingRequired.length));
      return;
    }
    if (rows.some(row => row.invalid)) {
      void message.error(P.boolInvalid);
      return;
    }
    if (unmetSteps.length > 0) {
      void message.error(C.unmetBlocked);
      return;
    }
    pending.current = true;
    try {
      if (prod.isProd && !await confirm({
        title: C.prodConfirmTitle(name.trim() || templateId),
        content: C.prodConfirmBody,
        okText: C.submit,
        ...prod.confirmProps,
      })) return;
      if (active.current) await submitMutation.mutateAsync(prod.confirmEnvironment).catch(() => undefined);
    } finally {
      pending.current = false;
    }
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
                  extra={<Link to={versionHref(env, templateDetail.data.id, templateDetail.data.version)}>{C.editTemplate}</Link>}
                >
                  <Descriptions
                    columns={2}
                    items={[
                      { label: C.facts.version, value: templateDetail.data.version },
                      { label: C.facts.source, value: product(templateDetail.data) ? C.facts.sourceVersion : C.facts.sourceLocal },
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
                {(templateDetail.data.parameters ?? []).some((p) => paramKind(p) === "host") && (
                  <AsideSection title={C.asideHosts}>
                    <TargetHostList env={env} value={targetHosts} valueKey="hostName" />
                  </AsideSection>
                )}
              </>
            )
          }
        >
        <VStack gap={20} inert={submitMutation.isPending}>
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
              aria-label={C.template}
              labelRender={() => templateDetail.data?.name ?? templates.data?.find(t => t.id === templateId)?.name ?? C.templatePlaceholder}
              onChange={id => void changeTemplate(id)}
              options={(templates.data ?? []).map((t) => ({
                value: t.id,
                label: [t.name, t.version].filter(Boolean).join(" · "),
              }))}
            />
          </VStack>

          {templateId && <VStack gap={4}>
            <Label required>{L.title}</Label>
            <VersionSelect list={list} version={version} onChange={v => void changeTemplate(templateId, v)} />
            <Sub>{L.stackRule}</Sub>
            {manual && !version && <Notice>{L.choose}</Notice>}
            {list.error ? <ErrorState error={list.error} onRetry={() => void list.refetch()} /> :
              !list.isFetching && !list.data?.items.length ? <Notice>{L.empty}</Notice> : null}
            {templateDetail.data && !verified && !templateDetail.isError && <Notice type="warning">{L.changed}</Notice>}
            {hasCommon(templateDetail.data?.steps) && <Notice type="warning">{L.common}</Notice>}
          </VStack>}
          <SectionTitle extra={templateId && <Button size="small" icon={<RefreshCw size={14} />}
            onClick={() => { submitMutation.reset(); setDropped(false); void list.refetch(); if (version !== undefined) void templateDetail.refetch(); }}
            loading={templateDetail.isFetching}>{P.refresh}</Button>}>{C.paramsTitle}</SectionTitle>
          {dropped && <Notice type="warning">{P.badType}</Notice>}
          {!templateId ? <Notice>{C.selectTemplateFirst}</Notice> : templateDetail.isLoading || list.isLoading ? <Skeleton active /> :
            templateDetail.isError ? <ErrorState error={templateDetail.error} onRetry={() => void templateDetail.refetch()} /> :
            !templateDetail.data ? null : !rows.length ? <Notice>{C.paramsEmpty}</Notice> : (
              <div ref={fields}>
                <HStack justify="between">
                  <Checkbox checked={onlyMissing} onChange={e => setOnlyMissing(e.target.checked)}>
                    {P.onlyMissing} ({missing.length})
                  </Checkbox>
                  <Sub>{P.keep}</Sub>
                </HStack>
                {missingRequired.length > 0 && <Notice type="warning">{C.missingParams(missingRequired.length)}</Notice>}
                {onlyMissing && !visibleRows.length && <Notice>{P.noneMissing}</Notice>}
                {visibleRows.map(({ param, value, override, missing }) => {
                  const label = param.label || param.key;
                  const server = errors.find(e => e.field === "parameters." + param.key)?.message;
                  const error = server || (tried && param.required && missing ? P.missingRequired : undefined);
                  const change = (next?: string) => {
                    if (submitMutation.isError) submitMutation.reset();
                    setOverrides(prev => {
                      const updated = new Map(prev);
                      if (next === undefined) updated.delete(param.key);
                      else updated.set(param.key, { type: paramKind(param), value: next });
                      return updated;
                    });
                  };
                  return (
                    <div className={styles.stackRow} role="group" aria-label={param.key} key={param.key}
                      onFocus={() => setEditingKey(param.key)}
                      onBlur={event => { if (!event.currentTarget.contains(event.relatedTarget)) setEditingKey(undefined); }}>
                      <Field label={<span className={styles.paramLabel}>
                        {label}
                        {param.label && param.label !== param.key && <Sub>{param.key}</Sub>}
                        {(!missing || paramKind(param) !== "bool") && <Sub>{override === "" && param.defaultValue ? P.clearOverride :
                          missing ? P.unset : override === undefined ? P.default : P.override}</Sub>}
                      </span>} required={param.required} error={error}>
                        <HStack nowrap>
                          <ParameterValue env={env} param={param} label={label} value={value} error={!!error} onChange={change} />
                          {override !== undefined && <LinkButton className={styles.reset}
                            onClick={() => change()}>{param.defaultValue ? msg.common.restoreDefault : P.reset}</LinkButton>}
                        </HStack>
                        {param.description && <Sub>{param.description}</Sub>}
                      </Field>
                    </div>
                  );
                })}
              </div>
            )}
          {!!submitMutation.error && <Notice type="error">{parameterError(submitMutation.error)}</Notice>}
        </VStack>
        </FormColumns>
      </CardBody>
      <CardFoot>
        <Button onClick={() => navigate(envHref(env, "apps/stacks"))}>{msg.common.cancel}</Button>
        <Button type="primary" disabled={!!templateId && blocked} loading={submitMutation.isPending} onClick={() => void handleSubmit()}>
          {C.submit}
        </Button>
      </CardFoot>
    </Card>
  );
}
