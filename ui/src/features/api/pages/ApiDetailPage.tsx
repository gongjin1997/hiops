// 接口详情（docs/design/页面设计.md 7.10，P3）：左栏对象面板，右栏四页签“概览”“授权”“监控”“测试”；测试请求用表格式键值输入（R1）。
import { useEffect, useMemo, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { Button, Flex, Form, Input, Select, Skeleton, Switch, Tag } from "antd";
import { Play, Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { TimeSeries } from "@/components/Chart/TimeSeries";
import { tokens } from "@/design/tokens";
import { formatNumber } from "@/lib/format";
import { calendarDay, dateLabel, wallTime, zoneId } from "@/lib/format/calendar";
import { CodeViewer } from "@/components/Code/Code";
import { useMe, useNavigation, usePermissions, useSiteTimezone } from "@/lib/auth";
import { session } from "../batch/session";
import { validTag } from "../tags/value";
import { parameterTypes } from "./ParameterFields";
import { boundCaller, callerAccess, callerOptions } from "../caller";
import M from "../gatewayMessages.json";
import T from "../tags/messages.json";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { usePageCrumbs } from "@/lib/page/meta";
import { useAction, errorText } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import {
  CALL_ID_HEADER,
  gatewayApi,
  gatewayKeys,
  useGatewayRule,
  useGatewayRuleMonitor,
  useGatewayUpstreams,
  type GatewayCallMetrics,
  type GatewayRuleMonitor,
  type GatewayParameter,
  type GatewayRule,
} from "../api";
import { labelOf } from "@/lib/status";
import { useGatewaySave } from "../useGatewaySave";
import s from "../api.module.css";
import { type Column, CopyText, DataTable, DescriptionList, ErrorState, ForbiddenState, FormActions, Hint, Mono, Notice, ObjectGone, ObjectSummary, PageState, Panel, PaneSection, SectionTitle, SettingsForm, SplitPanel, StatRow, StatTile, StatusDot, Time, TimeRangeFilter } from "@/foundation";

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
  const mismatch = detail.data?.envId !== undefined && detail.data.envId !== env;
  const rule = invalid || mismatch ? undefined : received;
  const caller = boundCaller(env, detail.data);
  const upstreams = useGatewayUpstreams(env);
  usePageCrumbs([rule && { label: rule.name }]);

  if (detail.isLoading) return null;
  if (detail.error) return <PageState kind="error" description={errorText(detail.error)} />;
  if (mismatch) return <PageState kind="error" description={M.scopeMismatch} />;
  if (invalid) return <PageState kind="error" description={T.malformed} />;
  if (!rule) return <ObjectGone what={D.gone} listLabel={D.backList} listTo={envHref(env, "api/apis")} />;

  const canWrite = perms.has("gateway.rule:write");
  const alias = rule.upstreamAlias || rule.service;
  const base = envHref(env, `api/apis/${encodeURIComponent(rule.id)}`);
  const active = (["overview", "auth", "monitor", "test"] as const).includes(tab as "overview") ? tab : "overview";

  return (
    <SplitPanel
      side={<ObjectSummary
        name={rule.name}
        meta={(
          <Flex wrap align="center" gap={8}>
            <Tag><Mono>{rule.method}</Mono></Tag>
            <StatusDot tone={rule.enabled ? "success" : "neutral"}>{rule.enabled ? A.common.enabled : A.common.disabled}</StatusDot>
          </Flex>
        )}
        facts={[
          { label: D.facts.upstream, value: alias ? upstreams.data?.items?.find((u) => u.alias === alias)?.name || alias : msg.common.empty },
          { label: D.facts.path, value: <Mono>{rule.path || rule.targetUrl || msg.common.empty}</Mono> },
          { label: D.facts.router, value: rule.routerId === "default" ? M.defaultRoute : rule.routerUrl || rule.routerId || msg.common.empty },
          { label: D.facts.revision, value: `V${rule.revision}` },
          { label: D.facts.updatedAt, value: <Time value={rule.updatedAt} /> },
        ]}
      />}
    >
      <Panel
        variant="plain"
        padding="none"
        tabs={{ active, items: [
            { key: "overview", label: D.tabs.overview, to: `${base}/overview` },
            { key: "auth", label: D.tabs.auth, to: `${base}/auth` },
            { key: "monitor", label: D.tabs.monitor, to: `${base}/monitor` },
            { key: "test", label: D.tabs.test, to: `${base}/test` },
          ] }}
      >
        <PaneSection>
          {active === "overview" && <OverviewTab rule={rule} query={detail} />}
          {active === "auth" && <AuthTab key={JSON.stringify([env, id, canWrite, caller])} env={env} rule={rule} caller={caller} canWrite={canWrite} />}
          {active === "monitor" && <MonitorTab env={env} rule={rule} />}
          {active === "test" && <TestTab key={rule.revision} env={env} rule={rule} caller={caller} canWrite={canWrite} canReadCalls={perms.has("gateway.call:read")} />}
        </PaneSection>
      </Panel>
    </SplitPanel>
  );
}

const place = (location?: string) => labelOf(M.locations as Record<string, string>, location || "parameter", "api.paramLocation");
const isStatic = (p: GatewayParameter) => !p.type || p.type === "config" || p.type === "static";

/** 静态附加没有来源参数；位置映射写“位置 / 名称”。 */
function paramSource(p: GatewayParameter) {
  if (isStatic(p)) return "";
  return p.type === "mapping" ? `${place(p.source)} / ${p.name ?? ""}` : p.source;
}

/** 静态附加、位置映射的目标是“放在哪 / 叫什么”；查询参数、请求头映射的位置由类型说明，只写名称。 */
function paramTarget(p: GatewayParameter) {
  if (isStatic(p)) return `${place(p.target)} / ${p.name ?? ""}`;
  return p.type === "mapping" ? `${place(p.target)} / ${p.value ?? ""}` : p.target;
}

function OverviewTab({ rule, query }: { rule: GatewayRule; query: { isLoading: boolean; isFetching: boolean; error: unknown; refetch: () => unknown } }) {
  const paramCols: Column<GatewayParameter>[] = [
    { key: "type", title: A.rules.form.paramType, width: 120, render: (_, r) => labelOf(parameterTypes, r.type || "config", "api.paramType") },
    { key: "source", title: A.rules.form.paramSource, render: (_, r) => <Mono>{paramSource(r) || msg.common.empty}</Mono> },
    { key: "target", title: A.rules.form.paramTarget, render: (_, r) => <Mono>{paramTarget(r) || msg.common.empty}</Mono> },
    { key: "value", title: A.rules.form.paramValue, render: (_, r) => (r.type !== "mapping" && r.value ? <Mono>{r.value}</Mono> : msg.common.empty) },
  ];

  return (
    <Flex vertical gap={24}>
      <Flex vertical gap={12}>
        <SectionTitle>{D.overview.basic}</SectionTitle>
        <DescriptionList
          columns={2}
          items={[
            { label: A.rules.form.app, value: <Mono>{rule.appId || msg.common.empty}</Mono> },
            { label: T.tags, value: rule.tags?.length ? <Flex gap={8} wrap align="center">{rule.tags.map(t => <Tag key={t}>{t}</Tag>)}</Flex> : msg.common.empty },
            { label: D.overview.queryKeys, value: rule.queryKeys?.length
              ? <Flex gap={8} wrap align="center">{rule.queryKeys.map((k) => <Tag key={k}><Mono>{k}</Mono></Tag>)}</Flex> : msg.common.empty },
            { label: D.overview.strictQuery, value: rule.strictQueryKeys ? A.common.yes : A.common.no },
            { label: A.rules.form.description, value: rule.description || msg.common.empty, span: 2 },
          ]}
        />
      </Flex>

      <Flex vertical gap={12}>
        <SectionTitle>{D.overview.limits}</SectionTitle>
        <DescriptionList
          columns={4}
          items={[
            { label: A.rules.form.isLimit, value: rule.isLimit ? A.common.enabled : A.rules.limitOff },
            { label: A.rules.form.perMinute, value: rule.isLimit ? rule.perMinute : msg.common.empty },
            { label: A.rules.form.perHour, value: rule.isLimit ? rule.perHour : msg.common.empty },
            { label: A.rules.form.perDay, value: rule.isLimit ? rule.perDay : msg.common.empty },
          ]}
        />
      </Flex>

      <Flex vertical gap={12}>
        <SectionTitle>{D.overview.params}</SectionTitle>
        <DataTable<GatewayParameter>
          variant="inset"
          noFoot
          columns={paramCols}
          rowKey={(r) => `${r.type ?? ""}:${r.source ?? r.name ?? ""}:${r.target ?? ""}:${r.value ?? ""}`}
          data={rule.parameters ?? []}
          query={query}
          empty={{ title: D.overview.noParams }}
          ariaLabel={D.overview.params}
        />
      </Flex>
    </Flex>
  );
}

function AuthTab({ env, rule, caller, canWrite }: { env: string; rule: GatewayRule; caller?: string; canWrite: boolean }) {
  type Grants = { needAuthorize: boolean; authAppIds: string[]; authServiceAccounts: string[] };
  const [form] = Form.useForm<Grants>();
  const initialApps = useMemo(
    () => (rule.authAppIds ?? []).map((e) => e?.appid ?? "").filter(Boolean),
    [rule.authAppIds],
  );
  const save = useGatewaySave(form,
    (v: Grants) =>
      gatewayApi.updateRuleAuth(env, rule.id, {
        needAuthorize: v.needAuthorize,
        authAppIds: v.authAppIds ?? [],
        authServiceAccounts: v.authServiceAccounts ?? [],
      }),
    { success: D.auth.saved, invalidate: [gatewayKeys.rule(env, rule.id), gatewayKeys.rules(env)] },
  );
  useEffect(() => {
    if (!save.dirty && !save.submitting) form.setFieldsValue({ needAuthorize: rule.needAuthorize, authAppIds: initialApps, authServiceAccounts: rule.authServiceAccounts ?? [] });
  }, [form, rule.needAuthorize, rule.authServiceAccounts, initialApps, save.dirty, save.submitting]);

  const appOptions = callerOptions(caller, initialApps);
  const needAuth = Form.useWatch("needAuthorize", form);
  const selected = Form.useWatch("authAppIds", form);
  const access = callerAccess(rule, caller, selected);
  const hint = { owner: M.ownerAccess, listed: M.listed, denied: M.notListed, unknown: M.missingCaller }[access];

  return (
    <Flex vertical gap={24}>
      {caller && <DescriptionList columns={2} items={[
        { label: M.caller, value: <Mono>{caller}</Mono> },
        { label: A.rules.form.app, value: <Mono>{rule.appId || msg.common.empty}</Mono> },
      ]} />}
      <SettingsForm {...save.formProps} disabled={!canWrite || save.submitting}
        onFinish={canWrite ? save.formProps.onFinish : undefined}>
        <Form.Item name="needAuthorize" label={D.auth.needAuthorize} valuePropName="checked" extra={M.accessHint}>
          <Switch />
        </Form.Item>
        {needAuth && (
          <Form.Item name="authAppIds" label={D.auth.apps} extra={hint}>
            <Select mode="multiple" showSearch optionFilterProp="label" placeholder={D.auth.appsPlaceholder} options={appOptions} />
          </Form.Item>
        )}
        {needAuth && (
          <Form.Item name="authServiceAccounts" label={M.accounts} extra={canWrite ? M.accountHint : undefined}>
            <Select mode="tags" open={false} suffixIcon={null} maxCount={200} placeholder={M.accountPlaceholder} />
          </Form.Item>
        )}
        {canWrite && save.error}
        {canWrite && (
          <FormActions>
            <Button type="primary" htmlType="submit" loading={save.submitting}>{D.auth.save}</Button>
          </FormActions>
        )}
      </SettingsForm>
    </Flex>
  );
}

type DayMetrics = GatewayCallMetrics & { day: string };
/** 补齐的天数上限（约十年）：地址里手写了极早的起点时，只画有调用的日子。 */
const MAX_DAYS = 3660;

/**
 * 趋势只返回有调用的现场日期；从这次查询的起点（“全部时间”从第一天）到终点（没写终点就是读取时）逐日补 0，
 * 没调用的日子也占一格。日期在现场时区换算，和接口分组一致。
 */
function trendDays(m: GatewayRuleMonitor & { window: { from?: string; to?: string }; readAt: number }): DayMetrics[] {
  if (!zoneId(m.timezone)) return m.trend;
  const siteDay = (at: number) => (Number.isFinite(at) ? wallTime(at, m.timezone).slice(0, 10) : "");
  const first = m.window.from ? siteDay(Date.parse(m.window.from)) : m.trend[0]?.day;
  const last = siteDay(m.window.to ? Date.parse(m.window.to) : m.readAt);
  if (!first || !dateLabel.test(first) || !dateLabel.test(last) || first > last) return m.trend;
  const byDay = new Map(m.trend.map((d) => [d.day, d]));
  const days: DayMetrics[] = [];
  for (let day: string | undefined = first; day && day <= last; day = calendarDay(day, 1)) {
    if (days.length >= MAX_DAYS) return m.trend;
    days.push(byDay.get(day) ?? { day, callCount: 0, successCount: 0, failureCount: 0, elapsedCount: 0 });
  }
  return days;
}

function MonitorTab({ env, rule }: { env: string; rule: GatewayRule }) {
  const [params, setParams] = useSearchParams();
  const zone = useSiteTimezone();
  const range = { range: params.get("range") || undefined, from: params.get("from") || undefined, to: params.get("to") || undefined };
  const monitor = useGatewayRuleMonitor(env, rule.id, range, zone);
  const [asTable, setAsTable] = useState(false);
  const data = monitor.data;
  const days = useMemo(() => (data ? trendDays(data) : []), [data]);
  // 起止和快捷项一起写进地址：刷新、分享都还原同一个时段。
  const change = (v: { range?: string; from?: string; to?: string }) => setParams((prev) => {
    const next = new URLSearchParams(prev);
    for (const key of ["range", "from", "to"] as const) {
      const value = v[key];
      if (value) next.set(key, value);
      else next.delete(key);
    }
    return next;
  }, { replace: true });

  const noResult = data ? data.callCount - data.successCount - data.failureCount : 0;
  const x = days.map((d) => d.day);
  const toggle = <Button size="small" onClick={() => setAsTable((v) => !v)}>{asTable ? D.monitor.asChart : D.monitor.asTable}</Button>;

  return (
    <Flex vertical gap={24}>
      <Flex wrap align="center" justify="space-between" gap={12}>
        <TimeRangeFilter allowAll timezone={zone} range={range.range} from={range.from} to={range.to} onChange={change} />
        {data && <Hint>{D.monitor.zone(data.timezone)}</Hint>}
      </Flex>
      {monitor.error ? (
        <ErrorState error={monitor.error} onRetry={() => void monitor.refetch()} />
      ) : !data ? (
        <Skeleton active paragraph={{ rows: 4 }} />
      ) : (
        <>
          <StatRow bare>
            <StatTile label={D.monitor.callCount} value={formatNumber(data.callCount)} unit={D.monitor.unit}
              sub={noResult > 0 ? D.monitor.noResult(formatNumber(noResult)) : undefined} />
            <StatTile label={D.monitor.successCount} value={formatNumber(data.successCount)} unit={D.monitor.unit} />
            <StatTile label={D.monitor.failureCount} value={formatNumber(data.failureCount)} unit={D.monitor.unit} />
            {data.avgElapsedMs == null
              ? <StatTile label={D.monitor.avgElapsed} value={msg.common.empty} sub={D.monitor.noElapsed} />
              : <StatTile label={D.monitor.avgElapsed} value={formatNumber(Math.round(data.avgElapsedMs))} unit={D.monitor.ms}
                  sub={D.monitor.samples(formatNumber(data.elapsedCount))} />}
          </StatRow>
          <Flex vertical gap={12}>
            <SectionTitle extra={toggle}>{D.monitor.daily}</SectionTitle>
            <TimeSeries
              x={x}
              series={[
                { name: D.monitor.callCount, data: days.map((d) => d.callCount) },
                { name: D.monitor.failureCount, data: days.map((d) => d.failureCount), color: tokens["color-error"] },
              ]}
              kind="bar"
              unit={D.monitor.unit}
              ariaLabel={D.monitor.daily}
              asTable={asTable}
            />
          </Flex>
          <Flex vertical gap={12}>
            <SectionTitle>{D.monitor.dailyElapsed}</SectionTitle>
            <TimeSeries
              x={x}
              series={[{ name: D.monitor.avgElapsed, data: days.map((d) => (d.avgElapsedMs == null ? null : Math.round(d.avgElapsedMs))) }]}
              unit={D.monitor.ms}
              ariaLabel={D.monitor.dailyElapsed}
              asTable={asTable}
            />
          </Flex>
        </>
      )}
    </Flex>
  );
}

interface TestField {
  key: string;
  value: string;
  type: "string" | "number" | "boolean";
}

interface TestResult {
  status: number;
  /** 响应头 X-HiOPS-Call-ID；平台没有转发（鉴权、校验、限流、停用）时没有 */
  callId?: string;
  elapsed: number;
  body: string;
  json: boolean;
}

/** 正文是 JSON 时缩进显示，其他原样显示。 */
function responseView(text: string): Pick<TestResult, "body" | "json"> {
  if (!text.trim()) return { body: "", json: false };
  try {
    return { body: JSON.stringify(JSON.parse(text), null, 2), json: true };
  } catch {
    return { body: text, json: false };
  }
}

function TestTab({ env, rule, caller, canReadCalls, canWrite }: { env: string; rule: GatewayRule; caller?: string; canReadCalls: boolean; canWrite: boolean }) {
  const isGet = rule.method.toUpperCase() === "GET";
  const [fields, setFields] = useState<TestField[]>(() =>
    (rule.queryKeys ?? []).map((k) => ({ key: k, value: "", type: "string" })),
  );
  const [result, setResult] = useState<TestResult | null>(null);

  // 任何状态码都是一次完成的试调，原样显示；只有没收到响应才进 invoke.error。
  const invoke = useAction(
    async () => {
      setResult(null);
      const payload: Record<string, string | boolean | number | string[]> = Object.create(null);
      for (const f of fields) {
        const k = f.key.trim();
        if (!k) continue;
        let value: string | boolean | number = f.value;
        if (f.type === "number") {
          if (!f.value.trim() || !Number.isFinite(Number(f.value))) throw new Error(M.number);
          value = Number(f.value);
        } else if (f.type === "boolean") {
          if (!["true", "false", "1", "0"].includes(f.value)) throw new Error(M.boolean);
          value = f.value === "true" || f.value === "1";
        }
        if (isGet) {
          // 数组保留同名查询参数的顺序和空值，严格校验仍由网关执行。
          const prior = payload[k];
          if (Array.isArray(prior)) prior.push(String(value));
          else payload[k] = [String(value)];
        } else {
          if (k in payload) throw new Error(M.repeatBody);
          payload[k] = value;
        }
      }
      const start = performance.now();
      const res = await gatewayApi.invokeRule(env, rule.id, rule.method, payload);
      const elapsed = Math.round(performance.now() - start);
      setResult({ status: res.status, callId: res.headers.get(CALL_ID_HEADER) || undefined, elapsed, ...responseView(res.text) });
      return res.headers.has(CALL_ID_HEADER);
    },
    {
      errorToast: false,
      invalidate: recorded => recorded ? [[...gatewayKeys.rule(env, rule.id), "monitor"], [env, "gateway", "calls"]] : [],
    },
  );
  if (!isGet && rule.method.toUpperCase() !== "POST") return <Notice type="info">{M.unsupportedTest}</Notice>;
  if (!isGet && !canWrite) return <Notice type="info">{M.postDenied}</Notice>;
  const lost = isApiError(invoke.error) && invoke.error.status === 0;

  return (
    <Flex vertical gap={16}>
      {rule.needAuthorize && callerAccess(rule, caller) === "denied" && <Notice type="warning">{M.testDenied}</Notice>}
      <Flex vertical gap={4}>
        <SectionTitle>{D.test.paramsTitle}</SectionTitle>
        <Hint>{D.test.hint}{caller && <>{M.callerAs}<Mono>{caller}</Mono></>}</Hint>
      </Flex>
      <div>
        <Flex vertical gap={8}>
          {!!fields.length && <div className={s.kvRow} aria-hidden>
            <span>{D.test.fieldKey}</span><span>{D.test.fieldType}</span><span>{D.test.fieldValue}</span>
          </div>}
          {fields.map((f, idx) => (
            <div key={idx} className={s.kvRow}>
              <Input
                aria-label={D.test.fieldKey}
                value={f.key}
                placeholder={D.test.fieldKey}
                spellCheck={false}
                onChange={(e) => setFields((prev) => prev.map((it, i) => (i === idx ? { ...it, key: e.target.value } : it)))}
              />
              <Select
                aria-label={D.test.fieldType}
                value={f.type}
                options={Object.entries(D.test.fieldTypes).map(([value, label]) => ({ value, label }))}
                onChange={(v) => setFields((prev) => prev.map((it, i) => (i === idx ? { ...it, type: v as TestField["type"] } : it)))}
              />
              <Input
                aria-label={D.test.fieldValue}
                value={f.value}
                placeholder={D.test.fieldValue}
                spellCheck={false}
                onChange={(e) => setFields((prev) => prev.map((it, i) => (i === idx ? { ...it, value: e.target.value } : it)))}
              />
              <Button type="text" danger icon={<Trash2 size={14} aria-hidden />} onClick={() => setFields((prev) => prev.filter((_, i) => i !== idx))} aria-label={A.common.delete} />
            </div>
          ))}
          <div>
            <Button size="small" icon={<Plus size={14} aria-hidden />} onClick={() => setFields((prev) => [...prev, { key: "", value: "", type: "string" }])}>
              {D.test.addField}
            </Button>
          </div>
        </Flex>
        <FormActions>
          <Button type="primary" icon={<Play size={16} aria-hidden />} loading={invoke.isPending} onClick={() => invoke.mutate()}>
            {D.test.send}
          </Button>
        </FormActions>
      </div>

      {!!invoke.error && <Notice type="error" title={lost ? D.test.noResponse : undefined}>{errorText(invoke.error)}</Notice>}
      {result && (
        <Flex vertical gap={12}>
          <SectionTitle>{D.test.resultTitle}</SectionTitle>
          <DescriptionList
            columns={3}
            items={[
              { label: D.test.status, value: <Mono>{result.status}</Mono> },
              { label: D.test.elapsed, value: D.test.ms(result.elapsed) },
              {
                label: D.test.callId,
                value: !result.callId ? D.test.noCall
                  : canReadCalls ? <Link to={envHref(env, `api/calls/${encodeURIComponent(result.callId)}`)}><Mono>{result.callId}</Mono></Link>
                  : <CopyText value={result.callId} />,
              },
            ]}
          />
          {result.body
            ? <CodeViewer value={result.body} language={result.json ? "json" : "text"} ariaLabel={D.test.responseBody} minHeight={180} />
            : <Hint>{D.test.noBody}</Hint>}
        </Flex>
      )}
    </Flex>
  );
}
