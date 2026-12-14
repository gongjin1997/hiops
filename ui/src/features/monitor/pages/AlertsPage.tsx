// 告警事件（DESIGN.md 7.16，P1）：来源、对象、首次/最近发生时间、状态；行操作接手/关闭（带处置说明）；详情抽屉展示时间线。
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { App, Form, Input } from "antd";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { Descriptions, Timeline, type TimelineItem } from "@/components/Info/Info";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { internalError } from "@/components/Notice/RequestError";
import { ConfirmProvider } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useMe, useNavigation } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { isApiError } from "@/lib/request/errors";
import type { Tone } from "@/lib/status";
import { allowsIncidentAction, incidentProblem, incidentReasonError, type IncidentAction, type IncidentProblem } from "../incident";
import T from "../incidentMessages.json";
import { monitorApi, monitorKeys, useIncidentDetail, useIncidents, type Incident } from "../api";
import s from "../monitor.module.css";

const M = msg.monitor;
const A = M.alerts;

const stateTone = (st: string): Tone =>
  st === "open" ? "error" : st === "acknowledged" ? "warning" : st === "resolved" ? "success" : "neutral";

export function AlertsPage() {
  const env = useRequiredEnvId();
  const nav = useNavigation(env);
  const me = useMe();
  const user = me.error ? undefined : me.data?.user;
  const canHandle = !!user?.id && !nav.error && nav.data?.environmentId === env
    && nav.data.permissions?.includes("observe.alert:handle") === true;
  // 环境、主体或权限变动时卸载旧表单、确认框和旧列表的占位数据。
  return <EnvironmentAlerts key={JSON.stringify([env, user?.id, user?.subjectType, canHandle])}
    env={env} canHandle={canHandle} />;
}

function EnvironmentAlerts({ env, canHandle }: { env: string; canHandle: boolean }) {
  const list = useListState({ filterKeys: ["kind", "state"] });
  const incidents = useIncidents(env);
  const [detailId, setDetailId] = useState<number | null>(null);
  const [acting, setActing] = useState<{ item: Incident; action: IncidentAction } | null>(null);

  const rows = useMemo(() => {
    const q = list.q.toLowerCase();
    const kind = list.filters.kind;
    const st = list.filters.state;
    return (incidents.data ?? []).filter((it) => {
      if (kind && it.kind !== kind) return false;
      if (st && it.state !== st) return false;
      if (!q) return true;
      return it.name.toLowerCase().includes(q) || it.sourceId.toLowerCase().includes(q);
    });
  }, [incidents.data, list.q, list.filters.kind, list.filters.state]);

  const columns: Column<Incident>[] = [
    { key: "name", title: A.cols.name, render: (_, r) => <span className={s.strong}>{r.name}</span> },
    { key: "kind", title: A.cols.kind, width: 132, render: (_, r) => <Tag outline>{A.kinds[r.kind] ?? r.kind}</Tag> },
    { key: "state", title: A.cols.state, width: 108, render: (_, r) => <StatusDot tone={stateTone(r.state)}>{A.states[r.state] ?? r.state}</StatusDot> },
    { key: "firstSeen", title: A.cols.firstSeen, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.firstSeen} /> },
    { key: "lastSeen", title: A.cols.lastSeen, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.lastSeen} /> },
    { key: "resolvedAt", title: A.cols.resolvedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.sourceResolvedAt} /> },
    {
      key: "ops",
      title: A.cols.actions,
      width: canHandle ? 176 : 88,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "detail", label: M.common.detail, onClick: () => setDetailId(r.id) },
            ...(canHandle && !incidents.error && allowsIncidentAction(r, "ack") ? [{ key: "ack", label: A.ack, onClick: () => setActing({ item: r, action: "ack" }) }] : []),
            ...(canHandle && !incidents.error && allowsIncidentAction(r, "close") ? [{ key: "close", label: A.close, onClick: () => setActing({ item: r, action: "close" }) }] : []),
          ]}
        />
      ),
    },
  ];

  return (
    <PageCard>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: A.search }}
        filters={[
          {
            key: "kind",
            label: A.kind,
            value: list.filters.kind,
            onChange: (v) => list.setFilter("kind", v),
            options: Object.entries(A.kinds).map(([value, label]) => ({ value, label })),
          },
          {
            key: "state",
            label: A.state,
            value: list.filters.state,
            onChange: (v) => list.setFilter("state", v),
            options: Object.entries(A.states).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={incidents.dataUpdatedAt}
        onRefresh={() => void incidents.refetch()}
        refreshing={incidents.isFetching}
      />
      <DataTable<Incident>
        columns={columns}
        rowKey={(r) => String(r.id)}
        data={incidents.data ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize) : undefined}
        query={incidents}
        total={rows.length}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={(p, ps) => list.setPage(p, ps)}
        empty={{ title: A.emptyTitle, description: A.emptyDesc }}
        noMatch={list.filtered && { title: A.noMatch, onClear: list.reset }}
        ariaLabel={msg.shell.nav["monitor.alerts"]}
      />
      {detailId !== null && <IncidentDrawer env={env} id={detailId} onClose={() => setDetailId(null)} />}
      {canHandle && acting && (
        <ConfirmProvider key={acting.item.id + acting.action}>
          <IncidentActionModal env={env} {...acting} onClose={() => setActing(null)}
            current={incidents.data?.find(row => row.id === acting.item.id)} readError={incidents.error} />
        </ConfirmProvider>
      )}
    </PageCard>
  );
}

function IncidentDrawer({ env, id, onClose }: { env: string; id: number; onClose: () => void }) {
  const detail = useIncidentDetail(env, id);
  const inc = detail.data?.incident;
  const history = detail.data?.history ?? [];

  const items: TimelineItem[] = history.map((h): TimelineItem => ({
    key: String(h.revision),
    what: A.historyEntry(A.historyActions[h.action] ?? h.action, h.actor, h.reason),
    when: <Time value={h.at} />,
    tone: h.action === "resolve" || h.action === "close" ? "success" : "current",
  })).reverse();

  return (
    <FormDrawer open title={A.drawerTitle} onClose={onClose} onSubmit={onClose} readOnly>
      {inc && (
        <VStack gap={24}>
          <Descriptions
            columns={2}
            items={[
              { label: A.cols.name, value: inc.name, span: 2 },
              { label: A.cols.kind, value: A.kinds[inc.kind] ?? inc.kind },
              { label: A.cols.state, value: <StatusDot tone={stateTone(inc.state)}>{A.states[inc.state] ?? inc.state}</StatusDot> },
              { label: A.cols.firstSeen, value: <Time value={inc.firstSeen} /> },
              { label: A.cols.lastSeen, value: <Time value={inc.lastSeen} /> },
              { label: A.cols.resolvedAt, value: <Time value={inc.sourceResolvedAt} /> },
            ]}
          />
          <VStack gap={12}>
            <SectionTitle>{A.timeline}</SectionTitle>
            <Timeline items={items} />
          </VStack>
        </VStack>
      )}
    </FormDrawer>
  );
}

interface ActionProps {
  env: string;
  item: Incident;
  current?: Incident;
  readError: unknown;
  action: IncidentAction;
  onClose: () => void;
}

function IncidentActionModal({ env, item, current, readError, action, onClose }: ActionProps) {
  const [form] = Form.useForm<{ reason: string }>();
  const client = useQueryClient();
  const { message } = App.useApp();
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [issue, setIssue] = useState<IncidentProblem>();
  const [conflict, setConflict] = useState<number>();
  const alert = useRef<HTMLDivElement>(null);
  const active = useRef(false);
  const lock = useRef(false);

  const same = current && current.kind === item.kind && current.sourceId === item.sourceId;
  const blocked = !same || !allowsIncidentAction(current, action) || current.revision < item.revision;
  const needsRead = !!readError || issue?.reread || (!blocked && conflict !== undefined && current.revision <= conflict);
  const readOnly = issue?.locked || (!readError && blocked);
  const changed = same && !readError && current.revision !== item.revision;
  const readFailure = internalError(readError);
  const notice = issue?.notice ?? (readError ? T.readFailed : !same ? T.unavailable : blocked ? T.blocked
    : needsRead ? T.conflict : changed ? T.changed : undefined);

  useLayoutEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);

  useLayoutEffect(() => {
    if (busy || (!issue && conflict === undefined && !readError)) return;
    const frame = requestAnimationFrame(() => {
      if (issue?.reason) form.scrollToField("reason", { focus: true, block: "center" });
      else if (issue || !(document.activeElement instanceof HTMLTextAreaElement)) alert.current?.focus();
    });
    return () => cancelAnimationFrame(frame);
  }, [busy, form, issue, conflict, readError]);

  // 列表键也是详情的前缀。使两者失效，只重新获取当前显示的查询。
  const refresh = () => client.invalidateQueries({ queryKey: monitorKeys.incidents(env) });

  async function submit({ reason }: { reason: string }) {
    if (!active.current || lock.current || readOnly || needsRead || !current) return;
    lock.current = true;
    setBusy(true);
    setIssue(undefined);
    try {
      const result = await monitorApi.actIncident(env, item.id, { action, reason, revision: current.revision });
      if (!active.current) return;
      const next = action === "ack" ? "acknowledged" : "closed";
      if (result?.id !== item.id || result.state !== next || result.revision !== current.revision + 1) {
        setIssue({ notice: T.unknown, locked: true });
        await refresh();
        return;
      }
      await refresh();
      if (active.current) {
        void message.success(action === "ack" ? A.acked : A.closed);
        onClose();
      }
    } catch (error) {
      if (!active.current) return;
      if (isApiError(error) && error.status === 409) {
        setConflict(current.revision);
        await refresh();
      } else {
        const problem = incidentProblem(error);
        if (problem.reason) form.setFields([{ name: "reason", errors: [problem.reason] }]);
        setIssue(problem);
      }
    } finally {
      lock.current = false;
      if (active.current) setBusy(false);
    }
  }

  async function reread() {
    if (lock.current || !active.current) return;
    lock.current = true;
    setBusy(true);
    setIssue(undefined);
    try { await refresh(); }
    finally {
      lock.current = false;
      if (active.current) setBusy(false);
    }
  }

  return (
    <FormModal
      open
      title={action === "ack" ? A.ackTitle(item.name) : A.closeTitle(item.name)}
      onClose={() => { if (!lock.current && active.current) onClose(); }}
      onSubmit={() => needsRead ? void reread() : form.submit()}
      submitting={busy}
      readOnly={readOnly}
      cancelText={readOnly ? T.back : undefined}
      submitText={needsRead ? T.reread : action === "ack" ? A.ack : A.close}
      error={notice && (
        <div ref={alert} tabIndex={-1}>
          {notice}
          {changed && A.states[current.state] && (
            <div>{A.states[item.state]} · {T.version} {item.revision} → {A.states[current.state]} · {T.version} {current.revision}</div>
          )}
          {readFailure && !issue?.notice && <div>{readFailure.content ?? readFailure.text}</div>}
        </div>
      )}
      dirty={dirty}
    >
      <Form form={form} layout="vertical" disabled={busy} onFinish={submit} scrollToFirstError={{ focus: true }}
        onValuesChange={() => { setDirty(true); if (!issue?.reread) setIssue(undefined); }}>
        <Form.Item name="reason" label={A.reasonLabel} required extra={T.hint}
          rules={[{ validator: (_, raw = "") => {
            const problem = incidentReasonError(raw);
            return problem ? Promise.reject(new Error(problem)) : Promise.resolve();
          } }]}>
          <Input.TextArea autoSize={{ minRows: 3, maxRows: 6 }} readOnly={readOnly}
            placeholder={A.reasonPlaceholder} autoFocus />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
