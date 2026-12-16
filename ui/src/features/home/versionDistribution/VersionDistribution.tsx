import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { Link } from "react-router";
import { Skeleton } from "antd";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Card, Stack } from "@/components/Card/Card";
import { DataTable, type Column, type QueryLike } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { ErrorState, ForbiddenState } from "@/components/States/States";
import { Tag } from "@/components/Status/Status";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { msg } from "@/i18n";
import { authApi, useMe, useNavigation } from "@/lib/auth";
import { envHref, useEnvironments, useRequiredEnvId, type Environment } from "@/lib/env";
import { api } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { homeKeys, useHomeBusiness } from "../api";
import { count, distribution, permitsMetrics, type Report, type Row } from "./distribution";
import L from "./messages.json";

const M = msg.monitor.metrics;
const titles = M.versionCols;
const columns: Column<Row>[] = [
  { key: "environment", title: L.env, dataIndex: "environment", width: 156 },
  { key: "product", title: titles.product, priority: 1, width: 148, render: (_, r) => r.product ?? L.unknown },
  { key: "service", title: titles.service, priority: 1, render: (_, r) => r.serviceName ?? L.unknown },
  { key: "version", title: titles.version, priority: 1, width: 148, render: (_, r) => <Mono>{r.version ?? L.unknown}</Mono> },
  {
    key: "kind", title: titles.kind, priority: 1, width: 108,
    render: (_, { targetKind }) => targetKind
      ? <Tag outline>{Object.hasOwn(M.targetKinds, targetKind) ? M.targetKinds[targetKind] : targetKind}</Tag>
      : L.unknown,
  },
  { key: "instances", title: titles.instances, priority: 1, width: 96, align: "right", render: (_, r) => count(r.instanceCount) },
  { key: "replicas", title: titles.replicas, priority: 1, width: 96, align: "right", render: (_, r) => count(r.totalReplicas) },
];

// 只在用户选中某个目标环境时核对详情权限。平台汇总权限不能代替目标环境权限。
function MetricsLink({ target, current, actor }: { target: string; current: string; actor: string }) {
  const here = useNavigation(current);
  const other = useQuery({
    queryKey: ["home", "version-detail-access", actor, target],
    queryFn: () => authApi.navigation(target),
    enabled: target !== current, retry: false, gcTime: 0,
  });
  const check = target === current ? here : other;
  if (check.isFetching) return <span>{msg.common.loading}</span>;
  if (check.error) return <span>{L.invalid}</span>;
  return permitsMetrics(check.data, target)
    ? <Link to={envHref(target, "monitor/metrics")}>{L.detail}</Link>
    : <span>{L.noAccess}</span>;
}

type Context = { env: string; envs: Environment[]; actor: string };
type Result = QueryLike & { data?: Report; dataUpdatedAt: number };

function VersionTable({ env, envs, actor, query, across }: Context & { query: Result; across: boolean }) {
  const [filter, setFilter] = useState<string>();
  const [search, setSearch] = useState("");
  const view = query.error ? undefined : distribution(query.data, envs, across ? undefined : env);
  const selected = across ? envs.find(e => e.id === filter)?.id : env;
  const term = search.trim().toLowerCase();
  const rows = view?.rows.filter(r => (!selected || selected === r.envId) && (!term ||
    [r.product, r.serviceName, r.version].some(value => value?.toLowerCase().includes(term))));
  const reset = () => { setSearch(""); setFilter(undefined); };
  if (query.error || (!query.isLoading && !view)) {
    if (isApiError(query.error) && query.error.status === 403) return <ForbiddenState />;
    return <ErrorState error={new Error(L.unavailable)} onRetry={() => void query.refetch()} />;
  }
  return <>
    <Toolbar
      search={{ value: search, onChange: setSearch, placeholder: L.search }}
      filters={across ? [{ key: "env", label: L.env, value: selected, onChange: setFilter, options: envs.map(e => ({ value: e.id, label: e.name })) }] : []}
      filtered={!!term || !!filter} onReset={reset} updatedAt={query.dataUpdatedAt}
      onRefresh={() => void query.refetch()} refreshing={query.isFetching}
      actions={selected ? <MetricsLink key={selected} target={selected} current={env} actor={actor} /> : <span>{L.choose}</span>}
    />
    {view?.hidden && <Notice type="warning">{L.mismatch}</Notice>}
    <DataTable ariaLabel={L.title} columns={columns} query={query} data={rows}
      rowKey={r => JSON.stringify([r.envId, r.product, r.serviceName, r.version, r.targetKind])}
      empty={{ title: view?.hidden && !view.rows.length ? L.unavailable : L.empty }}
      noMatch={term || (selected && across) ? { title: L.match, onClear: reset } : undefined} />
  </>;
}

interface Props extends Context {
  id: string;
  local: boolean;
  platform: boolean;
  children: ReactNode;
}

function HomeViews({ env, envs, actor, id, local, platform, children }: Props) {
  const [tab, setTab] = useState("overview");
  // 与“待我处理”共用本环境的一次读取，切页签时保留同一个观察者。
  const current = useHomeBusiness(env, local, id);
  const system = useQuery({
    queryKey: ["home", "version-distribution", env, actor],
    queryFn: ({ signal }) => api.get<Report>("/system/metrics/business", { signal }),
    enabled: platform && tab === "platform", retry: false, gcTime: 0, staleTime: 20_000,
  });
  const items = [{ key: "overview", label: L.overview }];
  if (local) items.push({ key: "local", label: L.local });
  if (platform) items.push({ key: "platform", label: L.platform });
  return <Stack>
    <Card><LocalTabs label={L.tabs} items={items} active={tab} onChange={setTab} /></Card>
    {tab === "overview" ? children : <Card fill>
      <VersionTable key={tab} env={env} envs={envs} actor={actor} across={tab === "platform"}
        query={tab === "platform" ? system : current} />
    </Card>}
  </Stack>;
}

export function VersionDistribution({ children }: { children: ReactNode }) {
  const env = useRequiredEnvId();
  const me = useMe();
  const nav = useNavigation(env);
  const list = useEnvironments();
  const user = me.data?.user;
  const id = user?.id ?? "";
  const actor = JSON.stringify([user?.subjectType, id]);
  const ready = !!id && !me.error && !nav.error && !list.error && nav.data?.environmentId === env &&
    !!list.data?.some(e => e.id === env);
  const local = ready && permitsMetrics(nav.data, env);
  const platform = ready && Array.isArray(nav.data?.platformPermissions) && nav.data.platformPermissions.includes("system.environment:read");
  const client = useQueryClient();
  const previous = useRef({ env, actor, id, local, initialized: ready });
  useLayoutEffect(() => {
    // 首页旧查询键只含主体编号。同号换类型或撤权后恢复时，丢弃旧主体的读取。
    // 只清空不重读：这时旧页还挂着，借它重读的请求会随旧页卸载被取消；新页挂载后自己读一次。
    const prev = previous.current;
    if (local && prev.initialized && prev.env === env && prev.id === id && (prev.actor !== actor || !prev.local)) {
      client.getQueryCache().find({ queryKey: [...homeKeys.business(env), id], exact: true })?.reset();
    }
    previous.current = { env, actor, id, local, initialized: ready || (prev.initialized && prev.env === env && prev.id === id) };
  }, [actor, client, env, id, local, ready]);
  if (nav.isLoading || list.isLoading || me.isLoading) return <Skeleton active />;
  if (!local && !platform) return children;
  return <HomeViews key={JSON.stringify([env, actor, local, platform])} env={env} envs={list.data ?? []}
    actor={actor} id={id} local={local} platform={platform}>{children}</HomeViews>;
}
