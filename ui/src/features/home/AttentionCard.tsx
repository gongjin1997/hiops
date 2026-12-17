import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { Button, Flex, List, Skeleton } from "antd";
import { AlertTriangle, ClipboardCheck, ShieldAlert } from "lucide-react";
import { msg } from "@/i18n";
import { authApi, authKeys, type usePermissions } from "@/lib/auth";
import { envHref } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import { isApiError } from "@/lib/request/errors";
import { pendingRevision, useHomeAttentionExecutions, useHomeBusiness, type useHomeIncidents, useHomeTasks } from "./api";
import { mergeAttention, taskAccess, type AttentionRow } from "./attention";
import { counts, type RecordView } from "./taskTypes";
import { locate } from "./destinations";
import { PrecheckRecord } from "./PrecheckRecord";
import L from "./taskMessages.json";
import s from "./home.module.css";
import { EmptyState, FormDrawer, Notice, Panel, RefreshButton, StatTile, StatusTag, Time, Trend } from "@/foundation";


const LEAD: Partial<Record<string, string>> = { warning: s.leadWarning, error: s.leadError, processing: s.leadProcessing, success: s.leadSuccess };
const H = msg.home.attention;

export function useAttention(env: string, actor: string, perms: ReturnType<typeof usePermissions>, incidents: ReturnType<typeof useHomeIncidents>) {
  const client = useQueryClient();
  const observe = perms.has("observe.metric:read");
  const ops = perms.has("ops.record:read");
  const access = taskAccess(perms.has);
  const scope = JSON.stringify([env, actor, access, ops, observe]);
  const mine = access.workflow_checkpoint || access.precheck_expired || access.manifest_revision || access.manual_removal || perms.any("delivery.project:write", "cmdb.asset:write", "observe.alert:handle");
  const checks = useHomeBusiness(env, observe, actor);
  const tasks = useHomeTasks(env, observe, scope);
  const runs = useHomeAttentionExecutions(env, ops, actor);
  const sources = [...(observe ? [checks, tasks, incidents] : []), ...(ops ? [runs] : [])];
  // 分页期间数量改变时，旧页与新页不能拼成同一份结果。
  const first = tasks.data?.pages[0];
  const changed = tasks.data?.pages.some((page) =>
    page.total !== first?.total || counts(page).some((n, i) => n !== counts(first)[i])) ||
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
    ...values, scope, env, actor, refresh, more, loading, error, mine, available: !error && !loading,
    fetching: sources.some((q) => q.isFetching), hasMore: tasks.hasNextPage || runs.hasNextPage,
    title: mine ? H.titleMine : H.titleReadOnly, all: envHref(env, "home?attention=all"),
  };
}

type Model = ReturnType<typeof useAttention>;

export function AttentionTile({ model: m }: { model: Model }) {
  return (
    <StatTile label={m.title} value={m.available ? formatNumber(m.total) : msg.common.empty} unit={msg.home.stats.unitItem}
      sub={m.available ? <Trend bad={m.total > 0}>{m.checkpoints || m.expired
        ? L.summary.replace("{c}", String(m.checkpoints)).replace("{e}", String(m.expired)).replace("{o}", String(m.total - m.checkpoints - m.expired))
        : m.manifests || m.removals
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
  const [record, setRecord] = useState<{ row: AttentionRow; data: RecordView }>();
  const check = useRef<AbortController | null>(null);
  useLayoutEffect(() => () => {
    check.current?.abort();
    check.current = null;
  }, [showAll]);
  useEffect(() => {
    if (showAll && m.available && m.hasMore && !m.fetching && m.rows.length < 20) m.more();
  }, [showAll, m]);
  const close = () => setParams((p) => { p.delete("attention"); return p; }, { replace: true });
  const open = async (row: AttentionRow, project?: string) => {
    if (!row.to && !row.check) return;
    if (!row.task && row.to) return navigate(row.to);
    if (pending || check.current) return;
    const controller = new AbortController();
    check.current = controller;
    const { signal } = controller;
    const origin = window.location.href;
    const task = row.task;
    setPending(row.key);
    setNotice("");
    try {
      if (row.check || task?.type === "workflow_checkpoint") {
        const dest = await locate(client, m.env, m.actor, row, signal, project);
        if (signal.aborted || window.location.href !== origin) return;
        if (dest && "to" in dest) return navigate(dest.to);
        if (dest) { setRecord({ row, data: dest.preview }); return; }
        setRecord(undefined);
        setNotice(L.sourceGone);
        void m.refresh();
        return;
      }
      if (!task || !row.to) return;
      const nav = await authApi.navigation(m.env);
      if (signal.aborted || window.location.href !== origin) return;
      if (nav.environmentId === m.env) client.setQueryData(authKeys.navigation(m.env), nav);
      let valid = nav.environmentId === m.env && taskAccess((perm) => nav.permissions.includes(perm))[task.type];
      if (valid && task.type === "manifest_revision") {
        valid = await pendingRevision(m.env, task, signal);
        if (signal.aborted || window.location.href !== origin) return;
        // 目标页沿用 #88 的字符串修订定位，不带入缓存的清单或集群状态。
        client.removeQueries({ queryKey: [m.env, "config", "k8s-manifests"], type: "inactive" });
        client.removeQueries({ queryKey: ["platform", "environments", m.env, "integrations", "k8s_cluster"], type: "inactive" });
      }
      if (valid) return navigate(row.to);
      setNotice(H.outdated);
      void m.refresh();
    } catch (e) {
      if (signal.aborted || window.location.href !== origin) return;
      setRecord(undefined);
      if (isApiError(e) && [401, 403, 404].includes(e.status)) {
        setNotice(H.outdated);
        void m.refresh();
      } else setNotice(H.openError);
    } finally {
      if (check.current === controller || !check.current) {
        check.current = null;
        setPending("");
      }
    }
  };

  const list = (all: boolean) => (
    <>
      {m.error ? <Notice type="error" action={<Button size="small" onClick={() => void m.refresh()}>{msg.common.retry}</Button>}>{H.loadError}</Notice>
        : notice && <Notice type="warning">{notice}</Notice>}
      {m.loading ? <Skeleton active paragraph={{ rows: 2 }} /> :
        !m.rows.length && !m.error && !m.hasMore ? <EmptyState title={H.emptyTitle} description={H.emptyDesc} /> :
        <List
          dataSource={m.rows.slice(0, all ? undefined : 5)}
          rowKey="key"
          renderItem={(row) => (
            <List.Item
              className={all ? undefined : s.attentionItem}
              actions={(row.to || row.check) ? [<Button key="open" size="small" loading={pending === row.key} disabled={!!pending && pending !== row.key}
                onClick={() => void open(row)}>{m.mine ? H.handle : H.view}</Button>] : undefined}
            >
              <List.Item.Meta
                avatar={<span className={[s.lead, LEAD[row.tone] ?? ""].join(" ")}>
                  {row.task ? <ClipboardCheck size={16} aria-hidden /> : row.tone === "error" ? <ShieldAlert size={16} aria-hidden /> : <AlertTriangle size={16} aria-hidden />}
                </span>}
                title={<span title={row.title} className={all ? s.fullTitle : s.shortTitle}>
                  <b>{!all && row.task?.type === "manual_removal"
                    ? H.removalTitle(row.task.serviceName ?? "", row.task.targetKey ?? "", row.task.projectName ?? "")
                    : row.title}</b><StatusTag tone={row.tone} icon={false}>{row.label}</StatusTag>
                </span>}
                description={<Flex gap={8} wrap>{row.source && <span>{row.source}</span>}<Time value={row.at} relative /></Flex>}
              />
            </List.Item>
          )}
        />}
    </>
  );

  return <>
    <Panel
      height="auto"
      padding="none"
      className={s.attention}
      aria-label={m.title}
      title={m.title}
      subtitle={m.available ? H.all(m.total) : msg.common.empty}
      extra={<><RefreshButton refreshing={m.fetching} onRefresh={() => { setNotice(""); void m.refresh(); }} />
        <Link to={m.all} className={s.link}>{H.viewAll}</Link></>}
    >
      <div className={s.listWrap}>{list(false)}</div>
    </Panel>
    {showAll && <FormDrawer open readOnly title={m.available ? `${m.title} · ${H.all(m.total)}` : m.title} onClose={close} onSubmit={close}
      extraFooter={m.hasMore && !m.error && <Button loading={m.fetching} onClick={m.more}>{H.more}</Button>}>
      {m.available && <div className={s.counts}>
        <span>{H.manifests} {m.manifests}</span><span>{H.removals} {m.removals}</span>
        {m.checkpoints > 0 && <span>{L.checkpoint} {m.checkpoints}</span>}
        {m.expired > 0 && <span>{L.expired} {m.expired}</span>}
        <span>{H.runs} {m.executions}</span><span>{H.prechecks} {m.prechecks}</span><span>{H.incidents} {m.incidents}</span>
      </div>}
      {list(true)}
    </FormDrawer>}
    {record && m.available && m.rows.some(row => row.key === record.row.key) &&
      <PrecheckRecord record={record.data} env={m.env} busy={!!pending} choose={id => void open(record.row, id)}
        close={() => { check.current?.abort(); check.current = null; setPending(""); setRecord(undefined); }} />}
  </>;
}
