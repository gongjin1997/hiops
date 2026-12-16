// 接口详情（DESIGN.md 7.10，P3）：左栏对象面板，右栏四页签“概览”“授权”“监控”“测试”；测试请求用表格式键值输入（R1）。
import { useEffect, useMemo, useState } from "react";
import { useParams } from "react-router";
import { Button, Form, Input, Select, Switch } from "antd";
import { Play, Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { TimeSeries } from "@/components/Chart/TimeSeries";
import { CodeViewer } from "@/components/Code/Code";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { ObjectGone } from "@/components/Guard/Guard";
import { Descriptions, ObjectPanel, StatRow, StatTile } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormActions } from "@/components/Overlay/Forms";
import { ForbiddenState, PageState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { useMe, useNavigation, usePermissions } from "@/lib/auth";
import { session } from "../batch/session";
import { validTag } from "../tags/value";
import T from "../tags/messages.json";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction, errorText } from "@/lib/query/action";
import {
  gatewayApi,
  gatewayKeys,
  useGatewayApps,
  useGatewayRule,
  type GatewayMonitorStats,
  type GatewayParameter,
  type GatewayRule,
} from "../api";
import { useGatewaySave } from "../useGatewaySave";
import s from "../api.module.css";

const A = msg.api;
const D = A.detail;

export function ApiDetailPage() {
  const { id = "", tab = "overview" } = useParams();
  const env = useRequiredEnvId();
  const me = useMe(), nav = useNavigation(env);
  const access = session(env, me.data, nav.data);
  if (me.isFetching || nav.isFetching) return null;
  if (me.error || nav.error || !access) return <ForbiddenState />;
  return <RuleDetail key={JSON.stringify([id, access.key])} env={env} id={id} tab={tab} actor={access.key} />;
}

function RuleDetail({ env, id, tab, actor }: { env: string; id: string; tab: string; actor: string }) {
  const perms = usePermissions(env);
  const detail = useGatewayRule(env, id, tab === "overview" ? actor : undefined);
  const received = detail.error ? undefined : detail.data?.rule;
  const invalid = received && (received.id !== id ||
    (received.tags !== undefined && (!Array.isArray(received.tags) || !received.tags.every(validTag))));
  const rule = invalid ? undefined : received;
  const monitor = detail.data?.monitor;
  usePageCrumbs([rule && { label: rule.name }]);

  if (detail.isLoading) return null;
  if (detail.error) return <PageState kind="error" description={errorText(detail.error)} />;
  if (invalid) return <PageState kind="error" description={T.malformed} />;
  if (!rule) return <ObjectGone what={D.gone} listLabel={D.backList} listTo={envHref(env, "api/apis")} />;

  const canWrite = perms.has("gateway.rule:write");
  const base = envHref(env, `api/apis/${encodeURIComponent(rule.id)}`);
  const active = (["overview", "auth", "monitor", "test"] as const).includes(tab as "overview") ? tab : "overview";

  return (
    <SplitCard>
      <Pane width="side">
        <ObjectPanel
          name={rule.name}
          meta={(
            <HStack gap={8}>
              <Tag outline><Mono>{rule.method}</Mono></Tag>
              <StatusDot tone={rule.enabled ? "success" : "neutral"}>{rule.enabled ? A.common.enabled : A.common.disabled}</StatusDot>
            </HStack>
          )}
          facts={[
            { label: D.facts.upstream, value: rule.upstreamAlias || rule.service || msg.common.empty },
            { label: D.facts.path, value: <Mono>{rule.path || rule.targetUrl || msg.common.empty}</Mono> },
            { label: D.facts.router, value: rule.routerUrl || msg.common.empty },
            { label: D.facts.revision, value: `V${rule.revision}` },
            { label: D.facts.updatedAt, value: <Time value={rule.updatedAt} /> },
          ]}
        />
      </Pane>
      <Pane className={active === "auth" ? s.authPane : undefined}>
        <CardTabs
          label={rule.name}
          active={active}
          items={[
            { key: "overview", label: D.tabs.overview, to: `${base}/overview` },
            { key: "auth", label: D.tabs.auth, to: `${base}/auth` },
            { key: "monitor", label: D.tabs.monitor, to: `${base}/monitor` },
            { key: "test", label: D.tabs.test, to: `${base}/test` },
          ]}
        />
        <VStack gap={24} pad="content" scroll fill className={active === "auth" ? s.authPanel : undefined}>
          {active === "overview" && <OverviewTab rule={rule} query={detail} />}
          {active === "auth" && <AuthTab key={JSON.stringify([env, id, canWrite])} env={env} rule={rule} canWrite={canWrite} />}
          {active === "monitor" && <MonitorTab monitor={monitor} />}
          {active === "test" && <TestTab env={env} rule={rule} />}
        </VStack>
      </Pane>
    </SplitCard>
  );
}

function OverviewTab({ rule, query }: { rule: GatewayRule; query: { isLoading: boolean; isFetching: boolean; error: unknown; refetch: () => unknown } }) {
  const paramCols: Column<GatewayParameter>[] = [
    { key: "type", title: A.rules.form.paramType, width: 120, render: (_, r) => A.rules.form.paramTypes[r.type ?? "query"] ?? r.type ?? msg.common.empty },
    { key: "source", title: A.rules.form.paramSource, render: (_, r) => <Mono>{r.source || r.name || msg.common.empty}</Mono> },
    { key: "target", title: A.rules.form.paramTarget, render: (_, r) => <Mono>{r.target || msg.common.empty}</Mono> },
    { key: "value", title: A.rules.form.paramValue, render: (_, r) => (r.value ? <Mono>{r.value}</Mono> : msg.common.empty) },
  ];

  return (
    <VStack gap={24}>
      <VStack gap={12}>
        <SectionTitle>{D.overview.basic}</SectionTitle>
        <Descriptions
          columns={2}
          items={[
            { label: A.rules.form.name, value: rule.name },
            { label: A.rules.form.method, value: <Mono>{rule.method}</Mono> },
            { label: A.rules.form.path, value: <Mono>{rule.path || rule.targetUrl || msg.common.empty}</Mono> },
            { label: A.rules.form.upstream, value: rule.upstreamAlias || rule.service || msg.common.empty },
            { label: T.tags, value: rule.tags?.length ? <HStack>{rule.tags.map(t => <Tag key={t}>{t}</Tag>)}</HStack> : msg.common.empty, span: 2 },
            { label: D.overview.queryKeys, value: rule.queryKeys?.length ? rule.queryKeys.map((k) => <Tag key={k} outline><Mono>{k}</Mono></Tag>) : msg.common.empty },
            { label: D.overview.strictQuery, value: rule.strictQueryKeys ? A.common.yes : A.common.no },
            { label: A.rules.form.description, value: rule.description || msg.common.empty, span: 2 },
          ]}
        />
      </VStack>

      <VStack gap={12}>
        <SectionTitle>{D.overview.limits}</SectionTitle>
        <Descriptions
          columns={4}
          items={[
            { label: A.rules.form.isLimit, value: rule.isLimit ? A.common.enabled : A.rules.limitOff },
            { label: A.rules.form.perMinute, value: rule.isLimit ? rule.perMinute : msg.common.empty },
            { label: A.rules.form.perHour, value: rule.isLimit ? rule.perHour : msg.common.empty },
            { label: A.rules.form.perDay, value: rule.isLimit ? rule.perDay : msg.common.empty },
          ]}
        />
      </VStack>

      <VStack gap={12}>
        <SectionTitle>{D.overview.params}</SectionTitle>
        <DataTable<GatewayParameter>
          inset
          noFoot
          columns={paramCols}
          rowKey={(r) => `${r.type ?? ""}:${r.source ?? r.name ?? ""}:${r.target ?? ""}:${r.value ?? ""}`}
          data={rule.parameters ?? []}
          query={query}
          empty={{ title: D.overview.noParams }}
          ariaLabel={D.overview.params}
        />
      </VStack>
    </VStack>
  );
}

function AuthTab({ env, rule, canWrite }: { env: string; rule: GatewayRule; canWrite: boolean }) {
  const apps = useGatewayApps(env);
  const [form] = Form.useForm<{ needAuthorize: boolean; authAppIds: string[] }>();
  const initialApps = useMemo(
    () => (rule.authAppIds ?? []).map((e) => e?.appid ?? "").filter(Boolean),
    [rule.authAppIds],
  );
  const save = useGatewaySave(form,
    (v: { needAuthorize: boolean; authAppIds: string[] }) =>
      gatewayApi.updateRuleAuth(env, rule.id, {
        needAuthorize: v.needAuthorize,
        authAppIds: v.authAppIds ?? [],
        authServiceAccounts: [],
      }),
    { success: D.auth.saved, invalidate: [gatewayKeys.rule(env, rule.id), gatewayKeys.rules(env)] },
  );
  useEffect(() => {
    if (!save.dirty && !save.submitting) form.setFieldsValue({ needAuthorize: rule.needAuthorize, authAppIds: initialApps });
  }, [form, rule.needAuthorize, initialApps, save.dirty, save.submitting]);

  const appOptions = (apps.data?.applications ?? []).map((a) => ({ value: a.slug, label: a.name || a.slug }));
  const needAuth = Form.useWatch("needAuthorize", form);

  return (
    <VStack gap={16}>
      <Form {...save.formProps} layout="vertical" disabled={!canWrite || save.submitting}
        onFinish={canWrite ? save.formProps.onFinish : undefined}>
        <Form.Item name="needAuthorize" label={D.auth.needAuthorize} valuePropName="checked" extra={D.auth.needAuthorizeHint}>
          <Switch />
        </Form.Item>
        {needAuth && (
          <Form.Item name="authAppIds" label={D.auth.apps} extra={appOptions.length === 0 ? D.auth.noApps : undefined}>
            <Select mode="multiple" showSearch optionFilterProp="label" placeholder={D.auth.appsPlaceholder} options={appOptions} />
          </Form.Item>
        )}
        {canWrite && save.error}
        {canWrite && (
          <FormActions>
            <Button type="primary" htmlType="submit" loading={save.submitting}>{D.auth.save}</Button>
          </FormActions>
        )}
      </Form>
    </VStack>
  );
}

function MonitorTab({ monitor }: { monitor?: GatewayMonitorStats }) {
  const [asTable, setAsTable] = useState(false);
  const histRate = monitor && monitor.historyCount > 0 ? `${Math.round((monitor.historySuccessCount / monitor.historyCount) * 100)}%` : msg.common.empty;
  const todayRate = monitor && monitor.todayCount > 0 ? `${Math.round((monitor.successCount / monitor.todayCount) * 100)}%` : msg.common.empty;

  const entries = useMemo(() => Object.entries(monitor?.sevenDayChartPara ?? {}).reverse(), [monitor]);
  const x = entries.map(([d]) => (d.length === 8 ? `${d.slice(0, 4)}-${d.slice(4, 6)}-${d.slice(6, 8)}` : d));
  const vals = entries.map(([, v]) => v);

  return (
    <VStack gap={24}>
      <StatRow>
        <StatTile label={D.monitor.historyCount} value={monitor?.historyCount ?? 0} unit={D.monitor.unit} />
        <StatTile label={D.monitor.historySuccess} value={histRate} />
        <StatTile label={D.monitor.todayCount} value={monitor?.todayCount ?? 0} unit={D.monitor.unit} />
        <StatTile label={D.monitor.todaySuccess} value={todayRate} />
      </StatRow>
      <VStack gap={12}>
        <SectionTitle extra={<Button size="small" onClick={() => setAsTable((v) => !v)}>{asTable ? D.monitor.asChart : D.monitor.asTable}</Button>}>
          {D.monitor.sevenDay}
        </SectionTitle>
        <TimeSeries x={x} series={[{ name: D.monitor.sevenDay, data: vals }]} kind="bar" unit={D.monitor.unit} ariaLabel={D.monitor.sevenDay} asTable={asTable} />
      </VStack>
    </VStack>
  );
}

interface TestField {
  key: string;
  value: string;
  type: "string" | "number" | "boolean";
}

function TestTab({ env, rule }: { env: string; rule: GatewayRule }) {
  const [fields, setFields] = useState<TestField[]>(() =>
    (rule.queryKeys ?? []).map((k) => ({ key: k, value: "", type: "string" })),
  );
  const [result, setResult] = useState<{ elapsed: number; body: string } | null>(null);

  const invoke = useAction(
    async () => {
      const payload: Record<string, unknown> = {};
      for (const f of fields) {
        const k = f.key.trim();
        if (!k) continue;
        if (f.type === "number") payload[k] = Number(f.value);
        else if (f.type === "boolean") payload[k] = f.value === "true" || f.value === "1";
        else payload[k] = f.value;
      }
      const start = performance.now();
      const res = await gatewayApi.invokeRule(env, rule.id, rule.method, payload);
      const elapsed = Math.round(performance.now() - start);
      setResult({ elapsed, body: typeof res === "string" ? res : JSON.stringify(res, null, 2) });
      return res;
    },
    { success: D.test.success, errorToast: false },
  );

  return (
    <VStack gap={16}>
      <Notice type="info">{D.test.hint}</Notice>
      <SectionTitle>{D.test.paramsTitle}</SectionTitle>
      <VStack gap={8}>
        {fields.map((f, idx) => (
          <div key={idx} className={s.kvRow}>
            <Input
              value={f.key}
              placeholder={D.test.fieldKey}
              spellCheck={false}
              onChange={(e) => setFields((prev) => prev.map((it, i) => (i === idx ? { ...it, key: e.target.value } : it)))}
            />
            <Select
              value={f.type}
              options={Object.entries(D.test.fieldTypes).map(([value, label]) => ({ value, label }))}
              onChange={(v) => setFields((prev) => prev.map((it, i) => (i === idx ? { ...it, type: v as TestField["type"] } : it)))}
            />
            <Input
              value={f.value}
              placeholder={D.test.fieldValue}
              spellCheck={false}
              onChange={(e) => setFields((prev) => prev.map((it, i) => (i === idx ? { ...it, value: e.target.value } : it)))}
            />
            <Button type="text" danger icon={<Trash2 size={14} aria-hidden />} onClick={() => setFields((prev) => prev.filter((_, i) => i !== idx))} aria-label={A.common.delete} />
          </div>
        ))}
        <HStack gap={8} justify="between">
          <Button size="small" icon={<Plus size={14} aria-hidden />} onClick={() => setFields((prev) => [...prev, { key: "", value: "", type: "string" }])}>
            {D.test.addField}
          </Button>
          <Button type="primary" icon={<Play size={14} aria-hidden />} loading={invoke.isPending} onClick={() => invoke.mutate()}>
            {D.test.send}
          </Button>
        </HStack>
      </VStack>

      {!!invoke.error && <Notice type="error">{errorText(invoke.error)}</Notice>}
      {result && (
        <VStack gap={12}>
          <SectionTitle>{D.test.resultTitle}</SectionTitle>
          <Descriptions columns={2} items={[{ label: D.test.elapsed, value: D.test.ms(result.elapsed) }]} />
          <CodeViewer value={result.body} language="json" ariaLabel={D.test.responseBody} minHeight={180} />
        </VStack>
      )}
    </VStack>
  );
}
