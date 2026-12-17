// 接口列表（docs/design/页面设计.md 7.10，P2）：左栏按上游服务分组，右栏为接口规则表格；新建/编辑用 720 宽抽屉，全表单无 JSON 编辑（R1）。
import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { isApiError } from "@/lib/request/errors";
import { useSearchParams } from "react-router";
import { TagFilter } from "../tags/TagFilter";
import { labels, hasTag, tagInput, trimTag, validTag } from "../tags/value";
import { preserveGrants, useRuleWrite } from "../tags/save";
import T from "../tags/messages.json";
import { Button, Form, Input, InputNumber, Select, Switch, Tag, Flex, Row, Col } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { useMe, useNavigation } from "@/lib/auth";
import { BatchTable } from "../batch/BatchTable";
import { readRules, session, useRuleList, type Session } from "../batch/session";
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
import { type Column, ForbiddenState, FormDrawer, Mono, NameLink, Notice, PageLoading, RowActions, SectionTitle, SideList, SplitPanel, StatusDot, Time, TIME_WIDTH, useConfirm } from "@/foundation";

const A = msg.api;
const R = A.rules;
const METHODS = ["GET", "POST", "PUT", "DELETE", "PATCH", "HEAD"] as const;
const ALL_GROUP = "__all__";
const UNGROUPED = "__none__";

export function ApiListPage() {
  const env = useRequiredEnvId();
  const me = useMe(), nav = useNavigation(env);
  const access = session(env, me.data, nav.data);
  if (me.isFetching || nav.isFetching) return <PageLoading />;
  if (!access || me.error || nav.error) return <ForbiddenState description={L.revoked} />;
  return <Rules key={access.key} access={access} />;
}

function Rules({ access }: { access: Session }) {
  const { env, write: canWrite } = access;
  const [revoked, revoke] = useState(false);
  const { env: envObj } = useCurrentEnvironment();
  const isProd = normalizeEnvClass(envObj?.class) === "production";
  const confirm = useConfirm();
  const list = useListState({ filterKeys: ["method", "group", "appId", "tag"] });
  const rules = useRuleList(access);
  const upstreams = useGatewayUpstreams(env);
  const [drawer, setDrawer] = useState<{ rule?: GatewayRule } | null>(null);

  const all = useMemo(() => rules.error ? [] : rules.data?.items ?? [], [rules.data, rules.error]);
  const [params] = useSearchParams();
  const tags = useMemo(() => [...new Set(all.flatMap(row => labels(row.tags)))].sort(), [all]);
  const filters = { tag: list.filters.tag, appId: list.filters.appId, method: list.filters.method, q: list.q };
  const valid = params.getAll("tag").length === 1 && validTag(filters.tag);
  const badTag = params.has("tag") && !valid;
  const filtered = useQuery({
    queryKey: [env, "gateway", "tagged", access.key, filters, rules.dataUpdatedAt],
    queryFn: ({ signal }) => readRules(access, signal, filters),
    enabled: valid && rules.isSuccess && !rules.isFetching,
    gcTime: 0, retry: false, refetchOnWindowFocus: false,
  });
  const query = list.filters.tag && valid && rules.isSuccess && !rules.isFetching ? filtered : rules;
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
    if (badTag || rules.error || filtered.error && list.filters.tag) return [];
    const visible = list.filters.tag ? filtered.data?.items ?? [] : all;
    return visible.filter((r) => {
      const grp = r.upstreamAlias || r.service || UNGROUPED;
      if (selectedGroup !== ALL_GROUP && grp !== selectedGroup) return false;
      if (list.filters.appId && r.appId !== list.filters.appId) return false;
      if (m && r.method.toUpperCase() !== m) return false;
      if (list.filters.tag) return hasTag(r.tags, trimTag(list.filters.tag));
      if (!q) return true;
      return r.name.toLowerCase().includes(q)
        || (r.path ?? "").toLowerCase().includes(q)
        || (r.routerUrl ?? "").toLowerCase().includes(q)
        || (r.upstreamAlias ?? r.service ?? "").toLowerCase().includes(q);
    });
  }, [all, selectedGroup, list.filters, list.q, badTag, rules.error, filtered.error, filtered.data]);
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
      width: 168,
      render: (_, r) => <NameLink to={envHref(env, `api/apis/${encodeURIComponent(r.id)}/overview`)}>{r.name}</NameLink>,
    },
    { key: "app", title: R.form.app, width: 116, defaultHidden: true, render: (_, r) => <Mono>{r.appId || msg.common.empty}</Mono> },
    { key: "tags", title: T.tags, width: 140, defaultHidden: true,
      render: (_, r) => r.tags?.length ? <span title={r.tags.join(msg.common.listSep)}>{r.tags.join(msg.common.listSep)}</span> : msg.common.empty },
    { key: "method", title: R.cols.method, width: 80, render: (_, r) => <Tag variant="outlined"><Mono>{r.method}</Mono></Tag> },
    { key: "path", title: R.cols.path, width: 180, render: (_, r) => <Mono>{(r.path || r.targetUrl?.replace(/^https?:\/\/[^/]+/i, ""))?.split(/[?#]/)[0] || msg.common.empty}</Mono> },
    {
      key: "upstream",
      title: R.cols.upstream,
      width: 140,
      defaultHidden: true,
      render: (_, r) => {
        const alias = r.upstreamAlias || r.service;
        return alias ? (upstreamMap.get(alias) ?? alias) : (r.routerUrl || msg.common.empty);
      },
    },
    {
      key: "limit",
      title: R.cols.limit,
      width: 112,
      defaultHidden: true,
      render: (_, r) => (r.isLimit ? R.limitText(r.perMinute) : <span className={s.muted}>{R.limitOff}</span>),
    },
    {
      key: "auth",
      title: R.cols.auth,
      width: 96,
      defaultHidden: true,
      render: (_, r) => (r.needAuthorize ? <Tag>{R.authRequired}</Tag> : <Tag variant="outlined">{R.authOpen}</Tag>),
    },
    {
      key: "status",
      title: R.cols.status,
      width: 88,
      render: (_, r) => <StatusDot tone={r.enabled ? "success" : "neutral"}>{r.enabled ? A.common.enabled : A.common.disabled}</StatusDot>,
    },
    { key: "updatedAt", title: R.cols.updatedAt, width: TIME_WIDTH, defaultHidden: true, render: (_, r) => <Time value={r.updatedAt} /> },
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

  if (revoked || [rules.error, filtered.error].some(error => isApiError(error) && [401, 403, 404].includes(error.status)))
    return <ForbiddenState description={L.revoked} />;
  return (
    <>
      <SplitPanel
        side={<SideList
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
        />}
      >
        <BatchTable
          toolbar={{
            search: { value: list.q, width: 180, onChange: list.setQ, placeholder: R.search },
            filters: [{
              key: "appId", width: 120, label: R.form.app, value: list.filters.appId,
              onChange: v => list.setFilter("appId", v),
              options: apps.map(id => ({ value: id, label: id })),
            }],
            moreFilters: <TagFilter list={list} tags={tags} methods={METHODS} />,
            filtered: list.filtered || badTag,
            onReset: list.reset,
            onRefresh: () => void rules.refetch(),
            refreshing: query.isFetching,
            actions: canWrite && (
              <Button type="primary" icon={<Plus size={16} aria-hidden />} onClick={() => setDrawer({})}>{R.create}</Button>
            ),
          }}
          id="api.rules"
          variant="bare"
          key={JSON.stringify([list.q, list.filters, badTag, query.errorUpdatedAt, rules.isFetching])}
          access={access}
          revoke={() => revoke(true)}
          matches={rows}
          columns={columns}
          rowKey={(r) => r.id}
          data={query.data && !query.error && !rules.isFetching ? paged : undefined}
          query={query}
          total={rows.length}
          page={page}
          pageSize={list.pageSize}
          onPageChange={(p, ps) => list.setPage(p, ps)}
          empty={{
            title: R.emptyTitle,
            description: R.emptyDesc,
            action: canWrite ? <Button type="primary" onClick={() => setDrawer({})}>{R.create}</Button> : undefined,
          }}
          noMatch={(list.filtered || badTag) && { title: badTag ? T.badFilter : R.noMatch, onClear: list.reset }}
          ariaLabel={msg.shell.nav["api.apis"]}
        />
      </SplitPanel>
      {canWrite && drawer && (
        <RuleDrawer key={drawer.rule?.id} access={access} revoke={() => revoke(true)} rule={drawer.rule} onClose={() => setDrawer(null)} />
      )}
    </>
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
  tags?: string[];
  queryKeys?: string[];
  strictQueryKeys: boolean;
  parameters?: GatewayParameter[];
  isLimit: boolean;
  perMinute: number;
  perHour: number;
  perDay: number;
  needAuthorize: boolean;
}

function RuleDrawer({ access, rule, onClose, revoke }: {
  access: Session; rule?: GatewayRule; onClose: () => void; revoke: () => void;
}) {
  const env = access.env;
  const { write, uncertain } = useRuleWrite(access, revoke, rule);
  const [form] = Form.useForm<RuleFormValues>();
  const upstreams = useGatewayUpstreams(env);
  const routers = useGatewayRouters(env);
  const apps = useGatewayApps(env);
  const isLimit = Form.useWatch("isLimit", form);
  const editing = !!rule;

  const save = useGatewaySave(form,
    (v: RuleFormValues) => {
      const body: GatewayRuleInput = {
        ...preserveGrants(rule),
        ...tagInput(rule?.tags, v.tags),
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
      return write(body);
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
      readOnly={uncertain}
      dirty={!uncertain && save.dirty}
      submitText={editing ? A.common.save : A.common.create}
    >
      <Form
        {...save.formProps}
        disabled={uncertain || save.submitting}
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
          tags: labels(rule?.tags),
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
        <Flex vertical gap={20}>
          <Flex vertical gap={8}>
            <SectionTitle>{R.form.secBasic}</SectionTitle>
            {!upstreams.isLoading && upstreamList.length === 0 && (
              <Notice type="warning">{R.form.upstreamEmptyHint}</Notice>
            )}
            <Row gutter={[24, 16]}>
              <Col xs={24} lg={12}><Form.Item name="name" label={R.form.name} rules={[{ required: true, whitespace: true, message: R.form.nameRequired }]}>
                <Input maxLength={150} autoFocus={!editing} />
              </Form.Item></Col>
              <Col xs={24} lg={12}><Form.Item name="appId" label={R.form.app}>
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  placeholder={R.form.appPlaceholder}
                  options={(apps.data?.applications ?? []).map((a) => ({ value: a.slug, label: a.name || a.slug }))}
                />
              </Form.Item></Col>
              <Col xs={24} lg={12}><Form.Item name="service" label={R.form.upstream} dependencies={["routerId"]}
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
              </Form.Item></Col>
              <Col xs={24} lg={12}><Form.Item name="routerId" label={R.form.router}>
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  loading={routers.isLoading}
                  placeholder={R.form.routerPlaceholder}
                  options={(routers.data?.items ?? []).map((rt) => ({ value: rt.id, label: rt.name }))}
                />
              </Form.Item></Col>
              <Col xs={24} lg={12}><Form.Item name="method" label={R.form.method} rules={[{ required: true }]}>
                <Select options={METHODS.map((m) => ({ value: m, label: m }))} />
              </Form.Item></Col>
              <Col xs={24} lg={12}><Form.Item name="path" label={R.form.path} rules={[{ required: true, whitespace: true, message: R.form.pathRequired }]}>
                <Input placeholder={R.form.pathPlaceholder} maxLength={256} spellCheck={false} />
              </Form.Item></Col>
            </Row>
            <Form.Item name="tags" label={T.tags} extra={T.hint}
              normalize={(v: string[]) => v.every(validTag) ? labels(v) : v}
              rules={[{ validator: (_, v: string[]) => Array.isArray(v) && v.every(validTag)
                ? Promise.resolve() : Promise.reject(new Error(T.invalid)) }]}>
              <Select mode="tags" open={false} allowClear placeholder={T.add} />
            </Form.Item>
            <Form.Item name="enabled" label={R.form.enabled} valuePropName="checked">
              <Switch />
            </Form.Item>
            <Form.Item name="description" label={R.form.description}>
              <Input.TextArea autoSize={{ minRows: 2, maxRows: 4 }} maxLength={512} />
            </Form.Item>
          </Flex>

          <Flex vertical gap={8}>
            <SectionTitle>{R.form.secParams}</SectionTitle>
            <Form.Item name="queryKeys" label={R.form.queryKeys}>
              <Select mode="tags" tokenSeparators={[","]} placeholder={R.form.queryKeysPlaceholder} maxCount={32} />
            </Form.Item>
            <Form.Item name="strictQueryKeys" label={R.form.strictQuery} valuePropName="checked">
              <Switch />
            </Form.Item>
            <Form.List name="parameters">
              {(fields, { add, remove: removeRow }, { errors }) => (
                <Flex vertical gap={8}>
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
                </Flex>
              )}
            </Form.List>
          </Flex>

          <Flex vertical gap={8}>
            <SectionTitle>{R.form.secLimit}</SectionTitle>
            <Form.Item name="isLimit" label={R.form.isLimit} valuePropName="checked">
              <Switch />
            </Form.Item>
            {isLimit !== false && (
              <Row gutter={[24, 16]}>
                <Col xs={24} lg={8}><Form.Item name="perMinute" label={R.form.perMinute} rules={[{ required: true }]}>
                  <InputNumber controls={false} min={1} max={6000} style={{ width: "100%" }} />
                </Form.Item></Col>
                <Col xs={24} lg={8}><Form.Item name="perHour" label={R.form.perHour}>
                  <InputNumber controls={false} min={0} max={360000} style={{ width: "100%" }} />
                </Form.Item></Col>
                <Col xs={24} lg={8}><Form.Item name="perDay" label={R.form.perDay}>
                  <InputNumber controls={false} min={0} max={8640000} style={{ width: "100%" }} />
                </Form.Item></Col>
              </Row>
            )}
          </Flex>

          <Flex vertical gap={8}>
            <SectionTitle>{R.form.secAuth}</SectionTitle>
            <Form.Item name="needAuthorize" label={R.form.needAuthorize} valuePropName="checked">
              <Switch />
            </Form.Item>
          </Flex>
        </Flex>
      </Form>
    </FormDrawer>
  );
}
