// 执行记录（DESIGN.md 7.10，P1）：统一汇聚运维作业、应用堆栈、发布、交付与编排的跨引擎执行记录。
import { useMemo } from "react";
import { useNavigate } from "react-router";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { enc } from "@/lib/request/client";
import { useUnifiedExecutions, type UnifiedExecutionRecord } from "../api";
import { execStatusTone } from "../util";

const R = msg.ops.runs;
const ST = msg.ops.execStatus;
const TP = msg.ops.execType;

export function RunsPage() {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const list = useListState({ filterKeys: ["type", "status"] });

  const query = useUnifiedExecutions(env, list.filters.type ?? "", list.filters.status ?? "");

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter(
      (r) => !kw || r.name.toLowerCase().includes(kw) || (r.object ?? "").toLowerCase().includes(kw) || (r.actor ?? "").toLowerCase().includes(kw),
    );
  }, [query.data, list.q]);

  const targetHref = (r: UnifiedExecutionRecord) => {
    if (r.type === "release") return envHref(env, `release/releases/${enc(r.id)}`);
    if (r.type === "workflow_run") return envHref(env, `release/workflows/runs/${enc(r.id)}`);
    if (r.type === "deploy_stack") return envHref(env, `apps/stacks/${enc(r.id)}`);
    if (r.type === "engineering_run") return envHref(env, `delivery/projects/${enc(r.id)}`);
    return envHref(env, `ops/runs/${enc(r.id)}`);
  };

  const cols: Column<UnifiedExecutionRecord>[] = [
    {
      key: "name",
      title: R.cols.name,
      render: (_, r) => <NameLink to={targetHref(r)}>{r.name}</NameLink>,
    },
    { key: "type", title: R.cols.type, width: 132, render: (_, r) => <Tag>{TP[r.type] ?? r.typeLabel ?? r.type}</Tag> },
    { key: "obj", title: R.cols.object, ellipsis: true, render: (_, r) => (r.object ? <Mono>{r.object}</Mono> : msg.common.empty) },
    {
      key: "st",
      title: R.cols.status,
      width: 132,
      render: (_, r) => <StatusDot tone={execStatusTone(r.status)}>{ST[r.status] ?? r.status}</StatusDot>,
    },
    { key: "actor", title: R.cols.actor, width: 120, render: (_, r) => <Person name={r.actor} /> },
    { key: "start", title: R.cols.startedAt, width: 176, render: (_, r) => <Time value={r.startedAt} /> },
    { key: "end", title: R.cols.finishedAt, width: 176, render: (_, r) => <Time value={r.finishedAt} /> },
    {
      key: "ops",
      title: R.cols.actions,
      width: 96,
      render: (_, r) => <RowActions actions={[{ key: "d", label: R.detail, onClick: () => navigate(targetHref(r)) }]} />,
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: R.search }}
        filters={[
          {
            key: "type",
            label: R.type,
            value: list.filters.type,
            onChange: (v) => list.setFilter("type", v),
            options: Object.entries(TP).map(([value, label]) => ({ value, label })),
          },
          {
            key: "status",
            label: R.status,
            value: list.filters.status,
            onChange: (v) => list.setFilter("status", v),
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
      />
      <DataTable<UnifiedExecutionRecord>
        columns={cols}
        data={rows}
        rowKey={(r) => `${r.type}:${r.id}`}
        query={query}
        empty={list.filtered ? { title: R.noMatch } : { title: R.empty, description: R.emptyDesc }}
      />
    </Card>
  );
}
