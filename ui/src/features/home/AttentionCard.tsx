import { useEffect, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { Button, Skeleton } from "antd";
import { AlertTriangle, ClipboardCheck, ShieldAlert } from "lucide-react";
import { Card, CardHead } from "@/components/Card/Card";
import { Time } from "@/components/Display/Display";
import { ListRow, StatTile, Trend } from "@/components/Info/Info";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { StatusTag } from "@/components/Status/Status";
import { RefreshButton } from "@/components/Toolbar/Toolbar";
import { msg } from "@/i18n";
import { authApi, authKeys, type usePermissions } from "@/lib/auth";
import { envHref } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import { isApiError } from "@/lib/request/errors";
import { pendingRevision, useHomeAttentionExecutions, useHomeBusiness, type useHomeIncidents, useHomeTasks } from "./api";
import { mergeAttention, taskAccess, type AttentionRow } from "./attention";
import s from "./home.module.css";

const H = msg.home.attention;

export function useAttention(env: string, actor: string, perms: ReturnType<typeof usePermissions>, incidents: ReturnType<typeof useHomeIncidents>) {
  const client = useQueryClient();
  const observe = perms.has("observe.metric:read");
  const ops = perms.has("ops.record:read");
  const access = taskAccess(perms.has);
  const scope = JSON.stringify([env, actor, access, ops, observe]);
  const mine = access.manifest_revision || access.manual_removal || perms.any("delivery.project:write", "cmdb.asset:write", "observe.alert:handle");
  const checks = useHomeBusiness(env, observe, actor);
  const tasks = useHomeTasks(env, observe, scope);
  const runs = useHomeAttentionExecutions(env, ops, actor);
  const sources = [...(observe ? [checks, tasks, incidents] : []), ...(ops ? [runs] : [])];
  // 分页期间数量改变时，旧页与新页不能拼成同一份结果。
  const first = tasks.data?.pages[0];
  const changed = tasks.data?.pages.some((page) =>
    page.total !== first?.total || page.countsByType.manual_removal !== first.countsByType.manual_removal) ||
    runs.data?.pages.some((page) => page.total !== runs.data.pages[0]?.total);
  useEffect(() => {
    if (changed) void client.resetQueries({ queryKey: [env, "home"], predicate: (q) =>
      ["attention", "executions"].includes(String(q.queryKey[2])) });
  }, [changed, client, env]);
  const loading = !!changed || perms.loading || sources.some((q) => q.isLoading);
  const error = perms.error || sources.some((q) => q.isError);
  const values = mergeAttention(env, perms.has, {
    tasks: tasks.error ? [] : tasks.data?.pages ?? [],
    executions: runs.error ? [] : runs.data?.pages ?? [],
    prechecks: checks.error ? [] : checks.data?.failedPrechecks ?? [],
    incidents: incidents.error ? [] : incidents.data ?? [],
  });
  const refresh = async () => {
    await client.invalidateQueries({ queryKey: authKeys.navigation(env) });
    await client.resetQueries({ queryKey: [env, "home"], predicate: (q) =>
      ["business", "attention", "executions", "incidents"].includes(String(q.queryKey[2])) });
  };
  const more = () => {
    if (tasks.hasNextPage) void tasks.fetchNextPage();
    if (runs.hasNextPage) void runs.fetchNextPage();
  };
  return {
    ...values, scope, env, refresh, more, loading, error, mine, available: !error && !loading,
    fetching: sources.some((q) => q.isFetching), hasMore: tasks.hasNextPage || runs.hasNextPage,
    title: mine ? H.titleMine : H.titleReadOnly, all: envHref(env, "home?attention=all"),
  };
}

type Model = ReturnType<typeof useAttention>;

export function AttentionTile({ model: m }: { model: Model }) {
  return (
    <StatTile label={m.title} value={m.available ? formatNumber(m.total) : msg.common.empty} unit={msg.home.stats.unitItem}
      sub={m.available ? <Trend bad={m.total > 0}>{m.manifests || m.removals
        ? msg.home.stats.attentionSub(m.manifests, m.removals, m.other)
        : msg.home.stats.focusSub(m.executions, m.prechecks, m.incidents)}</Trend> : msg.common.empty}
      to={m.all} />
  );
}

export function AttentionCard({ model: m }: { model: Model }) {
  const [params, setParams] = useSearchParams();
  const showAll = params.get("attention") === "all";
  const navigate = useNavigate();
  const client = useQueryClient();
  const [pending, setPending] = useState("");
  const [notice, setNotice] = useState("");
  const check = useRef<AbortController | null>(null);
  useEffect(() => () => check.current?.abort(), [showAll]);
  useEffect(() => {
    if (showAll && m.available && m.hasMore && !m.fetching && m.rows.length < 20) m.more();
  }, [showAll, m]);
  const close = () => setParams((p) => { p.delete("attention"); return p; }, { replace: true });
  const open = async (row: AttentionRow) => {
    if (!row.to) return;
    if (!row.task) return navigate(row.to);
    if (pending) return;
    const controller = new AbortController();
    check.current = controller;
    const { signal } = controller;
    const task = row.task;
    setPending(row.key);
    setNotice("");
    try {
      const nav = await authApi.navigation(m.env);
      if (signal.aborted) return;
      if (nav.environmentId === m.env) client.setQueryData(authKeys.navigation(m.env), nav);
      let valid = nav.environmentId === m.env && taskAccess((perm) => nav.permissions.includes(perm))[task.type];
      if (valid && task.type === "manifest_revision") {
        valid = await pendingRevision(m.env, task, signal);
        if (signal.aborted) return;
        // 目标页沿用 #88 的字符串修订定位，不带入缓存的清单或集群状态。
        client.removeQueries({ queryKey: [m.env, "config", "k8s-manifests"], type: "inactive" });
        client.removeQueries({ queryKey: ["platform", "environments", m.env, "integrations", "k8s_cluster"], type: "inactive" });
      }
      if (valid) return navigate(row.to);
      setNotice(H.outdated);
      void m.refresh();
    } catch (e) {
      if (signal.aborted) return;
      if (isApiError(e) && [403, 404].includes(e.status)) {
        setNotice(H.outdated);
        void m.refresh();
      } else setNotice(H.openError);
    } finally {
      setPending("");
    }
  };

  const list = (all: boolean) => (
    <>
      {m.error ? <Notice type="error" action={<Button size="small" onClick={() => void m.refresh()}>{msg.common.retry}</Button>}>{H.loadError}</Notice>
        : notice && <Notice type="warning">{notice}</Notice>}
      {m.loading ? <Skeleton active paragraph={{ rows: 2 }} /> :
        !m.rows.length && !m.error && !m.hasMore ? <EmptyState title={H.emptyTitle} description={H.emptyDesc} /> :
        m.rows.slice(0, all ? undefined : 5).map((row) => (
          <ListRow key={row.key} tone={row.tone}
            icon={row.task ? <ClipboardCheck size={16} aria-hidden /> : row.tone === "error" ? <ShieldAlert size={16} aria-hidden /> : <AlertTriangle size={16} aria-hidden />}
            title={<span title={row.title} className={all ? s.fullTitle : s.shortTitle}>
              <b>{!all && row.task?.type === "manual_removal"
                ? H.removalTitle(row.task.serviceName, row.task.targetKey ?? "", row.task.projectName ?? "")
                : row.title}</b><StatusTag tone={row.tone} icon={false}>{row.label}</StatusTag>
            </span>}
            meta={<>{row.source && <span>{row.source}</span>}<Time value={row.at} relative /></>}
            trail={row.to && <Button size="small" loading={pending === row.key} disabled={!!pending && pending !== row.key}
              onClick={() => void open(row)}>{m.mine ? H.handle : H.view}</Button>} />
        ))}
    </>
  );

  return <>
    <Card className={s.attention} aria-label={m.title}>
      <CardHead title={m.title} sub={m.available ? H.all(m.total) : msg.common.empty}
        extra={<><RefreshButton refreshing={m.fetching} onRefresh={() => { setNotice(""); void m.refresh(); }} />
          <Link to={m.all} className={s.link}>{H.viewAll}</Link></>} />
      <div className={s.listWrap}>{list(false)}</div>
    </Card>
    {showAll && <FormDrawer open readOnly title={m.available ? `${m.title} · ${H.all(m.total)}` : m.title} onClose={close} onSubmit={close}
      extraFooter={m.hasMore && !m.error && <Button loading={m.fetching} onClick={m.more}>{H.more}</Button>}>
      {m.available && <div className={s.counts}>
        <span>{H.manifests} {m.manifests}</span><span>{H.removals} {m.removals}</span>
        <span>{H.runs} {m.executions}</span><span>{H.prechecks} {m.prechecks}</span><span>{H.incidents} {m.incidents}</span>
      </div>}
      {list(true)}
    </FormDrawer>}
  </>;
}
