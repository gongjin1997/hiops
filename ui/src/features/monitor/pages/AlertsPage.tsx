// 告警事件（DESIGN.md 7.16，P1）：来源、对象、首次/最近发生时间、状态；行操作接手/关闭（带处置说明）；详情抽屉展示时间线。
import { useMemo, useState } from "react";
import { Form, Input } from "antd";
import { msg } from "@/i18n";
import { PageCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { Descriptions, Timeline, type TimelineItem } from "@/components/Info/Info";
import { SectionTitle, VStack } from "@/components/Layout/Layout";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction, errorText } from "@/lib/query/action";
import type { Tone } from "@/lib/status";
import { monitorApi, monitorKeys, useIncidentDetail, useIncidents, type Incident } from "../api";
import s from "../monitor.module.css";

const M = msg.monitor;
const A = M.alerts;

const stateTone = (st: string): Tone =>
  st === "open" ? "error" : st === "acknowledged" ? "warning" : st === "resolved" ? "success" : "neutral";

export function AlertsPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const list = useListState({ filterKeys: ["kind", "state"] });
  const incidents = useIncidents(env);
  const [detailId, setDetailId] = useState<number | null>(null);
  const [acting, setActing] = useState<{ item: Incident; action: "ack" | "close" } | null>(null);
  const canHandle = perms.has("observe.alert:handle");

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
            ...(canHandle && r.state === "open" ? [{ key: "ack", label: A.ack, onClick: () => setActing({ item: r, action: "ack" }) }] : []),
            ...(canHandle && (r.state === "open" || r.state === "acknowledged") ? [{ key: "close", label: A.close, onClick: () => setActing({ item: r, action: "close" }) }] : []),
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
      {acting && <IncidentActionModal env={env} item={acting.item} action={acting.action} onClose={() => setActing(null)} />}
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

function IncidentActionModal({ env, item, action, onClose }: { env: string; item: Incident; action: "ack" | "close"; onClose: () => void }) {
  const [form] = Form.useForm<{ reason: string }>();
  const [dirty, setDirty] = useState(false);
  const submit = useAction(
    (v: { reason: string }) => monitorApi.actIncident(env, item.id, { action, reason: v.reason.trim(), revision: item.revision }),
    {
      success: action === "ack" ? A.acked : A.closed,
      invalidate: [monitorKeys.incidents(env), monitorKeys.incident(env, item.id)],
      errorToast: false,
      onSuccess: onClose,
    },
  );
  return (
    <FormModal
      open
      title={action === "ack" ? A.ackTitle(item.name) : A.closeTitle(item.name)}
      onClose={onClose}
      onSubmit={() => form.submit()}
      submitting={submit.isPending}
      submitText={action === "ack" ? A.ack : A.close}
      error={submit.error ? errorText(submit.error) : undefined}
      dirty={dirty}
    >
      <Form form={form} layout="vertical" onFinish={(v) => submit.mutate(v)} onValuesChange={() => setDirty(true)}>
        <Form.Item name="reason" label={A.reasonLabel} rules={[{ required: true, whitespace: true, message: A.reasonRequired }]}>
          <Input.TextArea autoSize={{ minRows: 3, maxRows: 6 }} maxLength={500} placeholder={A.reasonPlaceholder} autoFocus />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
