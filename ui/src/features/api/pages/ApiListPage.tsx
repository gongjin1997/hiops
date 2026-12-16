// 接口列表（DESIGN.md 7.10，P2）：左栏按上游服务分组，右栏为接口规则表格；新建/编辑用 720 宽抽屉，全表单无 JSON 编辑（R1）。
import { useMemo, useState } from "react";
import { Button, Form, Input, InputNumber, Select, Skeleton, Switch } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Pane, SplitCard } from "@/components/Card/Card";
import { SideList } from "@/components/SideList/SideList";
import { NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { Grid, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useMe, useNavigation } from "@/lib/auth";
import { ForbiddenState } from "@/components/States/States";
import { BatchTable } from "../batch/BatchTable";
import { session, useRuleList, type Session } from "../batch/session";
import L from "../batch/messages.json";
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { queryTags, ruleRows } from "../gatewayFields";
import M from "../gatewayMessages.json";
import { useGatewaySave } from "../useGatewaySave";
import {
  gatewayApi,
  gatewayKeys,
  useGatewayApps,
  useGatewayRouters,
  useGatewayUpstreams,
  type GatewayParameter,
  type GatewayRule,
  type GatewayRuleInput,
} from "../api";
import s from "../api.module.css";

const A = msg.api;
const R = A.rules;
const METHODS = ["GET", "POST", "PUT", "DELETE", "PATCH", "HEAD"] as const;
const ALL_GROUP = "__all__";
const UNGROUPED = "__none__";

export function ApiListPage() {
  const env = useRequiredEnvId();
  const me = useMe(), nav = useNavigation(env);
  const access = session(env, me.data, nav.data);
  if (me.isFetching || nav.isFetching) return <Skeleton active />;
  if (!access || me.error || nav.error) return <ForbiddenState description={L.revoked} />;
  return <Rules key={access.key} access={access} />;
}

function Rules({ access }: { access: Session }) {
  const { env, write: canWrite } = access;
  const [revoked, revoke] = useState(false);
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const confirm = useConfirm();
  const list = useListState({ filterKeys: ["method", "group", "appId"] });
  const rules = useRuleList(access);
  const upstreams = useGatewayUpstreams(env);
  const [drawer, setDrawer] = useState<{ rule?: GatewayRule } | null>(null);

  const all = useMemo(() => rules.error ? [] : rules.data?.items ?? [], [rules.data, rules.error]);
  const apps = [...new Set(all.map(row => row.appId).filter((id): id is string => !!id))].sort();
  const upstreamMap = useMemo(() => {
    const m = new Map<string, string>();
    for (const u of upstreams.data?.items ?? []) m.set(u.alias, u.name || u.alias);
    return m;
  }, [upstreams.data]);

  const selectedGroup = list.filters.group || ALL_GROUP;

  const groupEntries = useMemo(() => {
    const counts = new Map<string, number>();
    for (const r of all) {
      const k = r.upstreamAlias || r.service || UNGROUPED;
      counts.set(k, (counts.get(k) ?? 0) + 1);
    }
    return [...counts.entries()].sort(([a], [b]) => a.localeCompare(b));
  }, [all]);

  const rows = useMemo(() => {
    const q = list.q.toLowerCase();
    const m = list.filters.method;
    return all.filter((r) => {
      const grp = r.upstreamAlias || r.service || UNGROUPED;
      if (selectedGroup !== ALL_GROUP && grp !== selectedGroup) return false;
      if (list.filters.appId && r.appId !== list.filters.appId) return false;
      if (m && r.method.toUpperCase() !== m) return false;
      if (!q) return true;
      return r.name.toLowerCase().includes(q)
        || (r.path ?? "").toLowerCase().includes(q)
        || (r.routerUrl ?? "").toLowerCase().includes(q)
        || (r.upstreamAlias ?? r.service ?? "").toLowerCase().includes(q);
    });
  }, [all, selectedGroup, list.filters.method, list.filters.appId, list.q]);
  const page = Math.min(list.page, Math.max(1, Math.ceil(rows.length / list.pageSize)));
  const paged = rows.slice((page - 1) * list.pageSize, page * list.pageSize);

  const remove = useAction((id: string) => gatewayApi.deleteRule(env, id), {
    success: R.deleted,
    invalidate: [gatewayKeys.rules(env)],
    errorToast: false,
  });

  const columns: Column<GatewayRule>[] = [
    {
      key: "name",
      title: R.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `api/apis/${encodeURIComponent(r.id)}/overview`)}>{r.name}</NameLink>,
    },
    { key: "app", title: R.form.app, width: 116, render: (_, r) => <Mono>{r.appId || msg.common.empty}</Mono> },
    { key: "method", title: R.cols.method, width: 88, render: (_, r) => <Tag outline><Mono>{r.method}</Mono></Tag> },
    { key: "path", title: R.cols.path, render: (_, r) => <Mono>{(r.path || r.targetUrl?.replace(/^https?:\/\/[^/]+/i, ""))?.split(/[?#]/)[0] || msg.common.empty}</Mono> },
    {
      key: "upstream",
      title: R.cols.upstream,
      render: (_, r) => {
        const alias = r.upstreamAlias || r.service;
        return alias ? (upstreamMap.get(alias) ?? alias) : (r.routerUrl || msg.common.empty);
      },
    },
    {
      key: "limit",
      title: R.cols.limit,
      width: 112,
      render: (_, r) => (r.isLimit ? R.limitText(r.perMinute) : <span className={s.muted}>{R.limitOff}</span>),
    },
    {
      key: "auth", priority: 1,
      title: R.cols.auth,
      width: 96,
      render: (_, r) => (r.needAuthorize ? <Tag>{R.authRequired}</Tag> : <Tag outline>{R.authOpen}</Tag>),
    },
    {
      key: "status",
      title: R.cols.status,
      width: 96,
      render: (_, r) => <StatusDot tone={r.enabled ? "success" : "neutral"}>{r.enabled ? A.common.enabled : A.common.disabled}</StatusDot>,
    },
    { key: "updatedAt", title: R.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    ...(canWrite
      ? [{
        key: "ops",
        title: R.cols.actions,
        width: 120,
        render: (_: unknown, r: GatewayRule) => (
          <RowActions
            actions={[
              { key: "edit", label: A.common.edit, onClick: () => setDrawer({ rule: r }) },
              {
                key: "delete",
                label: A.common.delete,
                danger: true,
                onClick: () => void confirm({
                  title: R.deleteTitle(r.name),
                  content: R.deleteBody,
                  okText: A.common.delete,
                  danger: true,
                  typeToConfirm: isProd ? r.name : undefined,
                  onOk: () => remove.mutateAsync(r.id),
                }),
              },
            ]}
          />
        ),
      }]
      : []),
  ];

  if (revoked) return <ForbiddenState description={L.revoked} />;
  return (
    <SplitCard>
      <Pane width="side">
        <SideList
          label={R.groupsLabel}
          groups={[{
            label: R.groupsLabel,
            items: [
              { key: ALL_GROUP, label: R.allGroups, count: all.length },
              ...groupEntries.map(([key, count]) => ({ key, label: key === UNGROUPED ? R.ungrouped : (upstreamMap.get(key) ?? key), count })),
            ],
          }]}
          selected={selectedGroup}
          onSelect={(k) => list.setFilter("group", k === ALL_GROUP ? undefined : k)}
        />
      </Pane>

      <Pane>
        <Toolbar
          search={{ value: list.q, onChange: list.setQ, placeholder: R.search }}
          filters={[{
            key: "appId", label: R.form.app, value: list.filters.appId,
            onChange: v => list.setFilter("appId", v),
            options: apps.map(id => ({ value: id, label: id })),
          }, {
            key: "method",
            label: R.method,
            value: list.filters.method,
            onChange: (v) => list.setFilter("method", v),
            options: METHODS.map((m) => ({ value: m, label: m })),
          }]}
          filtered={list.filtered}
          onReset={list.reset}
          updatedAt={rules.dataUpdatedAt}
          onRefresh={() => void rules.refetch()}
          refreshing={rules.isFetching}
          actions={canWrite && (
            <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({})}>{R.create}</Button>
          )}
        />
        <BatchTable
          key={JSON.stringify([list.q, list.filters, rules.errorUpdatedAt, rules.isFetching])}
          access={access}
          revoke={() => revoke(true)}
          matches={rows}
          columns={columns}
          rowKey={(r) => r.id}
          data={rules.data && !rules.error ? paged : undefined}
          query={rules}
          total={rows.length}
          page={page}
          pageSize={list.pageSize}
          onPageChange={(p, ps) => list.setPage(p, ps)}
          empty={{
            title: R.emptyTitle,
            description: R.emptyDesc,
            action: canWrite ? <Button type="primary" onClick={() => setDrawer({})}>{R.create}</Button> : undefined,
          }}
          noMatch={list.filtered && { title: R.noMatch, onClear: list.reset }}
          ariaLabel={msg.shell.nav["api.apis"]}
        />
      </Pane>

      {canWrite && drawer && (
        <RuleDrawer key={drawer.rule?.id} env={env} rule={drawer.rule} onClose={() => setDrawer(null)} />
      )}
    </SplitCard>
  );
}

interface RuleFormValues {
  name: string;
  appId?: string;
  service?: string;
  routerId?: string;
  method: string;
  path?: string;
  enabled: boolean;
  description?: string;
  queryKeys?: string[];
  strictQueryKeys: boolean;
  parameters?: GatewayParameter[];
  isLimit: boolean;
  perMinute: number;
  perHour: number;
  perDay: number;
  needAuthorize: boolean;
}

function RuleDrawer({ env, rule, onClose }: { env: string; rule?: GatewayRule; onClose: () => void }) {
  const [form] = Form.useForm<RuleFormValues>();
  const upstreams = useGatewayUpstreams(env);
  const routers = useGatewayRouters(env);
  const apps = useGatewayApps(env);
  const isLimit = Form.useWatch("isLimit", form);
  const editing = !!rule;

  const save = useGatewaySave(form,
    (v: RuleFormValues) => {
      const body: GatewayRuleInput = {
        name: v.name.trim(),
        appId: v.appId ?? "",
        service: v.service ?? "",
        routerId: v.routerId ?? "",
        method: v.method,
        path: (v.path ?? "").trim(),
        queryKeys: queryTags(v.queryKeys).map(({ key }) => key),
        strictQueryKeys: v.strictQueryKeys,
        parameters: ruleRows(v.parameters).map(({ row: p }) => ({
          type: p.type || "query",
          source: p.source?.trim(),
          target: p.target?.trim(),
          value: p.value?.trim(),
        })),
        description: (v.description ?? "").trim(),
        isLimit: v.isLimit,
        perMinute: v.perMinute ?? 1000,
        perHour: v.perHour ?? 6000,
        perDay: v.perDay ?? 10000,
        needAuthorize: v.needAuthorize,
        enabled: v.enabled,
        default: rule?.default ?? false,
        revision: rule?.revision,
      };
      return rule ? gatewayApi.updateRule(env, rule.id, body) : gatewayApi.createRule(env, body);
    },
    {
      success: editing ? R.saved : R.created,
      invalidate: [gatewayKeys.rules(env), ...(rule ? [gatewayKeys.rule(env, rule.id)] : [])],
      onClose,
    },
  );

  const upstreamList = upstreams.data?.items ?? [];

  return (
    <FormDrawer
      open
      size={720}
      title={rule ? R.edit(rule.name) : R.create}
      {...save.drawerProps}
      submitText={editing ? A.common.save : A.common.create}
    >
      <Form
        {...save.formProps}
        layout="vertical"
        initialValues={{
          name: rule?.name ?? "",
          appId: rule?.appId || undefined,
          service: rule?.upstreamAlias || rule?.service || undefined,
          routerId: rule?.routerId || undefined,
          method: rule?.method ?? "GET",
          path: rule?.path ?? "/",
          enabled: rule?.enabled ?? true,
          description: rule?.description ?? "",
          queryKeys: rule?.queryKeys ?? [],
          strictQueryKeys: rule?.strictQueryKeys ?? false,
          parameters: (rule?.parameters ?? []).map(p => ({ ...p, type: p?.type ?? "query" })),
          isLimit: rule?.isLimit ?? true,
          perMinute: rule?.perMinute ?? 1000,
          perHour: rule?.perHour ?? 6000,
          perDay: rule?.perDay ?? 10000,
          needAuthorize: rule?.needAuthorize ?? false,
        }}
      >
        <VStack gap={20}>
          <VStack gap={8}>
            <SectionTitle>{R.form.secBasic}</SectionTitle>
            {!upstreams.isLoading && upstreamList.length === 0 && (
              <Notice type="warning">{R.form.upstreamEmptyHint}</Notice>
            )}
            <Grid cols={2}>
              <Form.Item name="name" label={R.form.name} rules={[{ required: true, whitespace: true, message: R.form.nameRequired }]}>
                <Input maxLength={150} autoFocus={!editing} />
              </Form.Item>
              <Form.Item name="appId" label={R.form.app}>
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  placeholder={R.form.appPlaceholder}
                  options={(apps.data?.applications ?? []).map((a) => ({ value: a.slug, label: a.name || a.slug }))}
                />
              </Form.Item>
              <Form.Item name="service" label={R.form.upstream} dependencies={["routerId"]}
                rules={[({ getFieldValue }) => ({
                  validator: (_, value) => value || getFieldValue("routerId")
                    ? Promise.resolve() : Promise.reject(new Error(R.form.needUpstreamOrRouter)),
                })]}>
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  loading={upstreams.isLoading}
                  placeholder={R.form.upstreamPlaceholder}
                  options={upstreamList.map((u) => ({ value: u.alias, label: u.name || u.alias }))}
                />
              </Form.Item>
              <Form.Item name="routerId" label={R.form.router}>
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  loading={routers.isLoading}
                  placeholder={R.form.routerPlaceholder}
                  options={(routers.data?.items ?? []).map((rt) => ({ value: rt.id, label: rt.name }))}
                />
              </Form.Item>
              <Form.Item name="method" label={R.form.method} rules={[{ required: true }]}>
                <Select options={METHODS.map((m) => ({ value: m, label: m }))} />
              </Form.Item>
              <Form.Item name="path" label={R.form.path} rules={[{ required: true, whitespace: true, message: R.form.pathRequired }]}>
                <Input placeholder={R.form.pathPlaceholder} maxLength={256} spellCheck={false} />
              </Form.Item>
            </Grid>
            <Form.Item name="enabled" label={R.form.enabled} valuePropName="checked">
              <Switch />
            </Form.Item>
            <Form.Item name="description" label={R.form.description}>
              <Input.TextArea autoSize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
            </Form.Item>
          </VStack>

          <VStack gap={8}>
            <SectionTitle>{R.form.secParams}</SectionTitle>
            <Form.Item name="queryKeys" label={R.form.queryKeys}>
              <Select mode="tags" tokenSeparators={[","]} placeholder={R.form.queryKeysPlaceholder} maxCount={32} />
            </Form.Item>
            <Form.Item name="strictQueryKeys" label={R.form.strictQuery} valuePropName="checked">
              <Switch />
            </Form.Item>
            <Form.List name="parameters">
              {(fields, { add, remove: removeRow }, { errors }) => (
                <VStack gap={8}>
                  {fields.map(({ key, name }) => (
                    <div key={key} className={s.paramRow} role="group" aria-label={M.row.replace("{n}", String(name + 1))}>
                      <Form.Item name={[name, "type"]} label={R.form.paramType}>
                        <Select options={Object.entries(R.form.paramTypes).map(([value, label]) => ({ value, label }))} />
                      </Form.Item>
                      <Form.Item name={[name, "source"]} label={R.form.paramSource}>
                        <Input spellCheck={false} />
                      </Form.Item>
                      <Form.Item name={[name, "target"]} label={R.form.paramTarget}>
                        <Input spellCheck={false} />
                      </Form.Item>
                      <Button type="text" danger icon={<Trash2 size={14} aria-hidden />} onClick={() => removeRow(name)} aria-label={M.remove.replace("{n}", String(name + 1))} />
                    </div>
                  ))}
                  <div>
                    <Button size="small" aria-invalid={!!errors.length} aria-describedby={errors.length ? "mapping-errors" : undefined}
                      icon={<Plus size={14} aria-hidden />} onClick={() => add({ type: "query", source: "", target: "" })}>
                      {R.form.addParam}
                    </Button>
                    {!!errors.length && <div id="mapping-errors" role="alert" className={s.listError}>{errors}</div>}
                  </div>
                </VStack>
              )}
            </Form.List>
          </VStack>

          <VStack gap={8}>
            <SectionTitle>{R.form.secLimit}</SectionTitle>
            <Form.Item name="isLimit" label={R.form.isLimit} valuePropName="checked">
              <Switch />
            </Form.Item>
            {isLimit !== false && (
              <Grid cols={3}>
                <Form.Item name="perMinute" label={R.form.perMinute} rules={[{ required: true }]}>
                  <InputNumber min={1} max={6000} style={{ width: "100%" }} />
                </Form.Item>
                <Form.Item name="perHour" label={R.form.perHour}>
                  <InputNumber min={0} max={360000} style={{ width: "100%" }} />
                </Form.Item>
                <Form.Item name="perDay" label={R.form.perDay}>
                  <InputNumber min={0} max={8640000} style={{ width: "100%" }} />
                </Form.Item>
              </Grid>
            )}
          </VStack>

          <VStack gap={8}>
            <SectionTitle>{R.form.secAuth}</SectionTitle>
            <Form.Item name="needAuthorize" label={R.form.needAuthorize} valuePropName="checked">
              <Switch />
            </Form.Item>
          </VStack>
        </VStack>
      </Form>
    </FormDrawer>
  );
}
