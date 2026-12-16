// 变更管理（DESIGN.md 7.12，P1 / W06）：历史分批发布变更记录的只读查询视图。
import { useMemo } from "react";
import { useNavigate } from "react-router";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Person, Time } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { enc } from "@/lib/request/client";
import { ForbiddenState } from "@/components/States/States";
import type { ChangePlan } from "../api";
import { useAccess, type Access } from "../catalog/access";
import { matches, values } from "../changeHistory/model";
import { usePlans } from "../changeHistory/read";
import M from "../changeHistory/messages.json";
import { changeStateTone } from "../util";
import s from "../release.module.css";

const C = msg.release.changes;
const ST = msg.release.changeState;

export function ChangesPage() {
  const env = useRequiredEnvId();
  const scope = useAccess(env);
  return scope ? <Plans key={scope.key} scope={scope} /> : <ForbiddenState />;
}

function Plans({ scope }: { scope: Access }) {
  const { env } = scope;
  const navigate = useNavigate();
  const list = useListState({ filterKeys: ["state", "application", "environment"] });
  const query = usePlans(scope);
  const plans = useMemo(() => query.error ? [] : query.data ?? [], [query.data, query.error]);
  const rows = useMemo(() => plans.filter(row => matches(row, list.filters, list.q)), [plans, list.filters, list.q]);

  const cols: Column<ChangePlan>[] = [
    {
      key: "name",
      title: C.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `release/changes/${enc(r.id)}`)}>{r.spec?.name || r.id}</NameLink>,
    },
    { key: "id", title: M.id, priority: 1, width: 144, render: (_, r) => <CopyText value={r.id} head={6} /> },
    { key: "app", title: C.cols.app, priority: 1, width: 128, render: (_, r) => (r.spec?.application ? <Mono>{r.spec.application}</Mono> : msg.common.empty) },
    { key: "env", title: C.cols.targetEnv, priority: 1, width: 114, render: (_, r) => (r.spec?.environment ? <Tag>{r.spec.environment}</Tag> : msg.common.empty) },
    {
      key: "bat",
      title: M.batchTotal,
      width: 108,
      align: "right",
      render: (_, r) => r.spec?.batches?.length ?? msg.common.empty,
    },
    {
      key: "st",
      title: C.cols.state, priority: 1,
      width: 112,
      render: (_, r) => <StatusDot tone={changeStateTone(r.state)}>{ST[r.state] ?? r.state}</StatusDot>,
    },
    { key: "artifact", title: M.artifact, priority: 3, render: (_, r) => <CopyText value={r.spec?.artifactId} /> },
    { key: "config", title: M.config, priority: 3, render: (_, r) => <CopyText value={r.spec?.configVersionId} /> },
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
        search={{ value: list.q, onChange: list.setQ, placeholder: C.search, width: 202 }}
        filters={[
          { key: "application", label: C.cols.app, value: list.filters.application, options: values(plans, "application"),
            onChange: v => list.setFilter("application", v) },
          { key: "environment", label: C.cols.targetEnv, width: 208, value: list.filters.environment, options: values(plans, "environment"),
            onChange: v => list.setFilter("environment", v) },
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
        data={query.data && !query.error ? rows.slice((list.page - 1) * list.pageSize, list.page * list.pageSize) : undefined}
        total={rows.length} page={list.page} pageSize={list.pageSize} onPageChange={list.setPage}
        noMatch={list.filtered && { title: C.noMatch, onClear: list.reset }}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: C.noMatch } : { title: C.empty, description: C.emptyDesc }}
      />
    </Card>
  );
}
