import { useState } from "react";
import { Button, Segmented, Skeleton, Tag, Flex, Typography } from "antd";
import { msg } from "@/i18n";
import { useMe, useNavigation } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { labelOf } from "@/lib/status";
import { isApiError } from "@/lib/request/errors";
import { useLedger, useLedgerReport, type LedgerEntry } from "../api";
import { acceptanceVersion } from "../util";
import { access, type Access } from "./model";
import M from "./messages.json";
import { type Column, CopyText, DataTable, DescriptionList, FormDrawer, Mono, NameLink, Notice, PageLoading, Panel, Person, StatusDot, Time, TIME_WIDTH, Toolbar, type ToolbarProps } from "@/foundation";

const D = msg.delivery;
const G = D.ledger;
const options = Object.entries(D.scenario).map(([value, label]) => ({ value, label }));
const denied = (error: unknown) => isApiError(error) && (error.status === 401 || error.status === 403);

/** 交付台账（docs/design/页面设计.md 7.3）：交付管理下单独的菜单项，一张填满的列表卡片。 */
export function LedgerPage() {
  const env = useRequiredEnvId();
  return <Panel padding="none"><Ledger env={env} /></Panel>;
}

export function Ledger({ env }: { env: string }) {
  const me = useMe();
  const nav = useNavigation(env);
  const session = !me.error && !nav.error && access(env, me.data, nav.data);
  if (me.isLoading || nav.isLoading) return <PageLoading />;
  if (!session) return <Notice type="warning" action={<Button onClick={() => {
    void me.refetch();
    void nav.refetch();
  }}>{msg.common.retry}</Button>}>{M.access}</Notice>;
  return <LedgerTable key={session.key} session={session} />;
}

function LedgerTable({ session }: { session: Access }) {
  const list = useListState({ filterKeys: ["scenario"] });
  const [global, setGlobal] = useState(false);
  const all = session.platform && global;
  const filters = { all, q: list.q.trim(), scenario: list.filters.scenario ?? "" };
  const identity = JSON.stringify(filters);
  const [position, setPosition] = useState<{ identity: string; cursors: string[] }>({ identity, cursors: [] });
  const [selected, setSelected] = useState<string>();
  // 查询条件也能通过浏览器前进后退改变。游标只属于取得它的那组条件。
  const cursors = position.identity === identity ? position.cursors : [];
  if (position.identity !== identity) {
    setPosition({ identity, cursors: [] });
    setSelected(undefined);
  }
  const query = useLedger(session, filters, cursors);
  const page = !query.error && !query.isFetching && query.isFetchedAfterMount ? query.data : undefined;
  const row = page?.items.find(item => item.id === selected);
  const move = (next: string[]) => { setSelected(undefined); setPosition({ identity, cursors: next }); };
  const refresh = () => { setSelected(undefined); void query.refetch(); };
  const cursorError = (isApiError(query.error) && query.error.status === 400 && query.error.fieldErrors.some(f => f.field === "cursor")) ||
    query.error?.message === M.invalidCursor;

  // 首列是这次交付（工程名，点开看验收报告）；1280 宽下默认的列放得下，报告摘要默认隐藏
  const ledgerCols: Column<LedgerEntry>[] = [
    {
      key: "proj",
      title: G.cols.project,
      render: (_, r) => <NameLink onClick={() => setSelected(r.id)}>{r.projectName || r.projectId}</NameLink>,
    },
    { key: "product", title: G.cols.product, dataIndex: "product", width: 120 },
    { key: "ver", title: G.cols.version, width: 112, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "sc", title: G.cols.scenario, width: 96, render: (_, r) => <Tag>{labelOf(D.scenario, r.scenario, "delivery.scenario")}</Tag> },
    ...(all ? [{ key: "env", title: G.cols.env, width: 120, render: (_: unknown, r: LedgerEntry) => <Mono>{r.envId}</Mono> }] : []),
    { key: "by", title: G.cols.acceptedBy, width: 112, render: (_, r) => <Person name={r.acceptedBy} /> },
    { key: "at", title: G.cols.acceptedAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.acceptedAt} /> },
    { key: "dig", title: G.cols.report, width: 164, defaultHidden: true, render: (_, r) => <CopyText value={r.reportDigest} /> },
    {
      key: "sig",
      title: G.cols.signed,
      width: 112,
      render: (_, r) => (r.signedBy ? <StatusDot tone="success">{G.signedBy(r.signedBy)}</StatusDot> : <Typography.Text type="secondary">{G.notSigned}</Typography.Text>),
    },
  ];

  const toolbar: ToolbarProps = {
    search: { value: list.q, onChange: list.setQ, placeholder: M.search },
    filters: [{ key: "scenario", label: D.list.scenario, value: filters.scenario, onChange: v => list.setFilter("scenario", v), options }],
    filtered: list.filtered, onReset: list.reset, updatedAt: page ? query.dataUpdatedAt : undefined,
    onRefresh: refresh, refreshing: query.isFetching,
    tools: session.platform && <Segmented aria-label={G.scope} value={all ? "all" : "env"}
      onChange={value => setGlobal(value === "all")}
      options={[{ value: "env", label: G.scopeEnv }, { value: "all", label: G.scopeAll }]} />,
  };
  return <>
    {query.error && !query.isFetching ? <><Toolbar {...toolbar} /><Flex vertical gap={16} className="hi-pad">
      <Notice type={denied(query.error) ? "warning" : "error"} action={<Flex gap={8} wrap align="center">
        {all && <Button onClick={() => setGlobal(false)}>{M.local}</Button>}
        {cursors.length > 0 && <Button onClick={() => move([])}>{M.first}</Button>}
        {(!cursorError || !cursors.length) && <Button onClick={refresh}>{msg.common.retry}</Button>}
      </Flex>}>{denied(query.error) ? M.denied : cursorError ? M.invalidCursor : M.failed}</Notice>
    </Flex></> : <DataTable<LedgerEntry> id="delivery.ledger" toolbar={toolbar} variant="bare" columns={ledgerCols} data={page?.items} rowKey={r => r.id}
      query={{ ...query, isLoading: !page, error: null }} empty={{ title: G.empty, description: M.emptyHint }}
      noMatch={list.filtered && { title: M.none, onClear: list.reset }}
      cursor={{
        hasPrev: !!page && !!cursors.length, hasNext: !!page?.nextCursor,
        onPrev: () => move(cursors.slice(0, -1)),
        onNext: () => { if (page?.nextCursor) move([...cursors, page.nextCursor]); },
      }} />}
    {row && <LedgerReport key={row.id} session={session} all={all} row={row} close={() => setSelected(undefined)} />}
  </>;
}

function LedgerReport({ session, all, row, close }: {
  session: Access; all: boolean; row: LedgerEntry; close: () => void;
}) {
  const query = useLedgerReport(session, all, row);
  const report = !query.error && !query.isFetching && query.isFetchedAfterMount ? query.data : undefined;
  return <FormDrawer open readOnly title={D.accept.report} onClose={close} onSubmit={close}>
    {query.error && !query.isFetching ? <Notice type="warning"
      action={<Button onClick={() => void query.refetch()}>{msg.common.retry}</Button>}>
      {denied(query.error) ? M.reportDenied : M.reportFailed}
    </Notice> : !report ? <Skeleton active /> : <DescriptionList columns={2} items={[
      { label: G.cols.env, value: <Mono>{report.envId}</Mono> },
      { label: G.cols.project, value: row.projectName },
      { label: M.projectId, value: <CopyText value={report.projectId} /> },
      { label: M.reportId, value: <CopyText value={report.id} /> },
      { label: G.cols.product, value: report.product },
      { label: G.cols.scenario, value: labelOf(D.scenario, report.scenario, "delivery.scenario") },
      { label: D.accept.reportVersion, value: <Mono>{acceptanceVersion(report)}</Mono>, span: 2 },
      { label: D.accept.acceptedBy, value: <Person name={report.acceptedBy} /> },
      { label: D.accept.acceptedAt, value: <Time value={report.acceptedAt} /> },
      { label: D.accept.reportDigest, value: <CopyText value={report.reportDigest} /> },
      { label: D.accept.signedBy, value: report.signedBy ? <Person name={report.signedBy} /> : G.notSigned },
    ]} />}
  </FormDrawer>;
}
