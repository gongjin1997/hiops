// 变更管理（DESIGN.md 7.12，P1 / W06）：历史分批发布变更记录的只读查询视图。
import { useMemo } from "react";
import { useNavigate } from "react-router";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { enc } from "@/lib/request/client";
import { useChanges, type ChangePlan } from "../api";
import { changeStateTone } from "../util";
import s from "../release.module.css";

const C = msg.release.changes;
const ST = msg.release.changeState;

export function ChangesPage() {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const list = useListState({ filterKeys: ["state"] });
  const query = useChanges(env);

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => {
      if (list.filters.state && r.state !== list.filters.state) return false;
      if (!kw) return true;
      return (r.spec?.name ?? "").toLowerCase().includes(kw) || (r.spec?.application ?? "").toLowerCase().includes(kw);
    });
  }, [query.data, list.q, list.filters.state]);

  const cols: Column<ChangePlan>[] = [
    {
      key: "name",
      title: C.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `release/changes/${enc(r.id)}`)}>{r.spec?.name || r.id}</NameLink>,
    },
    { key: "app", title: C.cols.app, width: 140, render: (_, r) => (r.spec?.application ? <Mono>{r.spec.application}</Mono> : msg.common.empty) },
    { key: "env", title: C.cols.targetEnv, width: 112, render: (_, r) => (r.spec?.environment ? <Tag>{r.spec.environment}</Tag> : msg.common.empty) },
    {
      key: "bat",
      title: C.cols.batches,
      width: 108,
      align: "right",
      render: (_, r) => `${r.nextBatch} / ${(r.spec?.batches ?? []).length}`,
    },
    {
      key: "st",
      title: C.cols.state,
      width: 112,
      render: (_, r) => <StatusDot tone={changeStateTone(r.state)}>{ST[r.state] ?? r.state}</StatusDot>,
    },
    { key: "req", title: C.cols.requester, width: 120, render: (_, r) => <Person name={r.requesterName || r.requester} /> },
    { key: "at", title: C.cols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
    {
      key: "ops",
      title: C.cols.actions,
      width: 100,
      render: (_, r) => <RowActions actions={[{ key: "v", label: C.detail, onClick: () => navigate(envHref(env, `release/changes/${enc(r.id)}`)) }]} />,
    },
  ];

  return (
    <Card fill>
      <div className={s.pad}>
        <Notice type="info">{C.readOnlyNote}</Notice>
      </div>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: C.search }}
        filters={[
          {
            key: "state",
            label: C.cols.state,
            value: list.filters.state,
            onChange: (v) => list.setFilter("state", v),
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
      />
      <DataTable<ChangePlan>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: C.noMatch } : { title: C.empty, description: C.emptyDesc }}
      />
    </Card>
  );
}
